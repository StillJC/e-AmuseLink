package datadir

import (
	"errors"
	"os"
	"syscall"
)

var errLocked = errors.New("locked")

// ERROR_SHARING_VIOLATION, which the syscall package does not name.
const errorSharingViolation syscall.Errno = 32

// Opened with no sharing: Windows refuses every other open of the file, from this process or another, until the
// handle closes, which it does when the process ends however it ends.
func lockFileExclusive(path string) (*os.File, error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}

	h, err := syscall.CreateFile(name, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil, syscall.OPEN_ALWAYS,
		syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		if errors.Is(err, errorSharingViolation) {
			return nil, errLocked
		}
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(h), path), nil
}
