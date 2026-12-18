// Package dbtest helps test the services' database writes against real SQLite. Failures are injected with ordinary
// SQLite objects added to the test database (triggers, a deferred foreign key), never with switches in the code
// under test.
package dbtest

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/beevik/etree"
	_ "modernc.org/sqlite"

	"github.com/StillJC/e-AmuseLink/internal/models"
)

// Open returns a new in-memory database holding the schema at schemaPath.
//
// It has one connection, so a query a handler makes on the connection pool while its transaction is open waits for
// that connection: Call's deadline turns such a mistake into a failed call. Foreign keys are enforced, for
// FailCommit; the service schemas declare none.
func Open(t *testing.T, schemaPath string) *sql.DB {
	t.Helper()
	conn, err := sql.Open("sqlite", ":memory:?_pragma=foreign_keys(1)&_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	conn.SetMaxOpenConns(1)
	conn.SetConnMaxLifetime(0)
	conn.SetConnMaxIdleTime(0)
	t.Cleanup(func() { conn.Close() })
	schema, err := os.ReadFile(schemaPath)
	if err != nil {
		t.Fatal(err)
	}
	Exec(t, conn, string(schema))
	return conn
}

func Exec(t *testing.T, conn *sql.DB, statements string) {
	t.Helper()
	if _, err := conn.Exec(statements); err != nil {
		t.Fatal(err)
	}
}

// Dispatcher is a service module.
type Dispatcher interface {
	Dispatch(models.MethodXmlElement) (any, error)
}

// Call sends one call, given as its XML element, to d, with a deadline.
func Call(t *testing.T, d Dispatcher, srcid, module, method, body string) (any, error) {
	t.Helper()
	doc := etree.NewDocument()
	if err := doc.ReadFromString(body); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return d.Dispatch(models.MethodXmlElement{
		Model:    "C08:J:B:A:2004000000",
		SourceId: srcid,
		Module:   module,
		Method:   method,
		Element:  doc.Root(),
		Ctx:      ctx,
	})
}

// FailWrites makes every op ("INSERT" or "UPDATE") on table fail, as a database error at that point would. An
// upsert counts as an INSERT.
func FailWrites(t *testing.T, conn *sql.DB, table, op string) {
	t.Helper()
	Exec(t, conn, fmt.Sprintf(`CREATE TRIGGER dbtest_fail_%[1]s_%[2]s BEFORE %[2]s ON %[1]s
		BEGIN SELECT RAISE(ABORT, 'injected failure'); END`, table, op))
}

// FailCommit makes the commit of every transaction that inserts into table fail, while each statement in it
// succeeds: the insert adds a row breaking a deferred foreign key, which SQLite checks only at COMMIT.
func FailCommit(t *testing.T, conn *sql.DB, table string) {
	t.Helper()
	Exec(t, conn, fmt.Sprintf(`
		CREATE TABLE IF NOT EXISTS dbtest_parent (id INTEGER PRIMARY KEY);
		CREATE TABLE IF NOT EXISTS dbtest_child (parent INTEGER REFERENCES dbtest_parent (id) DEFERRABLE INITIALLY DEFERRED);
		CREATE TRIGGER dbtest_commit_%[1]s AFTER INSERT ON %[1]s BEGIN INSERT INTO dbtest_child VALUES (1); END`, table))
}

// Rows counts the rows of every table, except dbtest's own.
func Rows(t *testing.T, conn *sql.DB) map[string]int {
	t.Helper()
	rows, err := conn.Query(`SELECT name FROM sqlite_schema WHERE type = 'table' AND name NOT LIKE 'dbtest%'`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		rows.Scan(&name)
		tables = append(tables, name)
	}
	rows.Close()
	counts := map[string]int{}
	for _, table := range tables {
		var n int
		if err := conn.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		counts[table] = n
	}
	return counts
}

// Unchanged fails the test if any table's row count differs from before.
func Unchanged(t *testing.T, conn *sql.DB, before map[string]int) {
	t.Helper()
	after := Rows(t, conn)
	for table, n := range before {
		if after[table] != n {
			t.Errorf("%s: %d rows, want %d (nothing written)", table, after[table], n)
		}
	}
}

// Injected fails the test unless err is the failure dbtest injected.
func Injected(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("got error %v, want one containing %q", err, want)
	}
}

// Timed fails the test unless query returns at least one row and every value it returns is a Unix time from
// from to to, inclusive: the times a write made between two readings of the clock.
func Timed(t *testing.T, conn *sql.DB, query string, from, to int64) {
	t.Helper()
	rows, err := conn.Query(query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var v sql.NullInt64
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		if !v.Valid || v.Int64 < from || v.Int64 > to {
			t.Errorf("%s: %v, want a time from %d to %d", query, v, from, to)
		}
		n++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Errorf("%s: no rows", query)
	}
}

// Int runs a query that returns one integer.
func Int(t *testing.T, conn *sql.DB, query string, args ...any) int64 {
	t.Helper()
	var v int64
	if err := conn.QueryRow(query, args...).Scan(&v); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return v
}
