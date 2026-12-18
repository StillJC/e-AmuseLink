package catalog

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

var ctx = context.Background()

// The built-in data is valid, and its coverage is what the report states.
func TestBuiltinIsValid(t *testing.T) {
	d, err := Builtin()
	if err != nil {
		t.Fatal(err)
	}
	c := d.Coverage()
	if c.Titles != 710 || c.Shortened != 48 || c.Numbers != 829 || c.Courses != 15 {
		t.Fatalf("coverage %+v", c)
	}
	again, err := Parse(embedded)
	if err != nil || again.Digest() != d.Digest() || len(d.Digest()) != 64 {
		t.Fatalf("digest not stable: %v", err)
	}
}

const small = `{"data_version": 3,
"songs": [{"family": "f", "code": 7, "title": "Seven", "complete": true}, {"family": "f", "code": 8, "title": "Eight <b>&", "complete": false}],
"numbers": [{"family": "f", "kind": "netid", "ambiguous": [[10, 12]], "map": [[0, 7], [1, 8]]}],
"courses": [{"family": "f", "number": 2, "name": "Course", "songs": [7, 8]}]}`

// Malformed data is an error, never a panic.
func TestParseRejectsMalformedData(t *testing.T) {
	if _, err := Parse([]byte(small)); err != nil {
		t.Fatalf("valid data refused: %v", err)
	}
	for name, change := range map[string][2]string{
		"not json":            {`{"data_version": 3,`, `{"data_version": 3,,`},
		"unknown field":       {`"data_version": 3,`, `"data_version": 3, "extra": 1,`},
		"version 0":           {`"data_version": 3`, `"data_version": 0`},
		"song twice":          {`{"family": "f", "code": 8,`, `{"family": "f", "code": 7,`},
		"control character":   {`"Seven"`, `"Sev\u0007en"`},
		"padded title":        {`"Seven"`, `" Seven"`},
		"empty family":        {`{"family": "f", "code": 7`, `{"family": "", "code": 7`},
		"unknown song":        {`[1, 8]`, `[1, 9]`},
		"number twice":        {`[1, 8]`, `[0, 8]`},
		"mapped ambiguous":    {`[[10, 12]]`, `[[1, 12]]`},
		"bad range":           {`[[10, 12]]`, `[[12, 10]]`},
		"course unknown song": {`"songs": [7, 8]`, `"songs": [7, 9]`},
		"list twice":          {`"map": [[0, 7], [1, 8]]}]`, `"map": [[0, 7], [1, 8]]}, {"family": "f", "kind": "netid", "map": []}]`},
	} {
		if !strings.Contains(small, change[0]) {
			t.Fatalf("%s: fixture text missing", name)
		}
		if _, err := Parse([]byte(strings.Replace(small, change[0], change[1], 1))); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// Nothing but white space may follow the document: not another value, and not a stray closing bracket, which
	// json.Decoder.More would let through.
	for _, tail := range []string{" {}", "]", "}", " x", "\x00", ",", " 1"} {
		if _, err := Parse([]byte(small + tail)); err == nil {
			t.Errorf("trailing %q accepted", tail)
		}
	}
	if _, err := Parse([]byte(small + " \n\t\r\n")); err != nil {
		t.Errorf("trailing white space refused: %v", err)
	}
}

func catalogDB(t *testing.T) *sql.DB {
	t.Helper()
	schema, err := os.ReadFile(filepath.Join("..", "..", "services", "catalog", "sql", "schema.sql"))
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(string(schema)); err != nil {
		t.Fatal(err)
	}
	return db
}

// What Sync writes reads back with the data's own digest; any change to a row, a type or the set of rows gives
// another digest.
func TestStoredDigest(t *testing.T) {
	for _, src := range []string{small, string(embedded)} {
		d, err := Parse([]byte(src))
		if err != nil {
			t.Fatal(err)
		}
		db := catalogDB(t)
		if v, digest, err := Stored(ctx, db); err != nil || v != 0 || digest == d.Digest() {
			t.Fatalf("empty tables: %d %v", v, err)
		}
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if err := Sync(ctx, tx, d); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		v, digest, err := Stored(ctx, db)
		if err != nil || v != d.Version || digest != d.Digest() {
			t.Fatalf("after Sync: version %d, digest match %v, %v", v, digest == d.Digest(), err)
		}
		for _, change := range []string{
			"DELETE FROM catalog_song WHERE rowid = (SELECT MAX(rowid) FROM catalog_song)",
			"UPDATE catalog_song SET title = title || 'x' WHERE rowid = (SELECT MIN(rowid) FROM catalog_song)",
			"UPDATE catalog_song SET title_complete = 'yes' WHERE rowid = (SELECT MIN(rowid) FROM catalog_song)",
			"UPDATE catalog_song_number SET code = code + 1 WHERE rowid = (SELECT MIN(rowid) FROM catalog_song_number)",
			"INSERT INTO catalog_song_number (family, kind, number, code) VALUES ('f', 'netid', 999, 7)",
			"UPDATE catalog_course SET name = 'Other' WHERE rowid = (SELECT MIN(rowid) FROM catalog_course)",
			"DELETE FROM catalog_course_song WHERE rowid = (SELECT MAX(rowid) FROM catalog_course_song)",
			"UPDATE catalog_course_song SET position = position + 10 WHERE rowid = (SELECT MAX(rowid) FROM catalog_course_song)",
			"DELETE FROM catalog_info",
		} {
			tx, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(change); err != nil {
				t.Fatalf("%s: %v", change, err)
			}
			if _, got, err := Stored(ctx, tx); err != nil || got == d.Digest() {
				t.Errorf("not detected (%v): %s", err, change)
			}
			tx.Rollback()
		}
	}
}
