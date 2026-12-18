package database

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"time"
)

// Reader is a read-only connection pool to a database, for the management interface's gameplay pages. It never
// creates, changes or migrates the database: its connections are opened with mode=ro, so SQLite itself refuses
// any write through them.
type Reader struct {
	DB   *sql.DB
	Path string
	lock *os.File // nil when the game service's Handle holds the lock
}

// Readers are few and short: the management interface serves one person. Two connections let a page's queries
// overlap with another's; idle ones are closed so that no file handle stays open longer than needed.
const (
	readerConns    = 2
	readerIdleTime = time.Minute
)

// OpenReader opens a read-only pool to the database at path, which must exist and have the current schema; one in
// any other state is refused, never prepared. With lock set, the file is locked for this process first, as Check
// and BackupFile do, and stays locked until Close; without it the caller must already hold the lock, through the
// Handle the game service uses. A database a restore left unfinished, as recorded in backupsDir, is refused.
func OpenReader(ctx context.Context, path, backupsDir string, schemas *Schemas, lock bool) (*Reader, error) {
	if interrupted := InterruptedRestores(backupsDir); len(interrupted) > 0 {
		return nil, fmt.Errorf("%w: a restore was interrupted; the database it replaced is in %s. Start the game "+
			"service to see how to recover", ErrMissing, strings.Join(interrupted, ", "))
	}
	r := &Reader{Path: path}
	if lock {
		f, err := lockDatabase(path)
		if err != nil {
			return nil, err
		}
		r.lock = f
	} else if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrMissing, path)
	}

	db, err := openFile(path, "ro")
	if err != nil {
		r.release()
		return nil, err
	}
	db.SetMaxOpenConns(readerConns)
	db.SetMaxIdleConns(readerConns)
	db.SetConnMaxIdleTime(readerIdleTime)
	r.DB = db

	// The schema is identified once, here; queries then rely on it. Nothing here checks integrity, which takes a
	// full read of the file: the Database page's check does that.
	c, err := schemas.Classify(ctx, db)
	if err == nil && c.Kind != KindCurrent {
		err = fmt.Errorf("%w: the database has the %s schema; start the game service once to bring it up to date",
			ErrUnsupported, c.Kind)
		if c.Kind == KindNewer || c.Kind == KindUnknown || c.Kind == KindLegacyUnsupported {
			err = fmt.Errorf("%w: the database has the %s schema", ErrUnsupported, c.Kind)
		}
	}
	if err != nil {
		r.Close()
		return nil, err
	}
	return r, nil
}

// Close closes the pool, waiting for queries in progress, then releases the lock if this Reader took it. If the
// pool does not close cleanly the lock is kept until the process ends.
func (r *Reader) Close() error {
	if r.DB != nil {
		if err := r.DB.Close(); err != nil {
			return fmt.Errorf("closing database reader %s: %w", r.Path, err)
		}
	}
	return r.release()
}

func (r *Reader) release() error {
	if r.lock == nil {
		return nil
	}
	err := r.lock.Close()
	r.lock = nil
	return err
}
