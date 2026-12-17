//go:build !windows && !linux && !darwin && !freebsd && !netbsd && !openbsd && !dragonfly

package database

import (
	"errors"
	"os"
)

var errUnsupportedPlatform = errors.New("database ownership and safe file publication are not implemented on this platform")

func lockFile(string) (*os.File, error) { return nil, errUnsupportedPlatform }
func publish(string, string) error      { return errUnsupportedPlatform }
func syncDir(string) error              { return nil }
