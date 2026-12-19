//go:build unix

package remote

import (
	"os"
	"path/filepath"
)

// rename gives the file from the name to, replacing any file there. POSIX rename replaces atomically; syncing the
// folder afterwards makes the change survive a crash or power loss.
func rename(from, to string) error {
	if err := os.Rename(from, to); err != nil {
		return err
	}
	d, err := os.Open(filepath.Dir(to))
	if err != nil {
		return err
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	return err
}
