package datadir

import (
	"fmt"
	"os"
	"strings"
	"syscall"
	"unsafe"
)

var (
	advapi32 = syscall.NewLazyDLL("advapi32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")

	procConvertStringSDToSD  = advapi32.NewProc("ConvertStringSecurityDescriptorToSecurityDescriptorW")
	procConvertSDToStringSD  = advapi32.NewProc("ConvertSecurityDescriptorToStringSecurityDescriptorW")
	procGetNamedSecurityInfo = advapi32.NewProc("GetNamedSecurityInfoW")
	procLocalFree            = kernel32.NewProc("LocalFree")
)

const (
	sddlRevision1             = 1
	seFileObject              = 1
	daclSecurityInformation   = 4
	errorAlreadyExists        = syscall.Errno(183)
	privateFolderDescriptionF = "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;%s)"
)

// mkdirPrivate makes a folder that only the current user, SYSTEM and the Administrators group can open, with that
// access inherited by everything created in it. Windows ignores Unix permission bits, and a new folder otherwise
// inherits its parent's access, which on a folder such as C:\Games lets every user of the computer read it.
func mkdirPrivate(path string) error {
	sid, err := currentUserSID()
	if err != nil {
		return err
	}
	return mkdirWithDescriptor(path, fmt.Sprintf(privateFolderDescriptionF, sid))
}

func currentUserSID() (string, error) {
	token, err := syscall.OpenCurrentProcessToken()
	if err != nil {
		return "", err
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil {
		return "", err
	}
	return user.User.Sid.String()
}

func mkdirWithDescriptor(path, sddl string) error {
	text, err := syscall.UTF16PtrFromString(sddl)
	if err != nil {
		return err
	}
	var sd uintptr
	if r, _, e := procConvertStringSDToSD.Call(uintptr(unsafe.Pointer(text)), sddlRevision1,
		uintptr(unsafe.Pointer(&sd)), 0); r == 0 {
		return fmt.Errorf("security descriptor: %w", e)
	}
	defer procLocalFree.Call(sd)

	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	sa := syscall.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))
	if err := syscall.CreateDirectory(name, &sa); err != nil {
		if err == errorAlreadyExists {
			return os.ErrExist
		}
		return &os.PathError{Op: "mkdir", Path: path, Err: err}
	}
	return nil
}

// Groups whose allowed access makes data readable by other users of the computer, by their SDDL abbreviations:
// Everyone, Anonymous, Authenticated Users, Users, Guests, Interactive and Network logons.
var broadGroups = map[string]string{
	"WD": "Everyone", "AN": "Anonymous", "AU": "Authenticated Users", "BU": "Users", "BG": "Guests",
	"IU": "Interactive users", "NU": "Network users",
}

// Access rights in an ACE that let a trustee read or change a file's data: full, generic read or write, file read or
// write, and the bits 0x1 (read data) and 0x2 (write data), which SDDL writes as CC and DC.
var dataRights = []string{"FA", "FR", "FW", "GA", "GR", "GW", "CC", "DC"}

// exposure describes who other than the owner, SYSTEM and Administrators may read or change path, or "" if no one.
func exposure(path string) (string, error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	var sd uintptr
	if r, _, _ := procGetNamedSecurityInfo.Call(uintptr(unsafe.Pointer(name)), seFileObject, daclSecurityInformation,
		0, 0, 0, 0, uintptr(unsafe.Pointer(&sd))); r != 0 {
		return "", fmt.Errorf("reading the access rules of %s: %w", path, syscall.Errno(r))
	}
	defer procLocalFree.Call(sd)

	var text *uint16
	if r, _, e := procConvertSDToStringSD.Call(sd, sddlRevision1, daclSecurityInformation,
		uintptr(unsafe.Pointer(&text)), 0); r == 0 {
		return "", fmt.Errorf("reading the access rules of %s: %w", path, e)
	}
	defer procLocalFree.Call(uintptr(unsafe.Pointer(text)))
	return broadAccess(utf16PtrToString(text)), nil
}

func utf16PtrToString(p *uint16) string {
	n := 0
	for ptr := unsafe.Pointer(p); *(*uint16)(ptr) != 0; ptr = unsafe.Add(ptr, 2) {
		n++
	}
	return syscall.UTF16ToString(unsafe.Slice(p, n))
}

// broadAccess reads a DACL in SDDL form and names the broad groups it allows to read or write data.
func broadAccess(sddl string) string {
	var who []string
	seen := map[string]bool{}
	for _, ace := range strings.Split(sddl, "(")[1:] {
		f := strings.Split(strings.TrimSuffix(strings.SplitN(ace, ")", 2)[0], ")"), ";")
		if len(f) < 6 || f[0] != "A" {
			continue
		}
		group, ok := broadGroups[f[5]]
		if !ok || seen[group] || !grantsData(f[2]) {
			continue
		}
		seen[group] = true
		who = append(who, group)
	}
	return strings.Join(who, ", ")
}

func grantsData(rights string) bool {
	if strings.HasPrefix(rights, "0x") {
		var mask uint32
		fmt.Sscanf(rights, "0x%x", &mask)
		return mask&(0x1|0x2|0x10000000|0x40000000|0x80000000) != 0
	}
	for i := 0; i+2 <= len(rights); i += 2 {
		for _, r := range dataRights {
			if rights[i:i+2] == r {
				return true
			}
		}
	}
	return false
}
