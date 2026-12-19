package database

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// v1Rows fills every table schema version 2 changes, with values a test can compare afterwards, in a database made
// by e-AmuseLink S3 (schema version 1).
var v1Rows = []string{
	"PRAGMA user_version = 1",
	`INSERT INTO gf8dm7_scores (game_type, musicid, seq, score) VALUES (0, 11, 1, 700), (1, 12, 2, 800)`,
	`INSERT INTO gf8dm7_ranked_scores (game_type, musicid, seq, score, flags, name) VALUES (0, 11, 1, 700, 700, 'AAA')`,
	`INSERT INTO gf8dm7puv_card_profile (game_type, cardid, name, color, recovery, styles, hidden, expired) VALUES (0, 'CARDA', 'PUV', 1, 2, 3, 4, 1)`,
	`INSERT INTO gf8dm7puv_puzzles (game_type, cardid, number, flags, out) VALUES (0, 'CARDA', 0, 9, 1)`,
	`INSERT INTO gf8dm7puv_scores (cardid, game_type, musicid, musicnum, seq, score, flags, clear, skill, combo, encore, extra) VALUES ('CARDA', 0, 1, 2, 3, 4, 5, 6, 7, 8, 1, 1)`,
	`INSERT INTO gf9dm8_card_profile (game_type, cardid, name, recovery, styles, hidden, skill, expired) VALUES (1, 'CARDB', 'NINE', 1, 2, 3, 4000, 0)`,
	`INSERT INTO gf9dm8_puzzles (game_type, cardid, number, flags, out) VALUES (1, 'CARDB', 0, 3, 0)`,
	`INSERT INTO gf9dm8_scores (cardid, game_type, music_num, seq_mode, score, flags, clear, skill, combo) VALUES ('CARDB', 1, 5, 1, 900, 0, 1, 200, 50)`,
	`INSERT INTO gf10dm9_card_profile (game_type, cardid, name, pass, type, update_flag, recovery, skill, expired) VALUES (0, 'CARDC', 'TEN', '1234', 1, 2, 3, 5000, 0)`,
	`INSERT INTO gf10dm9_scores (cardid, game_type, netid, courseid, seq_mode, flags, score, clear, combo, skill, perc) VALUES ('CARDC', 0, 7, 0, 2, 0, 950, 1, 99, 300, 80)`,
	`INSERT INTO gf11dm10_card_profile (game_type, gdid, cardid, irid, name, pass, type, update_flag, puzzle_no, recovery, skill, expired) VALUES (1, 42, 'CARDD', 'IR1', 'ELEVEN', '5678', 0, 0, 3, 1, 6000, 0)`,
	`INSERT INTO gf11dm10_scores (gdid, game_type, netid, courseid, seq_mode, flags, score, clear, combo, skill, perc) VALUES (42, 1, -1, 4, 1, 0, 990, 1, 120, 310, 90)`,

	// More rows in every rebuilt table, with rowids that are neither consecutive nor in key order, and a gap left by
	// a deleted row: the migration must keep each row's rowid, not renumber the rows.
	`INSERT INTO gf8dm7puv_card_profile (rowid, game_type, cardid, name, color, recovery, styles, hidden, expired) VALUES (40, 1, 'CARDA2', 'PUV2', 5, 6, 7, 8, 0), (9, 0, 'CARDA3', 'PUV3', 0, 0, 0, 0, 0), (17, 0, 'CARDA4', 'GONE', 0, 0, 0, 0, 0)`,
	`INSERT INTO gf8dm7puv_puzzles (rowid, game_type, cardid, number, flags, out) VALUES (33, 1, 'CARDA2', 2, 1, 0), (8, 0, 'CARDA3', 5, 0, 1)`,
	`INSERT INTO gf9dm8_card_profile (rowid, game_type, cardid, name, recovery, styles, hidden, skill, expired) VALUES (12, 0, 'CARDB2', 'NINE2', 0, 0, 0, 10, 1), (5, 1, 'CARDB3', 'NINE3', 0, 0, 0, 20, 0)`,
	`INSERT INTO gf9dm8_puzzles (rowid, game_type, cardid, number, flags, out) VALUES (100, 0, 'CARDB2', 7, 2, 2), (3, 1, 'CARDB3', 1, 1, 1)`,
	`INSERT INTO gf10dm9_card_profile (rowid, game_type, cardid, name, pass, type, update_flag, recovery, skill, expired) VALUES (77, 1, 'CARDC2', 'TEN2', '0000', 0, 0, 0, 10, 0), (6, 0, 'CARDC3', 'GONE', '0000', 0, 0, 0, 0, 0), (21, 0, 'CARDC4', 'TEN4', '0000', 0, 0, 0, 30, 1)`,
	`INSERT INTO gf11dm10_card_profile (rowid, game_type, gdid, cardid, irid, name, pass, type, update_flag, puzzle_no, recovery, skill, expired) VALUES (64, 0, 7, 'CARDD2', 'IR7', 'ELEVEN2', '0000', 0, 0, 0, 0, 0, 0), (2, 1, 900, 'CARDD3', 'IR9', 'ELEVEN3', '0000', 1, 1, 1, 1, 1, 1)`,
	`DELETE FROM gf8dm7puv_card_profile WHERE cardid = 'CARDA4'`,
	`DELETE FROM gf10dm9_card_profile WHERE cardid = 'CARDC3'`,

	// Score ids with a gap and a deleted last id: the AUTOINCREMENT sequence (3) is ahead of the highest id (2).
	`INSERT INTO gf10dm9_scores (cardid, game_type, netid, courseid, seq_mode, flags, score, clear, combo, skill, perc) VALUES ('CARDC', 1, 8, 0, 3, 0, 400, 0, 9, 30, 10), ('CARDC2', 1, 9, 0, 1, 0, 1, 0, 0, 0, 0)`,
	`DELETE FROM gf10dm9_scores WHERE id = 3`,
}

// The tables version 2 changes: result tables gain created_at, profiles created_at and updated_at.
var (
	v2Results  = []string{"gf8dm7_scores", "gf8dm7_ranked_scores", "gf8dm7puv_scores", "gf9dm8_scores", "gf10dm9_scores", "gf11dm10_scores"}
	v2Profiles = []string{"gf8dm7puv_card_profile", "gf9dm8_card_profile", "gf10dm9_card_profile", "gf11dm10_card_profile"}
)

// v1Tables are the tables migrationV2 changes, with the columns they had in version 1; for the rebuilt tables, the
// rowid too.
var v1Tables = map[string]string{
	"gf8dm7_scores":          "id, game_type, musicid, seq, score",
	"gf8dm7_ranked_scores":   "id, game_type, musicid, seq, score, flags, name",
	"gf8dm7puv_card_profile": "rowid, game_type, cardid, name, color, recovery, styles, hidden, expired",
	"gf8dm7puv_puzzles":      "rowid, game_type, cardid, number, flags, out",
	"gf8dm7puv_scores":       "id, cardid, game_type, musicid, musicnum, seq, score, flags, clear, skill, combo, encore, extra",
	"gf9dm8_card_profile":    "rowid, game_type, cardid, name, recovery, styles, hidden, skill, expired",
	"gf9dm8_puzzles":         "rowid, game_type, cardid, number, flags, out",
	"gf9dm8_scores":          "id, cardid, game_type, music_num, seq_mode, score, flags, clear, skill, combo, encore, extra",
	"gf10dm9_card_profile":   "rowid, game_type, cardid, name, pass, type, update_flag, recovery, skill, expired",
	"gf10dm9_scores":         "id, cardid, game_type, netid, courseid, seq_mode, flags, score, clear, combo, skill, perc, irall, ircom",
	"gf11dm10_card_profile":  "rowid, game_type, gdid, cardid, irid, name, pass, type, update_flag, puzzle_no, recovery, skill, expired",
	"gf11dm10_scores":        "id, gdid, game_type, netid, courseid, seq_mode, flags, score, clear, combo, skill, perc, irall, ircom",
}

// snapshot reads the given columns of every row of a table, in a fixed order, as text.
func snapshot(t *testing.T, path, table, columns string) []string {
	t.Helper()
	db, err := openFile(path, "ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query("SELECT " + columns + " FROM " + table + " ORDER BY " + strings.Split(columns, ",")[0] + ", 2")
	if err != nil {
		t.Fatalf("%s: %v", table, err)
	}
	defer rows.Close()
	n := len(strings.Split(columns, ","))
	var out []string
	for rows.Next() {
		vals := make([]any, n)
		ptrs := make([]any, n)
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprint(vals...))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func snapshotAll(t *testing.T, path string) map[string][]string {
	t.Helper()
	all := map[string][]string{}
	for table, columns := range v1Tables {
		all[table] = snapshot(t, path, table, columns)
	}
	return all
}

// A version 1 database is backed up, then brought to version 2 in one transaction: every row is kept with the same
// values, the new columns are NULL in them (no time is invented), autoincrement continues where it was, and the
// result is exactly the schema a new database gets.
func TestVersion1IsMigratedKeepingEveryRow(t *testing.T) {
	s := testSchemas(t)
	_, path, backups := setup(t)
	makeDB(t, path, s.v1SQL, v1Rows...)
	before := snapshotAll(t, path)

	h, report, err := Prepare(ctx, path, backups, s, false)
	if err != nil {
		t.Fatal(err)
	}
	if report.Found != KindPreviousV1 || !report.Migrated || !strings.Contains(report.Backup, fmt.Sprintf("before-v%d", CurrentVersion)) {
		t.Fatalf("report %+v", report)
	}
	c, err := s.Classify(ctx, h.DB)
	if err != nil || c.Kind != KindCurrent || c.UserVersion != CurrentVersion {
		t.Fatalf("after migration: %+v %v", c, err)
	}
	h.Close()

	if after := snapshotAll(t, path); !reflect.DeepEqual(before, after) {
		t.Fatalf("rows changed:\nbefore %v\nafter  %v", before, after)
	}
	for _, table := range v2Results {
		if n := count(t, path, "SELECT COUNT(*) FROM "+table+" WHERE created_at IS NOT NULL"); n != 0 {
			t.Errorf("%s: %d rows got a time", table, n)
		}
	}
	for _, table := range v2Profiles {
		if n := count(t, path, "SELECT COUNT(*) FROM "+table+" WHERE created_at IS NOT NULL OR updated_at IS NOT NULL"); n != 0 {
			t.Errorf("%s: %d rows got a time", table, n)
		}
	}
	if n := count(t, path, "SELECT seq FROM sqlite_sequence WHERE name = 'gf10dm9_scores'"); n != 3 {
		t.Errorf("gf10dm9_scores sequence at %d", n)
	}
	if n := count(t, path, "SELECT COUNT(*) FROM gf10dm9_card_profile"); n != 3 {
		t.Errorf("%d GF10 profiles", n)
	}

	// The backup is the version 1 database as it was.
	if v := count(t, report.Backup, "PRAGMA user_version"); v != 1 {
		t.Fatalf("backup user_version %d", v)
	}
	if b := snapshotAll(t, report.Backup); !reflect.DeepEqual(before, b) {
		t.Fatal("backup differs from the database before migration")
	}

	// The same card can now have a profile for each instrument, but still only one per instrument.
	db, err := openFile(path, "rw")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mustExec := func(q string) {
		t.Helper()
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	mustExec(`INSERT INTO gf10dm9_card_profile (game_type, cardid, name, pass) VALUES (1, 'CARDC', 'TEN', '1234')`)
	mustExec(`INSERT INTO gf11dm10_card_profile (game_type, gdid, cardid, irid, name, pass) VALUES (0, 43, 'CARDD', 'IR2', 'ELEVEN', '5678')`)
	mustExec(`INSERT INTO gf9dm8_puzzles (game_type, cardid, number, flags, out) VALUES (1, 'CARDB', 1, 0, 0)`)
	// Since version 4, distinct cards may share an irid (see migrationV4).
	mustExec(`INSERT INTO gf11dm10_card_profile (game_type, gdid, cardid, irid, name, pass) VALUES (1, 45, 'CARDE', 'IR1', 'X', '0')`)
	for _, q := range []string{
		`INSERT INTO gf10dm9_card_profile (game_type, cardid, name, pass) VALUES (0, 'CARDC', 'X', '0')`,
		`INSERT INTO gf11dm10_card_profile (game_type, gdid, cardid, irid, name, pass) VALUES (1, 44, 'CARDD', 'IR3', 'X', '0')`,
		`INSERT INTO gf9dm8_puzzles (game_type, cardid, number, flags, out) VALUES (1, 'CARDB', 1, 0, 0)`,
	} {
		if _, err := db.Exec(q); err == nil {
			t.Errorf("accepted: %s", q)
		}
	}
	var id int64
	if err := db.QueryRow(`INSERT INTO gf10dm9_scores (cardid, game_type, seq_mode, flags, score, clear, combo, skill, perc) VALUES ('CARDC', 0, 1, 0, 1, 0, 0, 0, 0) RETURNING id`).Scan(&id); err != nil || id != 4 {
		t.Fatalf("next score id %d, %v", id, err)
	}
}

// Unversioned eamold databases of both recognized schemas go straight to version 2, after one backup.
func TestLegacySchemasReachVersion2(t *testing.T) {
	s := testSchemas(t)
	for _, c := range []struct {
		name, schema string
		want         Kind
	}{
		{"current eamold", s.v1SQL, KindLegacyCurrent},
		{"June 2024 release", historySQL(t, baselineRelease2024), KindLegacyRelease2024},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, path, backups := setup(t)
			makeDB(t, path, c.schema, scoreRow)
			h, report, err := Prepare(ctx, path, backups, s, false)
			if err != nil {
				t.Fatal(err)
			}
			h.Close()
			if report.Found != c.want || !report.Migrated || len(entries(t, backups)) != 1 {
				t.Fatalf("report %+v, backups %v", report, entries(t, backups))
			}
			if v := count(t, path, "PRAGMA user_version"); v != CurrentVersion {
				t.Fatalf("user_version %d", v)
			}
			if n := count(t, path, "SELECT COUNT(*) FROM gf8dm7puv_scores WHERE score = 4 AND created_at IS NULL"); n != 1 {
				t.Fatalf("%d rows kept", n)
			}
		})
	}
}

// A failure part way through the version 2 migration leaves the version 1 database exactly as it was.
func TestVersion2MigrationRollsBack(t *testing.T) {
	s := testSchemas(t)
	_, path, _ := setup(t)
	makeDB(t, path, s.v1SQL, v1Rows...)
	before := hashFile(t, path)

	db, err := openFile(path, "rw")
	if err != nil {
		t.Fatal(err)
	}
	// Fail after the tables have been rebuilt, before the version is recorded.
	err = apply(ctx, db, append(migrationV2[:len(migrationV2):len(migrationV2)], "INSERT INTO no_such_table VALUES (1)"), s)
	db.Close()
	if err == nil {
		t.Fatal("faulty migration applied")
	}
	if hashFile(t, path) != before {
		t.Fatal("database changed by a failed migration")
	}
	if v := count(t, path, "PRAGMA user_version"); v != 1 {
		t.Fatalf("user_version %d", v)
	}
}

// The migration is frozen: applied to the version 1 snapshot it gives exactly the frozen version 2 snapshot, which
// does not move with the schema files. While version 2 is current, that snapshot is also the current schema; a
// version 3 replaces only the second check.
func TestVersion2MigrationIsFrozen(t *testing.T) {
	s := testSchemas(t)
	_, path, _ := setup(t)
	makeDB(t, path, s.v1SQL)
	db, err := openFile(path, "rw")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range migrationV2 {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	got, err := shapeOf(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	frozen, err := shapeOfSQL(historySQL(t, "history/e-amuselink-v2.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if d := diff(frozen, got); len(d) != 0 {
		t.Fatalf("migration result differs from the version 2 snapshot: %s", d)
	}
	if d := diff(s.fingerprint, frozen); CurrentVersion == 2 && len(d) != 0 {
		t.Fatalf("version 2 snapshot differs from the current schema: %s", d)
	}
	for table := range v1Tables {
		if _, ok := s.v1[table]; !ok {
			t.Errorf("%s is not in the version 1 snapshot", table)
		}
	}
}

// A backup made before version 2 can still be restored; it is brought up to date, after a backup of its own, when
// the game service next starts. A version 2 backup restores as it is.
func TestVersion1BackupsCanBeRestored(t *testing.T) {
	s := testSchemas(t)
	dir, path, backups := setup(t)
	if err := Create(path, s); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(dir, "v1.db")
	makeDB(t, old, s.v1SQL, v1Rows...)
	before := snapshotAll(t, old)

	if _, err := Restore(ctx, old, path, backups, s); err != nil {
		t.Fatal(err)
	}
	if v := count(t, path, "PRAGMA user_version"); v != 1 {
		t.Fatalf("restored user_version %d", v)
	}
	h, report, err := Prepare(ctx, path, backups, s, false)
	if err != nil {
		t.Fatal(err)
	}
	h.Close()
	if report.Found != KindPreviousV1 || !report.Migrated {
		t.Fatalf("report %+v", report)
	}
	if after := snapshotAll(t, path); !reflect.DeepEqual(before, after) {
		t.Fatal("restored rows changed by the migration")
	}

	// A backup of the version 2 database restores unchanged.
	db, err := openFile(path, "rw")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO gf8dm7_scores (game_type, musicid, seq, score, created_at) VALUES (0, 1, 1, 1, ?)`, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	b, err := Backup(ctx, db, backups, "test", s)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	r, err := Check(ctx, b, s)
	if err != nil || r.Classification.Kind != KindCurrent {
		t.Fatalf("backup %+v %v", r.Classification, err)
	}
	if _, err := Restore(ctx, b, path, backups, s); err != nil {
		t.Fatal(err)
	}
	if n := count(t, path, "SELECT COUNT(*) FROM gf8dm7_scores WHERE created_at IS NOT NULL"); n != 1 {
		t.Fatalf("%d timed rows after restoring the version 2 backup", n)
	}
}

// A database at version 1 whose tables differ from the snapshot is not taken for version 1.
func TestVersion1WithOtherTablesIsRefused(t *testing.T) {
	s := testSchemas(t)
	_, path, backups := setup(t)
	makeDB(t, path, s.v1SQL, "PRAGMA user_version = 1", "ALTER TABLE gf10dm9_scores ADD COLUMN created_at INTEGER")
	before := hashFile(t, path)
	if h, _, err := Prepare(ctx, path, backups, s, false); err == nil {
		h.Close()
		t.Fatal("accepted")
	}
	if hashFile(t, path) != before {
		t.Fatal("changed")
	}
	if _, err := os.Stat(backups); err == nil && len(entries(t, backups)) != 0 {
		t.Fatal("backup made")
	}
}
