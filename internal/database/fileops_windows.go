package database

import (
	"errors"
	"os"
	"syscall"
	"unsafe"
)

var (
	kernel32       = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx = kernel32.NewProc("LockFileEx")
)

const (
	lockfileFailImmediately = 0x1
	lockfileExclusiveLock   = 0x2

	errorLockViolation syscall.Errno = 33
	errorFileExists    syscall.Errno = 80
	errorAlreadyExists syscall.Errno = 183
)

// The locked byte range starts at 2^62 bytes, far past any size a database file reaches. SQLite locks bytes near
// 1 GiB and never reads or writes here, so the lock does not get in its way, while a second LockFileEx on the range,
// by another process or another handle in this one, fails.
const lockOffsetHigh = 0x40000000

// lockFile opens the file at path and locks it for this process. The handle allows others to read, write, rename and
// delete the file, so SQLite and Restore are not hindered; only another lockFile of the same file fails.
func lockFile(path string) (*os.File, error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE, nil, syscall.OPEN_EXISTING,
		syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}

	var ol syscall.Overlapped
	ol.OffsetHigh = lockOffsetHigh
	r, _, e := procLockFileEx.Call(uintptr(h), lockfileExclusiveLock|lockfileFailImmediately, 0, 1, 0,
		uintptr(unsafe.Pointer(&ol)))
	if r == 0 {
		syscall.CloseHandle(h)
		if errors.Is(e, errorLockViolation) {
			return nil, errLocked
		}
		return nil, &os.PathError{Op: "lock", Path: path, Err: e}
	}
	return os.NewFile(uintptr(h), path), nil
}

// publish renames src to dst unless dst exists. MoveFile never replaces a file: the file system checks and renames
// in one step, on NTFS, FAT and exFAT alike.
func publish(src, dst string) error {
	from, err := syscall.UTF16PtrFromString(src)
	if err != nil {
		return err
	}
	to, err := syscall.UTF16PtrFromString(dst)
	if err != nil {
		return err
	}
	if err := syscall.MoveFile(from, to); err != nil {
		if errors.Is(err, errorAlreadyExists) || errors.Is(err, errorFileExists) {
			return errExists
		}
		return &os.LinkError{Op: "rename", Old: src, New: dst, Err: err}
	}
	return nil
}

// syncDir has no counterpart on Windows: NTFS journals its metadata, and a folder cannot be flushed like a file.
func syncDir(string) error { return nil }
