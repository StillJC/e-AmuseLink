package utils

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// One connection, so that a transaction left open on it would show in every later query. A file, not :memory:,
// because database/sql discards the connection of a canceled transaction, and a new connection to :memory: would
// be an empty database.
func testDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "t.db")+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	db.SetConnMaxIdleTime(0)
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE t (x INTEGER);
		CREATE TABLE parent (id INTEGER PRIMARY KEY);
		CREATE TABLE child (p INTEGER REFERENCES parent (id) DEFERRABLE INITIALLY DEFERRED)`); err != nil {
		t.Fatal(err)
	}
	return db
}

func count(t *testing.T, db *sql.DB) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var n int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM t").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func insert(tx *sql.Tx) (int, error) {
	_, err := tx.Exec("INSERT INTO t VALUES (1)")
	return 7, err
}

func TestInTxCommits(t *testing.T) {
	db := testDB(t)
	got, err := InTx(context.Background(), db, insert)
	if err != nil || got != 7 || count(t, db) != 1 {
		t.Fatalf("got %d %v, %d rows", got, err, count(t, db))
	}
}

func TestInTxRollsBackOnError(t *testing.T) {
	db := testDB(t)
	_, err := InTx(context.Background(), db, func(tx *sql.Tx) (int, error) {
		insert(tx)
		return 7, errors.New("later step failed")
	})
	if err == nil || count(t, db) != 0 {
		t.Fatalf("err %v, %d rows", err, count(t, db))
	}
}

func TestInTxRollsBackOnPanic(t *testing.T) {
	db := testDB(t)
	func() {
		defer func() { recover() }()
		InTx(context.Background(), db, func(tx *sql.Tx) (int, error) {
			insert(tx)
			panic("handler bug")
		})
	}()
	if n := count(t, db); n != 0 {
		t.Fatalf("%d rows after a panic", n)
	}
}

// A failed COMMIT leaves SQLite's transaction open; InTx rolls it back on the same connection, so its result is an
// error, nothing is kept, and the pool's only connection is usable and not inside a transaction afterwards.
func TestInTxCommitFailure(t *testing.T) {
	db := testDB(t)
	got, err := InTx(context.Background(), db, func(tx *sql.Tx) (int, error) {
		insert(tx)
		_, err := tx.Exec("INSERT INTO child VALUES (1)") // breaks a deferred foreign key: COMMIT fails
		return 7, err
	})
	if err == nil || got != 0 {
		t.Fatalf("commit failure returned %d, %v", got, err)
	}
	if n := count(t, db); n != 0 {
		t.Fatalf("%d rows after a failed commit", n)
	}
	if _, err := InTx(context.Background(), db, insert); err != nil {
		t.Fatalf("next transaction: %v", err)
	}
	if n := count(t, db); n != 1 {
		t.Fatalf("%d rows, want 1", n)
	}
}

// A canceled request rolls back what it wrote.
func TestInTxCanceled(t *testing.T) {
	db := testDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	_, err := InTx(ctx, db, func(tx *sql.Tx) (int, error) {
		insert(tx)
		cancel()
		return 7, nil
	})
	if err == nil {
		t.Fatal("canceled transaction committed")
	}
	if n := count(t, db); n != 0 {
		t.Fatalf("%d rows", n)
	}
}

// A ROLLBACK that fails, leaving the transaction open, as SQLite's can. The connection then must not go back to the
// pool: the next user of the pool's only connection would be inside the transaction, see its uncommitted rows, and
// hold its locks.
type failingRollbackConn struct{ driver.Conn }
type failingRollbackTx struct{ driver.Tx }

func (c failingRollbackConn) Begin() (driver.Tx, error) {
	tx, err := c.Conn.(driver.ConnBeginTx).BeginTx(context.Background(), driver.TxOptions{})
	if err != nil {
		return nil, err
	}
	return failingRollbackTx{tx}, nil
}

func (failingRollbackTx) Rollback() error { return errors.New("simulated rollback failure") }

type failingRollbackDriver struct{ driver.Driver }

func (d failingRollbackDriver) Open(name string) (driver.Conn, error) {
	c, err := d.Driver.Open(name)
	if err != nil {
		return nil, err
	}
	return failingRollbackConn{c}, nil
}

var registerFailingRollback sync.Once

func failingRollbackDB(t *testing.T) *sql.DB {
	t.Helper()
	registerFailingRollback.Do(func() {
		base, _ := sql.Open("sqlite", "")
		sql.Register("sqlite-failing-rollback", failingRollbackDriver{base.Driver()})
		base.Close()
	})
	db, err := sql.Open("sqlite-failing-rollback", filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec("CREATE TABLE t (x INTEGER)"); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestInTxDiscardsTheConnectionWhenRollbackFails(t *testing.T) {
	for _, c := range []struct {
		name string
		fn   func(*sql.Tx) (int, error)
	}{
		{"error", func(tx *sql.Tx) (int, error) {
			insert(tx)
			return 7, errors.New("later step failed")
		}},
		{"panic", func(tx *sql.Tx) (int, error) {
			insert(tx)
			panic("handler bug")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			db := failingRollbackDB(t)
			var err error
			func() {
				defer func() { recover() }()
				_, err = InTx(context.Background(), db, c.fn)
			}()
			if c.name == "error" && (err == nil || !strings.Contains(err.Error(), "simulated rollback failure")) {
				t.Fatalf("err %v", err)
			}
			// On the transaction's connection the uncommitted row would be visible; a new connection sees none.
			if n := count(t, db); n != 0 {
				t.Fatalf("the pool's connection is still inside the failed transaction: %d rows", n)
			}
			if _, err := db.Exec("INSERT INTO t VALUES (2)"); err != nil {
				t.Fatalf("write after the failed rollback: %v", err)
			}
		})
	}
}
