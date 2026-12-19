package database

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var ctx = context.Background()

func testSchemas(t *testing.T) *Schemas {
	t.Helper()
	s, err := LoadSchemas(os.DirFS(filepath.Join("..", "..")))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func historySQL(t *testing.T, file string) string {
	t.Helper()
	text, err := history.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

// makeDB writes a database as an older eamold would have: schema SQL, optional extra statements, no version.
func makeDB(t *testing.T, path, schema string, extra ...string) {
	t.Helper()
	db, err := openFile(path, "rwc")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, s := range append([]string{schema}, extra...) {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

func hashFile(t *testing.T, path string) [32]byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(b)
}

func count(t *testing.T, path, query string) int {
	t.Helper()
	db, err := openFile(path, "ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(query).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func entries(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range es {
		names = append(names, e.Name())
	}
	return names
}

func setup(t *testing.T) (dir, dbPath, backups string) {
	dir = t.TempDir()
	backups = filepath.Join(dir, "backups")
	if err := os.Mkdir(backups, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir, filepath.Join(dir, "server.db"), backups
}

const profileRow = `INSERT INTO gf8dm7puv_card_profile (game_type, cardid, name, color, recovery, styles, hidden) VALUES (0, 'TESTCARD', 'TEST', 1, 2, 3, 4)`
const scoreRow = `INSERT INTO gf8dm7puv_scores (cardid, game_type, musicid, musicnum, seq, score, flags, clear, skill, combo) VALUES ('TESTCARD', 0, 1, 2, 3, 4, 5, 6, 7, 8)`

func TestCreateMakesCurrentSchema(t *testing.T) {
	s := testSchemas(t)
	_, path, backups := setup(t)

	h, report, err := Prepare(ctx, path, backups, s, true)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	db := h.DB
	if !report.Created || report.Migrated || report.Found != KindCurrent {
		t.Fatalf("report %+v", report)
	}
	c, err := s.Classify(ctx, db)
	if err != nil || c.Kind != KindCurrent || c.UserVersion != CurrentVersion {
		t.Fatalf("classified %+v, %v", c, err)
	}
	if n := len(entries(t, backups)); n != 0 {
		t.Fatalf("%d backups for a new database", n)
	}
}

func TestCreateNeverReplaces(t *testing.T) {
	s := testSchemas(t)
	_, path, _ := setup(t)
	if err := os.WriteFile(path, []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Create(path, s); err == nil {
		t.Fatal("created over an existing file")
	}
	if b, _ := os.ReadFile(path); string(b) != "existing" {
		t.Fatal("existing file changed")
	}
}

func TestMissingDatabaseIsNotCreated(t *testing.T) {
	s := testSchemas(t)
	dir, path, backups := setup(t)
	_, _, err := Prepare(ctx, path, backups, s, false)
	if !errors.Is(err, ErrMissing) {
		t.Fatalf("got %v", err)
	}
	if names := entries(t, dir); len(names) != 1 {
		t.Fatalf("files made: %v", names)
	}
}

func TestLegacyCurrentIsVersionedAfterBackup(t *testing.T) {
	s := testSchemas(t)
	_, path, backups := setup(t)
	makeDB(t, path, s.v1SQL, profileRow, scoreRow)

	h, report, err := Prepare(ctx, path, backups, s, false)
	if err != nil {
		t.Fatal(err)
	}
	h.Close()
	if report.Found != KindLegacyCurrent || !report.Migrated || report.Backup == "" {
		t.Fatalf("report %+v", report)
	}
	if n := count(t, path, "SELECT COUNT(*) FROM gf8dm7puv_scores"); n != 1 {
		t.Fatalf("%d scores after versioning", n)
	}
	if v := count(t, path, "PRAGMA user_version"); v != CurrentVersion {
		t.Fatalf("user_version %d", v)
	}
	// The backup is the database as it was: unversioned, same rows.
	if v := count(t, report.Backup, "PRAGMA user_version"); v != 0 {
		t.Fatalf("backup user_version %d", v)
	}
	if n := count(t, report.Backup, "SELECT COUNT(*) FROM gf8dm7puv_card_profile WHERE cardid = 'TESTCARD'"); n != 1 {
		t.Fatalf("backup has %d profiles", n)
	}
}

func TestRelease2024SchemaIsMigrated(t *testing.T) {
	s := testSchemas(t)
	_, path, backups := setup(t)
	makeDB(t, path, historySQL(t, baselineRelease2024), profileRow, scoreRow,
		`INSERT INTO gf10dm9_card_profile (game_type, cardid, name, pass) VALUES (0, 'GF10CARD', 'X', '0000')`)

	h, report, err := Prepare(ctx, path, backups, s, false)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	db := h.DB
	if report.Found != KindLegacyRelease2024 || !report.Migrated || report.Backup == "" {
		t.Fatalf("report %+v", report)
	}
	if c, _ := s.Classify(ctx, db); c.Kind != KindCurrent {
		t.Fatalf("after migration %+v", c)
	}
	if _, err := db.Exec(`INSERT INTO gf10dm9_ex_progress (game_type, cardid, exid) VALUES (0, 'GF10CARD', 1)`); err != nil {
		t.Fatalf("new table unusable: %v", err)
	}
	var n int
	db.QueryRow("SELECT (SELECT COUNT(*) FROM gf8dm7puv_scores) + (SELECT COUNT(*) FROM gf10dm9_card_profile)").Scan(&n)
	if n != 2 {
		t.Fatalf("rows after migration: %d", n)
	}
	if c := count(t, report.Backup, "SELECT COUNT(*) FROM sqlite_master WHERE name = 'gf10dm9_ex_progress'"); c != 0 {
		t.Fatal("backup taken after the change")
	}
}

func TestMigrationRollsBack(t *testing.T) {
	s := testSchemas(t)
	_, path, _ := setup(t)
	makeDB(t, path, historySQL(t, baselineRelease2024), scoreRow)
	before := hashFile(t, path)

	db, err := openFile(path, "rw")
	if err != nil {
		t.Fatal(err)
	}
	err = apply(ctx, db, append(append([]string{}, migrationRelease2024...), "NOT SQL"), s)
	if err == nil {
		t.Fatal("failing migration succeeded")
	}
	c, cerr := s.Classify(ctx, db)
	db.Close()
	if cerr != nil || c.Kind != KindLegacyRelease2024 || c.UserVersion != 0 {
		t.Fatalf("after rollback %+v %v", c, cerr)
	}
	if hashFile(t, path) != before {
		t.Fatal("file changed by a rolled-back migration")
	}
}

// Each refused database is left byte for byte as it was, and no backup is made of it.
func TestRefusedDatabasesAreUnchanged(t *testing.T) {
	s := testSchemas(t)
	cases := []struct {
		name  string
		make  func(t *testing.T, path string)
		want  error
		words string
	}{
		{"initial eamold schema", func(t *testing.T, p string) { makeDB(t, p, historySQL(t, baselineInitial), scoreRow) }, ErrUnsupported, "b8366f2"},
		{"newer version", func(t *testing.T, p string) {
			makeDB(t, p, s.current, fmt.Sprintf("PRAGMA user_version = %d", CurrentVersion+1))
		}, ErrUnsupported, "newer"},
		{"foreign version", func(t *testing.T, p string) { makeDB(t, p, s.v1SQL, "PRAGMA user_version = 77") }, ErrUnsupported, "77"},
		{"extra table", func(t *testing.T, p string) { makeDB(t, p, s.v1SQL, "CREATE TABLE mine (x)") }, ErrUnsupported, "unexpected table mine"},
		{"missing column", func(t *testing.T, p string) {
			makeDB(t, p, s.v1SQL, "ALTER TABLE gf9dm8_scores DROP COLUMN extra")
		}, ErrUnsupported, "gf9dm8_scores columns differ"},
		{"versioned but altered", func(t *testing.T, p string) {
			makeDB(t, p, s.v1SQL, "PRAGMA user_version = 1", "DROP TABLE gf8dm7_messages")
		}, ErrUnsupported, "missing table gf8dm7_messages"},
		{"no tables", func(t *testing.T, p string) { os.WriteFile(p, nil, 0o600) }, ErrUnsupported, "no tables"},
		{"not a database", func(t *testing.T, p string) {
			os.WriteFile(p, []byte(strings.Repeat("not a database ", 400)), 0o600)
		}, ErrCorrupt, ""},
		{"damaged page", func(t *testing.T, p string) {
			makeDB(t, p, s.v1SQL, scoreRow)
			b, _ := os.ReadFile(p)
			for i := 4096 * 2; i < 4096*3 && i < len(b); i++ {
				b[i] = 0xA5
			}
			os.WriteFile(p, b, 0o600)
		}, ErrCorrupt, ""},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, path, backups := setup(t)
			c.make(t, path)
			before := hashFile(t, path)

			h, _, err := Prepare(ctx, path, backups, s, true)
			if err == nil {
				h.Close()
				t.Fatal("accepted")
			}
			if !errors.Is(err, c.want) || !strings.Contains(err.Error(), c.words) {
				t.Fatalf("got %v", err)
			}
			if hashFile(t, path) != before {
				t.Fatal("refused database changed")
			}
			if names := entries(t, backups); len(names) != 0 {
				t.Fatalf("backups made: %v", names)
			}
		})
	}
}

// A database made by a schema tool from the same files differs in formatting, type case and how a column UNIQUE is
// written; it is still recognized. (This imitates such differences; no Atlas-made database was available.)
func TestRecognitionIgnoresFormatting(t *testing.T) {
	s := testSchemas(t)
	_, path, _ := setup(t)
	variant := strings.Replace(strings.ReplaceAll(s.v1SQL, "\r\n", "\n"), `CREATE TABLE gf8dm7puv_card_profile (
    game_type INTEGER NOT NULL,
    cardid TEXT NOT NULL UNIQUE,`, "CREATE TABLE `gf8dm7puv_card_profile` (\n `game_type` integer NOT NULL, `cardid` text NOT NULL,", 1)
	if !strings.Contains(variant, "`gf8dm7puv_card_profile`") {
		t.Fatal("schema text not found")
	}
	makeDB(t, path, variant, "CREATE UNIQUE INDEX gf8dm7puv_card_profile_cardid ON gf8dm7puv_card_profile (cardid)")

	db, _ := openFile(path, "ro")
	defer db.Close()
	c, err := s.Classify(ctx, db)
	if err != nil || c.Kind != KindLegacyCurrent {
		t.Fatalf("classified %+v %v", c, err)
	}
}

func TestBackupsAreVerifiedAndNeverReplaced(t *testing.T) {
	s := testSchemas(t)
	_, path, backups := setup(t)
	h, _, err := Prepare(ctx, path, backups, s, true)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	db := h.DB
	if _, err := db.Exec(scoreRow); err != nil {
		t.Fatal(err)
	}

	first, err := Backup(ctx, db, backups, "manual", s)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Backup(ctx, db, backups, "manual", s)
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("same name twice")
	}
	for _, b := range []string{first, second} {
		if n := count(t, b, "SELECT COUNT(*) FROM gf8dm7puv_scores"); n != 1 {
			t.Fatalf("%s has %d scores", b, n)
		}
		if v := count(t, b, "PRAGMA user_version"); v != CurrentVersion {
			t.Fatalf("%s user_version %d", b, v)
		}
	}
	if names := entries(t, backups); len(names) != 2 {
		t.Fatalf("backups folder: %v", names)
	}
}

func TestRestore(t *testing.T) {
	s := testSchemas(t)
	_, path, backups := setup(t)
	h, _, err := Prepare(ctx, path, backups, s, true)
	if err != nil {
		t.Fatal(err)
	}
	h.DB.Exec(scoreRow)
	backup, err := Backup(ctx, h.DB, backups, "manual", s)
	if err != nil {
		t.Fatal(err)
	}
	h.DB.Exec(scoreRow) // a second score, after the backup
	h.Close()

	kept, err := Restore(ctx, backup, path, backups, s)
	if err != nil {
		t.Fatal(err)
	}
	if n := count(t, path, "SELECT COUNT(*) FROM gf8dm7puv_scores"); n != 1 {
		t.Fatalf("restored database has %d scores", n)
	}
	if n := count(t, filepath.Join(kept, "server.db"), "SELECT COUNT(*) FROM gf8dm7puv_scores"); n != 2 {
		t.Fatalf("replaced database kept with %d scores", n)
	}
	if c, _ := Check(ctx, backup, s); c.Integrity != nil || c.Classification.Kind != KindCurrent {
		t.Fatalf("backup changed by restore: %+v", c)
	}
}

func TestRestoreRefusals(t *testing.T) {
	s := testSchemas(t)

	prepareCurrent := func(t *testing.T) (path, backups string, sum [32]byte) {
		_, path, backups = setup(t)
		h, _, err := Prepare(ctx, path, backups, s, true)
		if err != nil {
			t.Fatal(err)
		}
		h.DB.Exec(scoreRow)
		h.Close()
		return path, backups, hashFile(t, path)
	}

	cases := []struct {
		name string
		src  func(t *testing.T, dir string) string
	}{
		{"missing", func(t *testing.T, dir string) string { return filepath.Join(dir, "nope.db") }},
		{"not a database", func(t *testing.T, dir string) string {
			p := filepath.Join(dir, "bad.db")
			os.WriteFile(p, []byte(strings.Repeat("x", 8192)), 0o600)
			return p
		}},
		{"unsupported schema", func(t *testing.T, dir string) string {
			p := filepath.Join(dir, "old.db")
			makeDB(t, p, historySQL(t, baselineInitial))
			return p
		}},
		{"journal beside it", func(t *testing.T, dir string) string {
			p := filepath.Join(dir, "hot.db")
			makeDB(t, p, s.v1SQL)
			os.WriteFile(p+"-journal", []byte("x"), 0o600)
			return p
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path, backups, sum := prepareCurrent(t)
			src := c.src(t, t.TempDir())
			if _, err := Restore(ctx, src, path, backups, s); err == nil {
				t.Fatal("restored")
			}
			if hashFile(t, path) != sum {
				t.Fatal("current database changed")
			}
			if names := entries(t, backups); len(names) != 0 {
				t.Fatalf("backups folder: %v", names)
			}
		})
	}
}

func TestRestoreIntoEmptySlot(t *testing.T) {
	s := testSchemas(t)
	dir, path, backups := setup(t)
	src := filepath.Join(dir, "legacy.db")
	makeDB(t, src, s.v1SQL, scoreRow)

	kept, err := Restore(ctx, src, path, backups, s)
	if err != nil {
		t.Fatal(err)
	}
	if kept != "" {
		t.Fatalf("nothing was replaced, but %q kept", kept)
	}
	// A restored unversioned eamold database is versioned, after a backup, when it is next prepared.
	h, report, err := Prepare(ctx, path, backups, s, false)
	if err != nil {
		t.Fatal(err)
	}
	h.Close()
	if report.Found != KindLegacyCurrent || report.Backup == "" {
		t.Fatalf("report %+v", report)
	}
}
