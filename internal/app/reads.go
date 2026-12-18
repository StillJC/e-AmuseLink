package app

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/StillJC/e-AmuseLink/internal/database"
	"github.com/StillJC/e-AmuseLink/internal/datadir"
)

// Reads for the management interface's gameplay pages.
//
// They go through a read-only pool (database.Reader) that the App opens when first needed and closes before anything
// else touches the database file: Start, Stop, Check, Restore, a backup taken while stopped, and Close each hold
// readMu exclusively while they work, so no read runs, and no read connection is open, while they do. Reads hold it
// shared. While the game service runs, the pool reads the database the service has locked; while it is stopped, the
// pool locks the file itself, like Check, and so works without the service.
//
// Every read is short: it ends after readLimit, and SQLite stops the statement in progress then. A read holds a
// shared lock on the database for as long as one statement runs, which a game request committing a result waits
// for (up to the 5-second busy timeout); readLimit is kept below that.

var (
	// ErrReadBusy is returned when another operation kept the database for longer than a read may wait.
	ErrReadBusy = errors.New("the database is in use by another operation")
	// ErrReadTimeout is returned when a read took longer than readLimit and was stopped.
	ErrReadTimeout = errors.New("reading the database took too long and was stopped")
)

// readLimit bounds each Read, including waiting for its turn.
var readLimit = 2 * time.Second

// Read runs fn with a connection from the read-only pool. generation identifies the database fn reads: it changes
// whenever a different database may be behind the pool (after Start, Restore, or a change of the configured
// file), so identifiers derived from one generation's rows can be refused in another. fn must not keep conn, or
// rows from it, after it returns.
func (a *App) Read(ctx context.Context, fn func(ctx context.Context, conn *sql.Conn, generation uint64) error) error {
	ctx, cancel := context.WithTimeout(ctx, readLimit)
	defer cancel()
	for !a.readMu.TryRLock() {
		select {
		case <-ctx.Done():
			return ErrReadBusy
		case <-time.After(10 * time.Millisecond):
		}
	}
	defer a.readMu.RUnlock()
	if a.readClosed {
		return errClosed
	}

	r, err := a.openReader(ctx)
	if err != nil {
		return err
	}
	conn, err := r.DB.Conn(ctx)
	if err != nil {
		return readError(ctx, err)
	}
	defer conn.Close()
	return readError(ctx, fn(ctx, conn, a.readGen.Load()))
}

func readError(ctx context.Context, err error) error {
	if err != nil && ctx.Err() == context.DeadlineExceeded {
		return ErrReadTimeout
	}
	return err
}

// openReader returns the pool, opening it if needed. readMu must be held, shared or exclusively.
func (a *App) openReader(ctx context.Context) (*database.Reader, error) {
	a.readerMu.Lock()
	defer a.readerMu.Unlock()
	if a.reader != nil {
		return a.reader, nil
	}

	// a.db changes only with readMu held exclusively, so it cannot change during this read.
	var path string
	lock := a.db == nil
	if lock {
		var err error
		if path, err = a.databasePath(); err != nil {
			return nil, err
		}
	} else {
		path = a.db.Path
	}
	r, err := database.OpenReader(ctx, path, a.dir.Join(datadir.BackupsDir), a.schemas, lock)
	if err != nil {
		return nil, err
	}
	if path != a.readPath {
		a.readPath = path
		a.readGen.Add(1)
	}
	a.reader = r
	return r, nil
}

// dropReader closes the pool. readMu must be held exclusively. newData records that the database behind it may be
// different from now on.
func (a *App) dropReader(newData bool) error {
	if newData {
		a.readGen.Add(1)
	}
	if a.reader == nil {
		return nil
	}
	err := a.reader.Close()
	a.reader = nil
	if err != nil {
		a.log.Printf("closing the gameplay reader: %v", err)
	}
	return err
}

// exclusive runs f with readMu held exclusively, after closing the pool.
func (a *App) exclusive(newData bool, f func() error) error {
	a.readMu.Lock()
	defer a.readMu.Unlock()
	if err := a.dropReader(newData); err != nil {
		return err
	}
	return f()
}
