//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package database

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// lockFile opens the file at path and takes a flock on it. flock locks are separate from the fcntl locks SQLite uses,
// and belong to the open file, so another lockFile of the same file, in this process or another, fails.
//
// The descriptor must stay open while SQLite has the database open in this process: on POSIX systems, closing any
// descriptor of a file drops all of the process's fcntl locks on it, SQLite's included. Handle.Close closes SQLite
// first.
func lockFile(path string) (*os.File, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errLocked
		}
		return nil, &os.PathError{Op: "flock", Path: path, Err: err}
	}
	return f, nil
}

// publish gives src the name dst unless dst exists, with a hard link, which the file system makes only if the name is
// free, then removes the name src. On a file system without hard links (FAT, exFAT, some network file systems) it
// refuses: a separate check and rename could replace a file that appears in between.
func publish(src, dst string) error {
	if err := os.Link(src, dst); err != nil {
		if errors.Is(err, os.ErrExist) {
			return errExists
		}
		return fmt.Errorf("the file system holding %s cannot add a file without risk of replacing another "+
			"(hard link failed: %w); use a data folder on a local file system such as ext4, APFS or NTFS",
			filepath.Dir(dst), err)
	}
	if err := os.Remove(src); err != nil {
		return fmt.Errorf("%s was published but its temporary name %s could not be removed: %w", dst, src, err)
	}
	return nil
}

// syncDir makes a rename in dir durable.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	return err
}
