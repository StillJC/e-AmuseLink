//go:build !unix && !windows

package remote

import "os"

// rename gives the file from the name to, replacing any file there, as well as this platform allows.
func rename(from, to string) error { return os.Rename(from, to) }
