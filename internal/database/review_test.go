package database

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// alter returns the current schema with one piece of SQL replaced, failing if the piece is not there exactly once.
// The piece is looked for from the definition of gf8dm7puv_card_profile on, so that text common to several tables
// changes only that one.
func alter(t *testing.T, s *Schemas, old, new string) string {
	t.Helper()
	text := strings.ReplaceAll(s.current, "\r\n", "\n")
	start := strings.Index(text, "CREATE TABLE gf8dm7puv_card_profile (")
	if start < 0 {
		t.Fatal("gf8dm7puv_card_profile not found")
	}
	i := strings.Index(text[start:], old)
	if i < 0 {
		t.Fatalf("schema text %q not found", old)
	}
	i += start
	return text[:i] + new + text[i+len(old):]
}

const profileTable = `CREATE TABLE gf8dm7puv_card_profile (
    game_type INTEGER NOT NULL,
    cardid TEXT NOT NULL UNIQUE,`

// classifyText builds an unversioned database from schema SQL and classifies it.
func classifyText(t *testing.T, s *Schemas, schema string, extra ...string) Classification {
	t.Helper()
	path := filepath.Join(t.TempDir(), "x.db")
	makeDB(t, path, schema, extra...)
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

// S1-03: each change to a recognized baseline that changes what the database enforces or how it compares values is
// refused, and the difference named; harmless rewrites of the same schema are still recognized.
func TestRecognitionSeesSemanticDifferences(t *testing.T) {
	s := testSchemas(t)
	refused := []struct{ name, old, new, words string }{
		{"column CHECK", "    expired INTEGER NOT NULL DEFAULT 0,\n\n    PRIMARY KEY(game_type, cardid)",
			"    expired INTEGER NOT NULL DEFAULT 0 CHECK (expired IN (0, 1)),\n\n    PRIMARY KEY(game_type, cardid)", "check"},
		{"table CHECK", "    PRIMARY KEY(game_type, cardid)\n);\n\nCREATE TABLE gf8dm7puv_puzzles",
			"    PRIMARY KEY(game_type, cardid),\n    CHECK (color >= 0)\n);\n\nCREATE TABLE gf8dm7puv_puzzles", "check"},
		{"foreign key", profileTable, strings.Replace(profileTable, "game_type INTEGER NOT NULL,",
			"game_type INTEGER NOT NULL REFERENCES gf8dm7puv_favorites(game_type) ON DELETE CASCADE,", 1), "foreign keys"},
		{"collation of a unique column", profileTable, strings.Replace(profileTable, "cardid TEXT NOT NULL UNIQUE",
			"cardid TEXT NOT NULL COLLATE NOCASE UNIQUE", 1), "nocase"},
		{"primary key order", "    expired INTEGER NOT NULL DEFAULT 0,\n\n    PRIMARY KEY(game_type, cardid)",
			"    expired INTEGER NOT NULL DEFAULT 0,\n\n    PRIMARY KEY(game_type DESC, cardid)", "primary keys"},
		{"conflict resolution", profileTable, strings.Replace(profileTable, "cardid TEXT NOT NULL UNIQUE",
			"cardid TEXT NOT NULL UNIQUE ON CONFLICT REPLACE", 1), "on conflict replace"},
		{"generated column", "    expired INTEGER NOT NULL DEFAULT 0,\n\n    PRIMARY KEY(game_type, cardid)",
			"    expired INTEGER NOT NULL AS (0) STORED,\n\n    PRIMARY KEY(game_type, cardid)", "generated"},
		{"STRICT", "    PRIMARY KEY(game_type, cardid)\n);\n\nCREATE TABLE gf8dm7puv_puzzles",
			"    PRIMARY KEY(game_type, cardid)\n) STRICT;\n\nCREATE TABLE gf8dm7puv_puzzles", "strict=1"},
		{"WITHOUT ROWID", "    PRIMARY KEY(game_type, cardid)\n);\n\nCREATE TABLE gf8dm7puv_puzzles",
			"    PRIMARY KEY(game_type, cardid)\n) WITHOUT ROWID;\n\nCREATE TABLE gf8dm7puv_puzzles", "without_rowid=1"},
	}
	for _, c := range refused {
		t.Run(c.name, func(t *testing.T) {
			got := classifyText(t, s, alter(t, s, c.old, c.new))
			if got.Kind != KindUnknown || !strings.Contains(strings.ToLower(strings.Join(got.Differences, "\n")), c.words) {
				t.Fatalf("classified %s: %q", got.Kind, got.Differences)
			}
		})
	}

	// A unique index in place of the column's UNIQUE constraint enforces the same rule, unless it is partial or on an
	// expression.
	withoutConstraint := alter(t, s, profileTable, strings.Replace(profileTable, "cardid TEXT NOT NULL UNIQUE", "cardid TEXT NOT NULL", 1))
	indexes := []struct {
		name, index string
		accepted    bool
	}{
		{"plain unique index", "CREATE UNIQUE INDEX u ON gf8dm7puv_card_profile (cardid)", true},
		{"partial unique index", "CREATE UNIQUE INDEX u ON gf8dm7puv_card_profile (cardid) WHERE cardid <> ''", false},
		{"expression unique index", "CREATE UNIQUE INDEX u ON gf8dm7puv_card_profile (lower(cardid))", false},
		{"unique index with another collation", "CREATE UNIQUE INDEX u ON gf8dm7puv_card_profile (cardid COLLATE NOCASE)", false},
	}
	for _, c := range indexes {
		t.Run(c.name, func(t *testing.T) {
			got := classifyText(t, s, withoutConstraint, c.index)
			if (got.Kind == KindLegacyCurrent) != c.accepted {
				t.Fatalf("classified %s: %q", got.Kind, got.Differences)
			}
		})
	}

	// Formatting, comments, quoting and letter case in clauses read from the text do not matter.
	a, err := shapeOfSQL("CREATE TABLE t (a INTEGER NOT NULL CHECK (a > 0) COLLATE NOCASE, b TEXT, UNIQUE (a, b) ON CONFLICT IGNORE)")
	if err != nil {
		t.Fatal(err)
	}
	b, err := shapeOfSQL("create table \"T\" ( -- comment\n `A` integer not null check(a>0) collate nocase,\n [b] text,\n" +
		" constraint named unique(\"a\",b) on conflict ignore /* more */ )")
	if err != nil {
		t.Fatal(err)
	}
	if d := diff(a, map[string]shape{"t": b["T"]}); len(d) != 0 {
		t.Fatalf("formatting changed the shape: %q", d)
	}
	c, _ := shapeOfSQL("CREATE TABLE t (a INTEGER NOT NULL CHECK (a >= 0) COLLATE NOCASE, b TEXT, UNIQUE (a, b) ON CONFLICT IGNORE)")
	if len(diff(a, c)) == 0 {
		t.Fatal("a different CHECK expression compared equal")
	}
}

// S1-04: a migration that runs without error but leaves the wrong schema is rolled back before it commits; the
// database and its backup are as they were.
func TestFaultyMigrationIsRolledBack(t *testing.T) {
	s := testSchemas(t)
	_, path, backups := setup(t)
	makeDB(t, path, historySQL(t, baselineRelease2024), profileRow, scoreRow)
	before := hashFile(t, path)

	saved := migrationRelease2024
	defer func() { migrationRelease2024 = saved }()
	// The right table with a column missing: valid SQL, wrong result.
	migrationRelease2024 = []string{`CREATE TABLE gf10dm9_ex_progress (game_type INTEGER NOT NULL, cardid TEXT NOT NULL,
		exid INTEGER NOT NULL, clear INTEGER NOT NULL DEFAULT 0, seen INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (game_type, cardid, exid))`}

	h, _, err := Prepare(ctx, path, backups, s, false)
	if err == nil {
		h.Close()
		t.Fatal("faulty migration accepted")
	}
	if !strings.Contains(err.Error(), "would not match the current schema") || !strings.Contains(err.Error(), "gf10dm9_ex_progress") {
		t.Fatalf("got %v", err)
	}
	if hashFile(t, path) != before {
		t.Fatal("database changed by a rolled-back migration")
	}
	names := entries(t, backups)
	if len(names) != 1 {
		t.Fatalf("backups: %v", names)
	}
	r, err := Check(ctx, filepath.Join(backups, names[0]), s)
	if err != nil || r.Integrity != nil || r.Classification.Kind != KindLegacyRelease2024 {
		t.Fatalf("backup %+v %v", r, err)
	}
	if n := count(t, filepath.Join(backups, names[0]), "SELECT COUNT(*) FROM gf8dm7puv_scores"); n != 1 {
		t.Fatalf("backup has %d scores", n)
	}
}

// S1-05: staging files have names of their own, so a file with an old predictable name is left alone.
func TestStagingLeavesOtherFilesAlone(t *testing.T) {
	s := testSchemas(t)
	dir, path, backups := setup(t)
	foreign := []string{
		path + ".new-" + strconv.Itoa(os.Getpid()),
		path + ".restore-" + strconv.Itoa(os.Getpid()),
		filepath.Join(backups, ".backup-"+strconv.Itoa(os.Getpid())+"-1.db"),
	}
	for _, f := range foreign {
		if err := os.WriteFile(f, []byte("not ours"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h, _, err := Prepare(ctx, path, backups, s, true)
	if err != nil {
		t.Fatal(err)
	}
	backup, err := Backup(ctx, h.DB, backups, "manual", s)
	if err != nil {
		t.Fatal(err)
	}
	h.Close()
	if _, err := Restore(ctx, backup, path, backups, s); err != nil {
		t.Fatal(err)
	}
	for _, f := range foreign {
		if b, err := os.ReadFile(f); err != nil || string(b) != "not ours" {
			t.Errorf("%s: %q %v", f, b, err)
		}
	}
	// Nothing else is left behind in the database's folder: server.db, the backups folder, the foreign files.
	if n := len(entries(t, dir)); n != 4 {
		t.Errorf("folder holds %v", entries(t, dir))
	}
}

// S1-05: publishing never replaces an existing file, and the source stays where it was.
func TestPublishNeverReplaces(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
	os.WriteFile(src, []byte("new"), 0o600)
	os.WriteFile(dst, []byte("old"), 0o600)
	if err := publish(src, dst); !errors.Is(err, errExists) {
		t.Fatalf("got %v", err)
	}
	if b, _ := os.ReadFile(dst); string(b) != "old" {
		t.Fatal("destination replaced")
	}
	if b, _ := os.ReadFile(src); string(b) != "new" {
		t.Fatal("source lost")
	}
	if err := publish(src, filepath.Join(dir, "free")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(src); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("source name still present after publishing")
	}
}

// S1-05: a restore that fails after the original files began moving, or while the copy is put in place, moves them
// all back unchanged and leaves no marker; one interrupted for good leaves the marker, and then the missing
// database is not created anew.
func TestRestoreRecoversFromFailures(t *testing.T) {
	s := testSchemas(t)

	setupWithSidecars := func(t *testing.T) (path, backups, backup string, sums map[string][32]byte) {
		_, path, backups = setup(t)
		h, _, err := Prepare(ctx, path, backups, s, true)
		if err != nil {
			t.Fatal(err)
		}
		backup, err = Backup(ctx, h.DB, backups, "manual", s)
		if err != nil {
			t.Fatal(err)
		}
		h.DB.Exec(scoreRow)
		h.Close()
		// Stand-ins for a WAL and shared-memory file left beside the database; Restore moves them, never opens them.
		os.WriteFile(path+"-wal", []byte("wal contents"), 0o600)
		os.WriteFile(path+"-shm", []byte("shm contents"), 0o600)
		sums = map[string][32]byte{}
		for _, f := range []string{path, path + "-wal", path + "-shm"} {
			sums[f] = hashFile(t, f)
		}
		return
	}

	for _, step := range []string{"moved", "moved-wal", "moved-shm", "publish"} {
		t.Run("failure at "+step, func(t *testing.T) {
			path, backups, backup, sums := setupWithSidecars(t)
			restoreFault = func(s string) error {
				if s == step {
					return errors.New("injected failure")
				}
				return nil
			}
			defer func() { restoreFault = nil }()

			_, err := Restore(ctx, backup, path, backups, s)
			if err == nil || !strings.Contains(err.Error(), "injected failure") || !strings.Contains(err.Error(), "nothing changed") {
				t.Fatalf("got %v", err)
			}
			for f, sum := range sums {
				if hashFile(t, f) != sum {
					t.Errorf("%s not restored unchanged", f)
				}
			}
			if names := entries(t, backups); len(names) != 1 {
				t.Errorf("backups folder: %v", names)
			}
			if len(InterruptedRestores(backups)) != 0 {
				t.Error("marker left after a recovered failure")
			}
		})
	}

	t.Run("interrupted for good", func(t *testing.T) {
		path, backups, backup, _ := setupWithSidecars(t)
		// Moving the files back is made to fail too, as after a crash part way.
		restoreFault = func(s string) error {
			if s == "moved-wal" {
				os.Mkdir(path, 0o700) // occupies the name, so the database cannot move back
				return errors.New("injected failure")
			}
			return nil
		}
		defer func() { restoreFault = nil }()
		if _, err := Restore(ctx, backup, path, backups, s); err == nil || !strings.Contains(err.Error(), "also failed") {
			t.Fatalf("got %v", err)
		}
		os.Remove(path)
		interrupted := InterruptedRestores(backups)
		if len(interrupted) != 1 {
			t.Fatalf("markers: %v", interrupted)
		}
		if _, err := os.Stat(filepath.Join(interrupted[0], "server.db")); err != nil {
			t.Fatalf("original not kept: %v", err)
		}
		// Even with creation allowed, a missing database is not created after an interrupted restore.
		_, _, err := Prepare(ctx, path, backups, s, true)
		if !errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), "interrupted") {
			t.Fatalf("got %v", err)
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("a database was created")
		}
	})
}

// S1-06: e-AmuseLink's own database files are made readable by their owner only (POSIX).
func TestNewFilesArePrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows files take their folder's access rules; see datadir")
	}
	s := testSchemas(t)
	_, path, backups := setup(t)
	h, _, err := Prepare(ctx, path, backups, s, true)
	if err != nil {
		t.Fatal(err)
	}
	backup, err := Backup(ctx, h.DB, backups, "manual", s)
	h.Close()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{path, backup} {
		info, err := os.Stat(f)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v %v", f, info.Mode(), err)
		}
	}
}

// S1-10: a database path is always opened as that exact file, whatever characters it contains, and a missing file
// is never created by opening it.
func TestPathsWithSpecialCharacters(t *testing.T) {
	s := testSchemas(t)
	names := []string{"a b#c%20d&e=f;g", "mode=memory", "ü é 漢字"}
	if runtime.GOOS != "windows" {
		names = append(names, "q?mode=memory", "file:x", `back\slash`)
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), name)
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			backups := filepath.Join(dir, "backups")
			os.Mkdir(backups, 0o700)
			path := filepath.Join(dir, "server.db")

			h, _, err := Prepare(ctx, path, backups, s, true)
			if err != nil {
				t.Fatal(err)
			}
			h.DB.Exec(scoreRow)
			h.Close()
			if n := count(t, path, "SELECT COUNT(*) FROM gf8dm7puv_scores"); n != 1 {
				t.Fatalf("%d scores in %s", n, path)
			}
			if got := entries(t, dir); len(got) != 2 {
				t.Fatalf("folder holds %v", got)
			}

			missing := filepath.Join(dir, "missing.db")
			db, err := openFile(missing, "rw")
			if err == nil {
				err = db.Ping()
				db.Close()
			}
			if err == nil {
				t.Fatal("opened a missing database")
			}
			if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("opening created the file")
			}
		})
	}
}
