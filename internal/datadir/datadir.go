// Package datadir owns e-AmuseLink's data folder: where it is, the operating-system lock that makes one process its
// owner, and the files created in it on first run.
package datadir

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const (
	ConfigFile = "config.yml"
	BackupsDir = "backups"
	LogsDir    = "logs"
	lockFile   = "e-AmuseLink.lock"
)

// Default is the data folder beside the executable, so a portable copy keeps its data with it whatever folder it is
// started from.
func Default() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locating the executable: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return filepath.Join(filepath.Dir(exe), "data"), nil
}

// Dir is an open, locked data folder. Only one Dir for a folder exists at a time, across processes.
type Dir struct {
	Path string
	// The folders Open made, which it made private to the current user; see mkdirPrivate.
	Created []string
	lock    *os.File
}

// Open makes the data folder at path if it does not exist (its parent must), takes its lock, and makes the
// backups and logs folders. The lock is held by the operating system on an open file, so it ends with the process
// and a lock file left behind by a crash does not block the next start.
func Open(path string) (*Dir, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("data folder %s: %w", path, err)
	}

	var created []string
	if err := mkdirPrivate(abs); err == nil {
		created = append(created, abs)
	} else if !errors.Is(err, fs.ErrExist) {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("data folder %s: its parent folder does not exist", abs)
		}
		return nil, fmt.Errorf("data folder %s: %w", abs, err)
	}

	info, err := os.Lstat(abs)
	if err != nil {
		return nil, fmt.Errorf("data folder %s: %w", abs, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("data folder %s is not a folder", abs)
	}

	lock, err := lockFileExclusive(filepath.Join(abs, lockFile))
	if err != nil {
		if errors.Is(err, errLocked) {
			return nil, fmt.Errorf("data folder %s is in use by another e-AmuseLink; stop it first", abs)
		}
		return nil, fmt.Errorf("locking data folder %s: %w", abs, err)
	}

	d := &Dir{Path: abs, Created: created, lock: lock}
	for _, sub := range []string{BackupsDir, LogsDir} {
		if err := d.mkdirOwned(filepath.Join(abs, sub)); err != nil {
			d.Close()
			return nil, err
		}
	}
	return d, nil
}

func (d *Dir) mkdirOwned(path string) error {
	if err := mkdirPrivate(path); err == nil {
		d.Created = append(d.Created, path)
	} else if !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("creating %s: %w", path, err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a folder", path)
	}
	return nil
}

// PrivacyWarnings checks who can read each path and returns a warning for each one other users of the computer can
// read or change, such as a data folder inside a shared folder. Nothing is changed: e-AmuseLink does not alter the
// access of files and folders it did not create.
func PrivacyWarnings(paths ...string) []string {
	var warnings []string
	for _, p := range paths {
		who, err := exposure(p)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			warnings = append(warnings, fmt.Sprintf("could not check who can read %s: %v", p, err))
		case who != "":
			warnings = append(warnings, fmt.Sprintf("%s can be read by %s. It holds player data; keep the data "+
				"folder in a folder only you can open, or restrict its access", p, who))
		}
	}
	return warnings
}

// Exposure names who other than this user may read or change path ("Everyone", say), or returns "" if no one.
func Exposure(path string) (string, error) { return exposure(path) }

// Close releases the lock. The lock file itself stays: its existence means nothing.
func (d *Dir) Close() error {
	if d.lock == nil {
		return nil
	}
	err := d.lock.Close()
	d.lock = nil
	return err
}

// Folder makes a folder inside the data folder, as private as the data folder's own subfolders, unless it exists,
// and returns its path.
func (d *Dir) Folder(elem ...string) (string, error) {
	p := d.Join(elem...)
	return p, d.mkdirOwned(p)
}

// Join returns a path inside the data folder.
func (d *Dir) Join(elem ...string) string {
	return filepath.Join(append([]string{d.Path}, elem...)...)
}

// Contains reports whether path, with symbolic links and junctions resolved as far as it exists, is inside the
// data folder. A path that only exists in part is checked through its longest existing parent.
func (d *Dir) Contains(path string) (bool, error) {
	root, err := filepath.EvalSymlinks(d.Path)
	if err != nil {
		return false, err
	}

	resolved, rest := path, ""
	for {
		r, err := filepath.EvalSymlinks(resolved)
		if err == nil {
			resolved = filepath.Join(r, rest)
			break
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
		parent := filepath.Dir(resolved)
		if parent == resolved {
			return false, err
		}
		rest = filepath.Join(filepath.Base(resolved), rest)
		resolved = parent
	}

	rel, err := filepath.Rel(root, resolved)
	if err != nil {
		return false, nil
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel), nil
}

// CreateConfig writes the default configuration if the data folder has none, and reports whether it did. An
// existing file is never replaced.
func (d *Dir) CreateConfig(contents string) (bool, error) {
	path := d.Join(ConfigFile)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("creating %s: %w", path, err)
	}

	_, werr := f.WriteString(contents)
	if werr == nil {
		werr = f.Sync()
	}
	cerr := f.Close()
	if werr == nil {
		werr = cerr
	}
	if werr != nil {
		// The file is this call's own, so a partial one is removed rather than left to fail validation later.
		os.Remove(path)
		return false, fmt.Errorf("writing %s: %w", path, werr)
	}
	return true, nil
}
