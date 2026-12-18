package app

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/StillJC/e-AmuseLink/internal/database"
)

// readyApp is an App whose database exists, with the game service stopped.
func readyApp(t *testing.T) (*App, string) {
	t.Helper()
	dir, _ := dataDirWithPort(t)
	a := open(t, dir, true)
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	return a, dir
}

func count(t *testing.T, a *App) (n int64, gen uint64) {
	t.Helper()
	err := a.Read(ctx, func(ctx context.Context, c *sql.Conn, g uint64) error {
		gen = g
		return c.QueryRowContext(ctx, "SELECT COUNT(*) FROM gf10dm9_card_profile").Scan(&n)
	})
	if err != nil {
		t.Fatal(err)
	}
	return n, gen
}

func TestReadsWorkWithTheServiceStoppedOrRunning(t *testing.T) {
	a, _ := readyApp(t)
	_, stoppedGen := count(t, a)
	if err := a.Start(ctx); err != nil {
		t.Fatalf("start after a read while stopped (the read's lock must be released): %v", err)
	}
	_, runningGen := count(t, a)
	if runningGen == stoppedGen {
		t.Fatal("the generation did not change on start")
	}
	if err := a.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if _, gen := count(t, a); gen != runningGen {
		t.Fatalf("stopping changed the generation: %d to %d", runningGen, gen)
	}
	// Maintenance that locks the file works after reads while stopped.
	if _, err := a.Check(ctx); err != nil {
		t.Fatalf("check after a read: %v", err)
	}
	if _, err := a.Backup(ctx); err != nil {
		t.Fatalf("backup after a read: %v", err)
	}
	count(t, a)
}

func TestReadsCannotWrite(t *testing.T) {
	a, _ := readyApp(t)
	for _, stmt := range []string{
		"INSERT INTO gf10dm9_shops (game_type, sid, name, pref) VALUES (0, 'x', 'x', 1)",
		"CREATE TABLE x (y)",
		"PRAGMA user_version = 7",
	} {
		err := a.Read(ctx, func(ctx context.Context, c *sql.Conn, _ uint64) error {
			_, err := c.ExecContext(ctx, stmt)
			return err
		})
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "readonly") {
			t.Fatalf("%s through a read: %v", stmt, err)
		}
	}
}

// A restore waits for the read in progress, and no read runs during it; reads afterwards see a new generation.
func TestRestoreWaitsForReads(t *testing.T) {
	a, dir := readyApp(t)
	backup, err := a.Backup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, before := count(t, a)

	inRead, release := make(chan struct{}), make(chan struct{})
	readDone := make(chan error, 1)
	go func() {
		readDone <- a.Read(ctx, func(ctx context.Context, c *sql.Conn, _ uint64) error {
			close(inRead)
			<-release
			return nil
		})
	}()
	<-inRead
	var restored atomic.Bool
	restoreDone := make(chan error, 1)
	go func() {
		_, err := a.Restore(ctx, backup)
		restored.Store(true)
		restoreDone <- err
	}()
	time.Sleep(200 * time.Millisecond)
	if restored.Load() {
		t.Fatal("the restore did not wait for the read in progress")
	}
	close(release)
	if err := <-readDone; err != nil {
		t.Fatal(err)
	}
	if err := <-restoreDone; err != nil {
		t.Fatal(err)
	}
	if _, after := count(t, a); after == before {
		t.Fatal("the generation did not change on restore")
	}
	_ = dir
}

// Reads wait while an operation holds the database, and give up after the read limit.
func TestReadsGiveUpWhileTheDatabaseIsHeld(t *testing.T) {
	a, _ := readyApp(t)
	old := readLimit
	readLimit = 200 * time.Millisecond
	defer func() { readLimit = old }()

	a.readMu.Lock()
	start := time.Now()
	err := a.Read(ctx, func(context.Context, *sql.Conn, uint64) error { return nil })
	a.readMu.Unlock()
	if !errors.Is(err, ErrReadBusy) || time.Since(start) > 2*time.Second {
		t.Fatalf("read while held: %v after %v", err, time.Since(start))
	}
}

// A long statement is stopped at the read limit, so that a game result waiting to commit is not held up.
func TestLongReadsAreStopped(t *testing.T) {
	a, _ := readyApp(t)
	old := readLimit
	readLimit = 300 * time.Millisecond
	defer func() { readLimit = old }()

	start := time.Now()
	err := a.Read(ctx, func(ctx context.Context, c *sql.Conn, _ uint64) error {
		var n int64
		return c.QueryRowContext(ctx, "WITH RECURSIVE r(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM r) SELECT COUNT(*) FROM r").Scan(&n)
	})
	if !errors.Is(err, ErrReadTimeout) || time.Since(start) > 3*time.Second {
		t.Fatalf("long read: %v after %v", err, time.Since(start))
	}
	count(t, a) // the pool is still usable
}

func TestReadsAfterCloseAreRefused(t *testing.T) {
	a, _ := readyApp(t)
	count(t, a)
	if err := a.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.Read(ctx, func(context.Context, *sql.Conn, uint64) error { return nil }); !errors.Is(err, errClosed) {
		t.Fatalf("read after close: %v", err)
	}
}

// Stop waits for the read in progress before closing the database it reads.
func TestStopWaitsForReads(t *testing.T) {
	a, _ := readyApp(t)
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	inRead, release := make(chan struct{}), make(chan struct{})
	readDone := make(chan error, 1)
	go func() {
		readDone <- a.Read(ctx, func(ctx context.Context, c *sql.Conn, _ uint64) error {
			close(inRead)
			<-release
			var n int64
			return c.QueryRowContext(ctx, "SELECT COUNT(*) FROM gf10dm9_scores").Scan(&n)
		})
	}()
	<-inRead
	stopDone := make(chan error, 1)
	go func() { stopDone <- a.Stop(ctx) }()
	select {
	case err := <-stopDone:
		t.Fatalf("stop finished during a read: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	if err := <-readDone; err != nil {
		t.Fatalf("the read was cut off: %v", err)
	}
	if err := <-stopDone; err != nil {
		t.Fatal(err)
	}
}

// Reads never create a missing database, read one that a restore left unfinished, or read an unsupported one.
func TestReadsRefuseDatabasesNotReady(t *testing.T) {
	a, dir := readyApp(t)
	db := filepath.Join(dir, "server.db")
	read := func() error {
		return a.Read(ctx, func(context.Context, *sql.Conn, uint64) error { return nil })
	}

	marker := filepath.Join(dir, "backups", "replaced-test", "RESTORE-INCOMPLETE.txt")
	if err := os.MkdirAll(filepath.Dir(marker), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte("test"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := read(); !errors.Is(err, database.ErrMissing) || !strings.Contains(err.Error(), "interrupted") {
		t.Fatalf("read with an interrupted restore: %v", err)
	}
	os.RemoveAll(filepath.Dir(marker))

	if err := os.Rename(db, db+".moved"); err != nil {
		t.Fatal(err)
	}
	if err := read(); !errors.Is(err, database.ErrMissing) {
		t.Fatalf("read of a missing database: %v", err)
	}
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Fatalf("a read created the database: %v", err)
	}

	if err := os.WriteFile(db, nil, 0o600); err != nil { // an empty file: SQLite reads it as a database without tables
		t.Fatal(err)
	}
	if err := read(); !errors.Is(err, database.ErrUnsupported) {
		t.Fatalf("read of an empty database: %v", err)
	}
	if info, err := os.Stat(db); err != nil || info.Size() != 0 {
		t.Fatalf("a read changed the unsupported database: %v %v", info, err)
	}
}
