//go:build !windows && !linux && !darwin && !freebsd && !netbsd && !openbsd && !dragonfly

package datadir

import (
	"errors"
	"os"
)

var errLocked = errors.New("locked")

func lockFileExclusive(path string) (*os.File, error) {
	return nil, errors.New("data folder locking is not implemented on this operating system")
}
