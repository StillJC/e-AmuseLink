package remote

import (
	"os"
	"syscall"
	"unsafe"
)

var procMoveFileEx = syscall.NewLazyDLL("kernel32.dll").NewProc("MoveFileExW")

const (
	movefileReplaceExisting = 0x1
	movefileWriteThrough    = 0x8
)

// rename gives the file from the name to, replacing any file there. MOVEFILE_WRITE_THROUGH makes MoveFileEx return
// only once the change is on disk, so a completed rename survives a crash or power loss. On NTFS the replacement is
// one rename of the directory entry, but Windows does not document it as atomic, and on FAT, exFAT or network shares
// it may not be: a failure part way could leave to missing with from complete. OpenRegistry recovers that case.
func rename(from, to string) error {
	f, err := syscall.UTF16PtrFromString(from)
	if err != nil {
		return err
	}
	t, err := syscall.UTF16PtrFromString(to)
	if err != nil {
		return err
	}
	if r, _, e := procMoveFileEx.Call(uintptr(unsafe.Pointer(f)), uintptr(unsafe.Pointer(t)),
		movefileReplaceExisting|movefileWriteThrough); r == 0 {
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: e}
	}
	return nil
}
