package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/StillJC/e-AmuseLink/internal/config"
	"github.com/StillJC/e-AmuseLink/internal/database"
	"github.com/StillJC/e-AmuseLink/internal/datadir"
)

// What the management interface reads and changes, beyond Status and the maintenance operations.

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// ConfigFile is the configuration's current state: the values the management interface may change, the digest of
// the file they were read from, and the values shown but not changed there.
type ConfigFile struct {
	Settings     config.Settings
	Digest       string
	Host         string // server.host
	Management   string // management host:port
	DatabaseFile string // database.datasource, inside the data folder
	Remote       bool   // remote.enabled
	SignIn       bool   // whether the management page needs signing in to
	LAN          bool   // whether server.host is on the local network
	LANServices  string // what games there are told to use
}

// Config reads the configuration file.
func (a *App) Config() (ConfigFile, error) {
	cfg, _, d, err := a.loadConfig()
	if err != nil {
		return ConfigFile{}, err
	}
	return ConfigFile{
		Settings:     cfg.Settings(),
		Digest:       d,
		Host:         cfg.Server.Host,
		Management:   net.JoinHostPort(cfg.Management.Host, strconv.Itoa(cfg.Management.Port)),
		DatabaseFile: cfg.Database.DataSource,
		Remote:       cfg.Remote.Enabled,
		SignIn:       cfg.SignInRequired(),
		LAN:          cfg.LAN(),
		LANServices:  cfg.Advertised(true).Services,
	}, nil
}

// ManagementAddress is the configured address of the management interface.
func (a *App) ManagementAddress() (string, error) {
	c, err := a.Config()
	return c.Management, err
}

// ErrFullRestart means that the configuration, changed since e-AmuseLink started, asks for another sign-in mode of the
// management page than the page that runs has.
var ErrFullRestart = errors.New("config.yml was changed in a way that changes whether the management page asks for " +
	"signing in (remote.enabled or management.sign_in). Shut e-AmuseLink down and start it again to use it")

// SetManagementSignIn says that a management page runs, for as long as this process does, and whether it asks for
// signing in. From then on Start refuses a configuration that needs it otherwise, with ErrFullRestart, so that remote
// connections, say, do not start beside a page opened without signing in.
func (a *App) SetManagementSignIn(required bool) { a.managementSignIn.Store(&required) }

// errClosed is returned after Close has released the data folder.
var errClosed = errors.New("closed")

// ErrConfigChanged means the configuration file is not the one a change was made to.
var ErrConfigChanged = errors.New("config.yml was changed by something else after it was read; nothing was saved")

// Test seam: called with the new file written beside the configuration, before it replaces it.
var configFault func() error

// UpdateSettings writes s into the configuration file, if the file still has the digest it had when it was read,
// and returns the keys that changed. The new file must be valid; it is written beside the old one and then put in
// its place, so a failure at any point leaves the old file as it was. The running game service is not changed: the
// file is read when the service next starts, and the management address when the application next starts.
func (a *App) UpdateSettings(expectDigest string, s config.Settings) ([]string, error) {
	a.op.Lock()
	defer a.op.Unlock()
	if a.dir == nil {
		return nil, errClosed
	}

	path := a.dir.Join(datadir.ConfigFile)
	data, err := config.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if digest(data) != expectDigest {
		return nil, ErrConfigChanged
	}
	old, err := config.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("config.yml: %w", err)
	}
	changed := old.Settings().Changed(s)
	if len(changed) == 0 {
		return nil, nil
	}

	edited, err := config.Edit(data, s)
	if err != nil {
		return nil, fmt.Errorf("config.yml: %w", err)
	}
	cfg, err := config.Parse(edited)
	if err != nil {
		return nil, fmt.Errorf("config.yml: %w", err)
	}
	if _, err := cfg.Validate(); err != nil {
		return nil, err
	}

	// The file is read again just before it is replaced, so that a change made by something else while the new file
	// was prepared is refused, not overwritten. Nothing can make that final step atomic with an editor that does not
	// take part: a change in the moment between that read and the rename is still replaced.
	unchanged := func() error {
		now, err := config.ReadFile(path)
		if err != nil {
			return err
		}
		if digest(now) != expectDigest {
			return ErrConfigChanged
		}
		return nil
	}
	if err := replaceFile(path, edited, unchanged); err != nil {
		if errors.Is(err, ErrConfigChanged) {
			return nil, ErrConfigChanged
		}
		return nil, fmt.Errorf("saving config.yml: %w", err)
	}
	a.log.Printf("configuration changed: %s", strings.Join(changed, ", "))
	return changed, nil
}

// replaceFile puts data in place of the file at path by writing it to a new file beside it and renaming that over
// it, if check, called just before the rename, allows it. The new file is the caller's own until the rename, and is
// removed on failure.
func replaceFile(path string, data []byte, check func() error) (err error) {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".new-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			os.Remove(tmp)
		}
	}()
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && configFault != nil {
		err = configFault()
	}
	if err == nil {
		err = check()
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// BackupFile is a file in the backups folder that can be offered for restore.
type BackupFile struct {
	Name     string
	Size     int64
	Modified time.Time
	// SHA-256 of the contents, given by BackupInfo only: RestoreBackup restores the file only if it still has it.
	Fingerprint string
}

// Backup names offered for restore: a plain file name with a .db extension, as e-AmuseLink names its backups
// (server-<time>-<reason>.db) or as a user might name a copy put there by hand.
var backupName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}\.db$`)

var sqliteHeader = []byte("SQLite format 3\x00")

// backupsDir returns the backups folder, if it is a plain folder in the data folder: not a symbolic link, junction or
// other reparse point, which could lead anywhere, including elsewhere in the data folder.
func (a *App) backupsDir() (string, error) {
	if a.dir == nil {
		return "", errClosed
	}
	dir := a.dir.Join(datadir.BackupsDir)
	info, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if info.Mode().Type() != fs.ModeDir {
		return "", fmt.Errorf("%s is not a plain folder (a link or junction?); no backups are offered from it", dir)
	}
	return dir, nil
}

// Backups lists the database files in the backups folder, newest first: regular files, not links, whose names have
// the form of a backup and which begin as SQLite databases do. Their contents are verified only when one is restored.
func (a *App) Backups() ([]BackupFile, error) {
	dir, err := a.backupsDir()
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []BackupFile
	for _, e := range entries {
		if b, ok := backupFile(dir, e.Name(), false); ok {
			out = append(out, b)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Modified.After(out[j].Modified) })
	return out, nil
}

// backupFile checks the named file of the backups folder dir, and with fingerprint, hashes its contents.
func backupFile(dir, name string, fingerprint bool) (BackupFile, bool) {
	if !backupName.MatchString(name) {
		return BackupFile{}, false
	}
	path := filepath.Join(dir, name)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return BackupFile{}, false
	}
	f, err := os.Open(path)
	if err != nil {
		return BackupFile{}, false
	}
	defer f.Close()
	// The file opened must be the one checked, not a link put in its place since.
	if opened, err := f.Stat(); err != nil || !os.SameFile(info, opened) {
		return BackupFile{}, false
	}
	header := make([]byte, len(sqliteHeader))
	if _, err := io.ReadFull(f, header); err != nil || !bytes.Equal(header, sqliteHeader) {
		return BackupFile{}, false
	}
	b := BackupFile{Name: name, Size: info.Size(), Modified: info.ModTime()}
	if fingerprint {
		h := sha256.New()
		h.Write(header)
		if _, err := io.Copy(h, f); err != nil {
			return BackupFile{}, false
		}
		b.Fingerprint = hex.EncodeToString(h.Sum(nil))
	}
	return b, true
}

// ErrNoSuchBackup means a name given for restore is not one Backups lists.
var ErrNoSuchBackup = errors.New("no such backup in the backups folder")

// ErrBackupChanged means the backup is not the file it was when BackupInfo described it.
var ErrBackupChanged = errors.New("the backup has changed since it was chosen; nothing was restored")

// BackupInfo describes one backup that Backups lists, with its fingerprint.
func (a *App) BackupInfo(name string) (BackupFile, error) {
	dir, err := a.backupsDir()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return BackupFile{}, ErrNoSuchBackup
		}
		return BackupFile{}, err
	}
	b, ok := backupFile(dir, name, true)
	if !ok {
		return BackupFile{}, ErrNoSuchBackup
	}
	return b, nil
}

// RestoreBackup restores the backup of that name in the backups folder, as listed by Backups, if its contents still
// have the fingerprint BackupInfo gave; see Restore. A name with a path, or of a file that is not listed, is refused.
// The checks are made under the same lock as the restore itself.
func (a *App) RestoreBackup(ctx context.Context, name, fingerprint string) (string, error) {
	a.op.Lock()
	defer a.op.Unlock()
	if err := a.requireStopped(); err != nil {
		return "", err
	}
	dir, err := a.backupsDir()
	if errors.Is(err, os.ErrNotExist) {
		return "", ErrNoSuchBackup
	}
	if err != nil {
		return "", err
	}
	b, ok := backupFile(dir, name, true)
	if !ok {
		return "", ErrNoSuchBackup
	}
	if fingerprint == "" || b.Fingerprint != fingerprint {
		return "", ErrBackupChanged
	}
	path := filepath.Join(dir, name)
	if inside, err := a.dir.Contains(path); err != nil || !inside {
		return "", ErrNoSuchBackup
	}
	return a.restore(ctx, path)
}

// InterruptedRestores lists the folders holding a database a restore moved aside without finishing; while there is
// one, a missing database is not created anew. See database.Restore.
func (a *App) InterruptedRestores() []string {
	if a.dir == nil {
		return nil
	}
	return database.InterruptedRestores(a.dir.Join(datadir.BackupsDir))
}

// RecentLogs returns the most recent log lines written since Open, oldest first.
func (a *App) RecentLogs() []string {
	return a.logs.snapshot()
}

// DatabasePath is the configured database file's path.
func (a *App) DatabasePath() (string, error) {
	return a.databasePath()
}
