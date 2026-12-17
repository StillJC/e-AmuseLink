//go:build !windows

package datadir

import (
	"fmt"
	"os"
)

// mkdirPrivate makes a folder only its owner can open.
func mkdirPrivate(path string) error {
	return os.Mkdir(path, 0o700)
}

// exposure describes who other than the owner may read or change path, or "" if no one.
func exposure(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Sprintf("other users (permissions %04o)", perm), nil
	}
	return "", nil
}
