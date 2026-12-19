package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/StillJC/e-AmuseLink/internal/catalog"
	"github.com/StillJC/e-AmuseLink/utils"
)

// gameData reads every row of every table but the catalog's, sqlite_sequence included, as text: what a catalog
// change must leave exactly as it was.
func gameData(t *testing.T, path string) map[string][]string {
	t.Helper()
	db, err := openFile(path, "ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var tables []string
	rows, err := db.Query("SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'catalog\\_%' ESCAPE '\\' ORDER BY name")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, n)
	}
	rows.Close()
	out := map[string][]string{}
	for _, table := range tables {
		cols := "rowid, *"
		if table == "sqlite_sequence" {
			cols = "*"
		}
		r, err := db.Query("SELECT " + cols + " FROM " + table + " ORDER BY 1")
		if err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		names, _ := r.Columns()
		for r.Next() {
			vals := make([]any, len(names))
			ptrs := make([]any, len(names))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := r.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			out[table] = append(out[table], fmt.Sprint(vals...))
		}
		if err := r.Err(); err != nil {
			t.Fatal(err)
		}
		r.Close()
	}
	return out
}

// checkCatalog fails unless the database holds exactly the built-in catalog.
func checkCatalog(t *testing.T, path string) {
	t.Helper()
	d, err := catalog.Builtin()
	if err != nil {
		t.Fatal(err)
	}
	db, err := openFile(path, "ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	v, digest, err := catalog.Stored(ctx, db)
	if err != nil || v != d.Version || digest != d.Digest() {
		t.Fatalf("catalog: version %d, digest match %v, %v", v, digest == d.Digest(), err)
	}
}

// catalogRows reads the catalog tables, to show that a refused or failed change left them as they were.
func catalogRows(t *testing.T, path string) (int64, string) {
	t.Helper()
	db, err := openFile(path, "ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	v, digest, err := catalog.Stored(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	return v, digest
}

// prepareOnce runs Prepare and closes the database again.
func prepareOnce(t *testing.T, s *Schemas, path, backups string, create bool) Report {
	t.Helper()
	h, report, err := Prepare(ctx, path, backups, s, create)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	return report
}

// A new database gets the catalog on its first start; Create alone makes the empty tables.
func TestNewDatabaseGetsCatalog(t *testing.T) {
	s := testSchemas(t)
	_, path, backups := setup(t)
	if report := prepareOnce(t, s, path, backups, true); !report.Created || report.Catalog != "" {
		t.Fatalf("report %+v", report)
	}
	checkCatalog(t, path)
}

// v2Rows is a version 2 database's content: the version 1 rows, and results and profiles stored with times.
var v2Rows = append(append([]string{"PRAGMA user_version = 2"}, v1Rows[1:]...),
	`INSERT INTO gf11dm10_scores (gdid, game_type, netid, courseid, seq_mode, flags, score, clear, combo, skill, perc, created_at) VALUES (42, 0, 12, -1, 2, 0, 800, 1, 30, 200, 70, 1797000000)`,
	`INSERT INTO gf8dm7_scores (game_type, musicid, seq, score, created_at) VALUES (1, 13, 0, 500, 1797000100)`,
	`UPDATE gf10dm9_card_profile SET created_at = 1796000000, updated_at = 1797000200 WHERE cardid = 'CARDC'`,
)

// A version 2 database is backed up, then given the catalog tables in one transaction; every other row, rowid and
// autoincrement sequence is kept as it was, and the catalog is filled.
func TestVersion2IsMigratedKeepingEveryRow(t *testing.T) {
	s := testSchemas(t)
	_, path, backups := setup(t)
	makeDB(t, path, historySQL(t, baselineV2), v2Rows...)
	if c := classifyFile(t, s, path); c.Kind != KindPreviousV2 {
		t.Fatalf("version 2 database classified %v", c.Kind)
	}
	before := gameData(t, path)

	h, report, err := Prepare(ctx, path, backups, s, false)
	if err != nil {
		t.Fatal(err)
	}
	if report.Found != KindPreviousV2 || !report.Migrated || !strings.Contains(report.Backup, fmt.Sprintf("before-v%d", CurrentVersion)) {
		t.Fatalf("report %+v", report)
	}
	c, err := s.Classify(ctx, h.DB)
	if err != nil || c.Kind != KindCurrent || c.UserVersion != CurrentVersion {
		t.Fatalf("after migration: %+v %v", c, err)
	}
	h.Close()
	if after := gameData(t, path); !reflect.DeepEqual(before, after) {
		t.Fatalf("rows changed:\nbefore %v\nafter  %v", before, after)
	}
	checkCatalog(t, path)
	if n := len(entries(t, backups)); n != 1 {
		t.Fatalf("%d backups", n)
	}
}

// A version 1 database goes through version 2 to 3 in one step, and gets the catalog.
func TestVersion1ReachesVersion3(t *testing.T) {
	s := testSchemas(t)
	_, path, backups := setup(t)
	makeDB(t, path, s.v1SQL, v1Rows...)
	h, report, err := Prepare(ctx, path, backups, s, false)
	if err != nil {
		t.Fatal(err)
	}
	h.Close()
	if report.Found != KindPreviousV1 || !report.Migrated {
		t.Fatalf("report %+v", report)
	}
	checkCatalog(t, path)
}

// A failing version 3 step leaves the version 2 database as it was.
func TestVersion3MigrationRollsBack(t *testing.T) {
	s := testSchemas(t)
	_, path, backups := setup(t)
	makeDB(t, path, historySQL(t, baselineV2), v2Rows...)
	before := hashFile(t, path)

	saved := migrationV3
	migrationV3 = append(append([]string{}, saved...), "CREATE TABLE catalog_song (x)")
	defer func() { migrationV3 = saved }()
	if h, _, err := Prepare(ctx, path, backups, s, false); err == nil {
		h.Close()
		t.Fatal("faulty migration accepted")
	}
	if hashFile(t, path) != before {
		t.Fatal("database changed by a failed migration")
	}
	if v := count(t, path, "PRAGMA user_version"); v != 2 {
		t.Fatalf("user_version %d", v)
	}
}

// migrationV3 must turn the frozen version 2 snapshot into the frozen version 3 snapshot, and while version 3 is
// current, that snapshot must be the current schema.
func TestVersion3MigrationIsFrozen(t *testing.T) {
	s := testSchemas(t)
	_, path, _ := setup(t)
	makeDB(t, path, historySQL(t, baselineV2))
	db, err := openFile(path, "rw")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range migrationV3 {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	got, err := shapeOf(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	frozen, err := shapeOfSQL(historySQL(t, "history/e-amuselink-v3.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if d := diff(frozen, got); len(d) != 0 {
		t.Fatalf("migration result differs from the version 3 snapshot: %s", d)
	}
	if d := diff(s.fingerprint, frozen); CurrentVersion == 3 && len(d) != 0 {
		t.Fatalf("version 3 snapshot differs from the current schema: %s", d)
	}
}

// A current database whose catalog is from another catalog data version (older, or newer when an older
// e-AmuseLink starts) gets this program's catalog on the next start, without a backup, and with every player, score and gameplay row unchanged.
func TestCatalogUpdateKeepsGameData(t *testing.T) {
	s := testSchemas(t)
	_, path, backups := setup(t)
	prepareOnce(t, s, path, backups, true)
	// An older catalog: another version, a song renamed, one missing, one number no longer known.
	makeDB(t, path, "UPDATE catalog_info SET data_version = data_version - 1",
		append(append([]string{}, v1Rows[1:]...),
			`UPDATE catalog_song SET title = 'OLD NAME' WHERE rowid = (SELECT MIN(rowid) FROM catalog_song)`,
			`DELETE FROM catalog_song WHERE rowid = (SELECT MAX(rowid) FROM catalog_song)`,
			`INSERT INTO catalog_song_number (family, kind, number, code) VALUES ('gf9dm8', 'music_num', 9999, 1)`)...)
	before := gameData(t, path)

	h, report, err := Prepare(ctx, path, backups, s, false)
	if err != nil {
		t.Fatal(err)
	}
	h.Close()
	if report.Migrated || report.Created || report.Found != KindCurrent {
		t.Fatalf("report %+v", report)
	}
	if after := gameData(t, path); !reflect.DeepEqual(before, after) {
		t.Fatalf("rows changed:\nbefore %v\nafter  %v", before, after)
	}
	checkCatalog(t, path)
	if n := count(t, path, "SELECT COUNT(*) FROM catalog_song WHERE title = 'OLD NAME'"); n != 0 {
		t.Fatal("old title kept")
	}
	if n := count(t, path, "SELECT COUNT(*) FROM catalog_song_number WHERE number = 9999"); n != 0 {
		t.Fatal("old number kept")
	}
	if n := len(entries(t, backups)); n != 0 {
		t.Fatalf("%d backups for a catalog update", n)
	}

	// The same catalog version again: nothing is written.
	sum := hashFile(t, path)
	h, _, err = Prepare(ctx, path, backups, s, false)
	if err != nil {
		t.Fatal(err)
	}
	h.Close()
	if hashFile(t, path) != sum {
		t.Fatal("database written although the catalog was current")
	}
}

func classifyFile(t *testing.T, s *Schemas, path string) Classification {
	t.Helper()
	db, err := openFile(path, "ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	c, err := s.Classify(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// freshDB makes a current database with the catalog and game rows, closed, and returns its path.
func freshDB(t *testing.T) (s *Schemas, path, backups string) {
	t.Helper()
	s = testSchemas(t)
	_, path, backups = setup(t)
	prepareOnce(t, s, path, backups, true)
	makeDB(t, path, "SELECT 1", v1Rows[1:]...)
	return s, path, backups
}

// A catalog of the right data version whose rows were lost or changed is found by its content and repaired, in a
// transaction, without a backup and without touching game rows; the repaired catalog is then left alone.
func TestSameVersionCatalogIsRepaired(t *testing.T) {
	for name, change := range map[string]string{
		"row missing":    "DELETE FROM catalog_song WHERE rowid = (SELECT MAX(rowid) FROM catalog_song)",
		"title changed":  "UPDATE catalog_song SET title = 'Wrong' WHERE rowid = (SELECT MIN(rowid) FROM catalog_song)",
		"number changed": "UPDATE catalog_song_number SET code = code + 1 WHERE rowid = 5",
		"extra row":      "INSERT INTO catalog_song_number (family, kind, number, code) VALUES ('gf10dm9', 'netid', 160, 951)",
		"course lost":    "DELETE FROM catalog_course_song",
		"tables emptied": "DELETE FROM catalog_song",
	} {
		t.Run(name, func(t *testing.T) {
			s, path, backups := freshDB(t)
			makeDB(t, path, change)
			before := gameData(t, path)
			if report := prepareOnce(t, s, path, backups, false); report.Catalog != "" || report.Migrated {
				t.Fatalf("report %+v", report)
			}
			checkCatalog(t, path)
			if after := gameData(t, path); !reflect.DeepEqual(before, after) {
				t.Fatal("game rows changed")
			}
			if n := len(entries(t, backups)); n != 0 {
				t.Fatalf("%d backups", n)
			}
			sum := hashFile(t, path)
			prepareOnce(t, s, path, backups, false)
			if hashFile(t, path) != sum {
				t.Fatal("a repaired catalog was written again")
			}
		})
	}
}

// failingExec fails the statement after the first n, as an interrupted replacement would.
type failingExec struct {
	catalog.Execer
	n   int
	err error
}

func (f *failingExec) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	if f.n == 0 {
		return nil, f.err
	}
	f.n--
	return f.Execer.ExecContext(ctx, q, args...)
}

// codedError carries a SQLite result code, as the driver's errors do.
type codedError int

func (c codedError) Error() string { return fmt.Sprintf("sqlite error %d", int(c)) }
func (c codedError) Code() int     { return int(c) }

// A replacement that fails part way, or writes something other than the built-in catalog, is rolled back
// completely: catalog and game rows are as they were, and the start goes on with the problem reported.
func TestInterruptedCatalogReplacement(t *testing.T) {
	for name, hook := range map[string]func(context.Context, catalog.Execer, *catalog.Data) error{
		"fails after deleting": func(ctx context.Context, tx catalog.Execer, d *catalog.Data) error {
			return catalog.Sync(ctx, &failingExec{Execer: tx, n: 5, err: errors.New("interrupted")}, d)
		},
		"fails after inserting": func(ctx context.Context, tx catalog.Execer, d *catalog.Data) error {
			return catalog.Sync(ctx, &failingExec{Execer: tx, n: 300, err: codedError(5)}, d) // SQLITE_BUSY
		},
		"writes other content": func(ctx context.Context, tx catalog.Execer, d *catalog.Data) error {
			if err := catalog.Sync(ctx, tx, d); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, "UPDATE catalog_song SET title = 'Wrong' WHERE rowid = 1")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, path, backups := freshDB(t)
			makeDB(t, path, "UPDATE catalog_info SET data_version = data_version + 1", "DELETE FROM catalog_course")
			before, beforeCatalog := gameData(t, path), func() [2]any { v, d := catalogRows(t, path); return [2]any{v, d} }()
			saved := syncCatalogTx
			syncCatalogTx = hook
			defer func() { syncCatalogTx = saved }()

			report := prepareOnce(t, s, path, backups, false)
			if !strings.Contains(report.Catalog, "unchanged") {
				t.Fatalf("report %+v", report)
			}
			if v, d := catalogRows(t, path); [2]any{v, d} != beforeCatalog {
				t.Fatal("catalog partly replaced")
			}
			if after := gameData(t, path); !reflect.DeepEqual(before, after) {
				t.Fatal("game rows changed")
			}
		})
	}
}

// Invalid built-in data does not stop a database from being made or used, and changes nothing in it.
func TestInvalidBuiltinCatalogDoesNotBlock(t *testing.T) {
	s, path, backups := freshDB(t)
	saved := builtinCatalog
	builtinCatalog = func() (*catalog.Data, error) { return catalog.Parse([]byte(`{"data_version": 0}`)) }
	defer func() { builtinCatalog = saved }()

	sum := hashFile(t, path)
	if report := prepareOnce(t, s, path, backups, false); !strings.Contains(report.Catalog, "invalid") {
		t.Fatalf("report %+v", report)
	}
	if hashFile(t, path) != sum {
		t.Fatal("database changed")
	}
	_, newPath, newBackups := setup(t)
	if report := prepareOnce(t, s, newPath, newBackups, true); !report.Created || report.Catalog == "" {
		t.Fatalf("new database: %+v", report)
	}
	if n := count(t, newPath, "SELECT COUNT(*) FROM catalog_song"); n != 0 {
		t.Fatalf("%d catalog rows from invalid data", n)
	}
}

// A storage failure while replacing the catalog is not absorbed: the start fails, and the database is unchanged.
func TestCatalogStorageFailureStopsStart(t *testing.T) {
	for _, code := range []int{10, 11, 13, 26, 10 | 3<<8} { // IOERR, CORRUPT, FULL, NOTADB, IOERR_WRITE
		s, path, backups := freshDB(t)
		makeDB(t, path, "DELETE FROM catalog_song")
		sum := hashFile(t, path)
		saved := syncCatalogTx
		syncCatalogTx = func(ctx context.Context, tx catalog.Execer, d *catalog.Data) error {
			return catalog.Sync(ctx, &failingExec{Execer: tx, n: 20, err: codedError(code)}, d)
		}
		h, _, err := Prepare(ctx, path, backups, s, false)
		syncCatalogTx = saved
		if err == nil {
			h.Close()
			t.Fatalf("code %d: start went on", code)
		}
		if hashFile(t, path) != sum {
			t.Fatalf("code %d: database changed", code)
		}
	}
}

// A COMMIT that really fails (another connection's open read keeps SQLite from writing, so COMMIT returns
// SQLITE_BUSY and leaves the transaction open) is rolled back, the start goes on with the problem reported, and no
// connection of the pool the game services then use is left inside the transaction.
func TestCatalogCommitFailureLeavesPoolUsable(t *testing.T) {
	s, path, backups := freshDB(t)
	makeDB(t, path, "DELETE FROM catalog_course_song")
	before, beforeCatalog := gameData(t, path), func() [2]any { v, d := catalogRows(t, path); return [2]any{v, d} }()

	reader, err := openFile(path, "ro")
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	rows, err := reader.QueryContext(ctx, "SELECT * FROM catalog_song")
	if err != nil {
		t.Fatal(err)
	}
	if !rows.Next() {
		t.Fatal("no catalog rows to hold a read lock with")
	}

	h, report, err := Prepare(ctx, path, backups, s, false)
	rows.Close()
	if err != nil {
		t.Fatalf("start failed: %v", err)
	}
	defer h.Close()
	if report.Catalog != "the song catalog could not be replaced and was left unchanged" {
		t.Fatalf("report %+v", report)
	}
	if v, d := catalogRows(t, path); [2]any{v, d} != beforeCatalog {
		t.Fatal("catalog partly replaced")
	}
	if after := gameData(t, path); !reflect.DeepEqual(before, after) {
		t.Fatal("game rows changed")
	}

	// Every pooled connection can begin a write transaction of its own.
	conns := make([]*sql.Conn, 3)
	for i := range conns {
		if conns[i], err = h.DB.Conn(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for i, c := range conns {
		if _, err := c.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
			t.Fatalf("connection %d: %v", i, err)
		}
		if _, err := c.ExecContext(ctx, "ROLLBACK"); err != nil {
			t.Fatal(err)
		}
		c.Close()
	}
	// And game writes then commit, as the game services make them.
	for i := 0; i < 3; i++ {
		_, err := utils.InTx(ctx, h.DB, func(tx *sql.Tx) (struct{}, error) {
			_, err := tx.ExecContext(ctx, `INSERT INTO gf10dm9_scores (cardid, game_type, netid, seq_mode, flags, score,
				clear, combo, skill, perc) VALUES ('X', 0, 1, 1, 0, 10, 0, 0, 0, 0)`)
			return struct{}{}, err
		})
		if err != nil {
			t.Fatalf("game write %d: %v", i, err)
		}
	}
	if n := count(t, path, "SELECT COUNT(*) FROM gf10dm9_scores WHERE cardid = 'X'"); n != 3 {
		t.Fatalf("%d game writes stored", n)
	}
}

// Problems reported for the catalog are fixed texts: no error detail reaches the log.
func TestCatalogProblemsAreControlled(t *testing.T) {
	secret := "detail-that-must-not-appear"
	for name, c := range map[string]struct {
		builtin func() (*catalog.Data, error)
		sync    func(context.Context, catalog.Execer, *catalog.Data) error
	}{
		"invalid built-in data": {builtin: func() (*catalog.Data, error) { return nil, errors.New(secret) }},
		"replacement failure": {sync: func(context.Context, catalog.Execer, *catalog.Data) error {
			return codedError(5)
		}},
		"wrapped detail": {sync: func(context.Context, catalog.Execer, *catalog.Data) error {
			return fmt.Errorf("%s: %w", secret, codedError(19))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			s, path, backups := freshDB(t)
			makeDB(t, path, "DELETE FROM catalog_song")
			savedB, savedS := builtinCatalog, syncCatalogTx
			defer func() { builtinCatalog, syncCatalogTx = savedB, savedS }()
			if c.builtin != nil {
				builtinCatalog = c.builtin
			}
			if c.sync != nil {
				syncCatalogTx = c.sync
			}
			report := prepareOnce(t, s, path, backups, false)
			if report.Catalog == "" || strings.Contains(report.Catalog, secret) || strings.Contains(report.Catalog, "sqlite") {
				t.Fatalf("problem %q", report.Catalog)
			}
		})
	}
}

// Read-only and permission failures are storage failures, as are the others; busy, locked and constraint errors
// only leave the catalog as it was.
func TestStorageErrorClassification(t *testing.T) {
	for code, fatal := range map[int]bool{3: true, 7: true, 8: true, 8 | 1<<8: true, 10: true, 11: true, 13: true, 14: true,
		23: true, 26: true, 5: false, 6: false, 19: false, 1: false} {
		if got := storageError(fmt.Errorf("x: %w", codedError(code))); got != fatal {
			t.Errorf("code %d: storage error %v", code, got)
		}
	}
	if !storageError(context.Canceled) || storageError(errors.New("other")) {
		t.Error("non-SQLite errors")
	}
}
