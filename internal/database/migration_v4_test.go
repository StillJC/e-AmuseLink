package database

import (
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// v3Rows is a version 3 database's content: the version 2 rows, with GF11/DM10 profiles that carry times.
var v3Rows = append(append([]string{"PRAGMA user_version = 3"}, v2Rows[1:]...),
	`UPDATE gf11dm10_card_profile SET created_at = 1796500000, updated_at = 1797500000 WHERE cardid = 'CARDD'`,
)

// A version 3 database is backed up, then has its GF11/DM10 profile table rebuilt in one transaction. Every row,
// rowid, identifier, time and autoincrement sequence stays as it was, and the backup is the version 3 database an
// older e-AmuseLink can restore.
func TestVersion3IsMigratedKeepingEveryRow(t *testing.T) {
	s := testSchemas(t)
	_, path, backups := setup(t)
	makeDB(t, path, historySQL(t, baselineV3), v3Rows...)
	if c := classifyFile(t, s, path); c.Kind != KindPreviousV3 {
		t.Fatalf("version 3 database classified %v", c.Kind)
	}
	before := gameData(t, path)

	h, report, err := Prepare(ctx, path, backups, s, false)
	if err != nil {
		t.Fatal(err)
	}
	if report.Found != KindPreviousV3 || !report.Migrated || !strings.Contains(report.Backup, "before-v4") {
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

	names := entries(t, backups)
	if len(names) != 1 {
		t.Fatalf("%d backups", len(names))
	}
	backup := filepath.Join(backups, names[0])
	if c := classifyFile(t, s, backup); c.Kind != KindPreviousV3 || c.UserVersion != 3 {
		t.Fatalf("backup classified %v version %d", c.Kind, c.UserVersion)
	}
	if got := gameData(t, backup); !reflect.DeepEqual(before, got) {
		t.Fatalf("backup rows differ:\nbefore %v\nbackup %v", before, got)
	}
}

// A version 1 or 2 database goes through every step to version 4 at once.
func TestEarlierVersionsReachVersion4(t *testing.T) {
	s := testSchemas(t)
	for _, v := range []struct {
		name string
		sql  func() string
		rows []string
		kind Kind
	}{
		{"version 1", func() string { return s.v1SQL }, v1Rows, KindPreviousV1},
		{"version 2", func() string { return historySQL(t, baselineV2) }, v2Rows, KindPreviousV2},
	} {
		t.Run(v.name, func(t *testing.T) {
			_, path, backups := setup(t)
			makeDB(t, path, v.sql(), v.rows...)
			h, report, err := Prepare(ctx, path, backups, s, false)
			if err != nil {
				t.Fatal(err)
			}
			c, err := s.Classify(ctx, h.DB)
			h.Close()
			if report.Found != v.kind || !report.Migrated || err != nil || c.Kind != KindCurrent {
				t.Fatalf("report %+v, now %v %v", report, c.Kind, err)
			}
			if n := count(t, path, "SELECT COUNT(*) FROM gf11dm10_card_profile"); n != 3 {
				t.Fatalf("%d GF11/DM10 profiles, want 3", n)
			}
		})
	}
}

// A failing version 4 step leaves the version 3 database as it was.
func TestVersion4MigrationRollsBack(t *testing.T) {
	s := testSchemas(t)
	_, path, backups := setup(t)
	makeDB(t, path, historySQL(t, baselineV3), v3Rows...)
	before := hashFile(t, path)

	saved := migrationV4
	// Fails after the copy and the DROP, so that the rollback has a rebuilt table to undo.
	migrationV4 = append(append([]string{}, saved[:3]...), "ALTER TABLE gf11dm10_card_profile_v4 RENAME TO gf8dm7_scores")
	defer func() { migrationV4 = saved }()
	if h, _, err := Prepare(ctx, path, backups, s, false); err == nil {
		h.Close()
		t.Fatal("faulty migration accepted")
	}
	if hashFile(t, path) != before {
		t.Fatal("database changed by a failed migration")
	}
	if v := count(t, path, "PRAGMA user_version"); v != 3 {
		t.Fatalf("user_version %d", v)
	}
}

// migrationV4 must turn the frozen version 3 snapshot into the frozen version 4 snapshot, and while version 4 is
// current, that snapshot must be the current schema.
func TestVersion4MigrationIsFrozen(t *testing.T) {
	s := testSchemas(t)
	_, path, _ := setup(t)
	makeDB(t, path, historySQL(t, baselineV3))
	db, err := openFile(path, "rw")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range migrationV4 {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	got, err := shapeOf(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	frozen, err := shapeOfSQL(historySQL(t, "history/e-amuselink-v4.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if d := diff(frozen, got); len(d) != 0 {
		t.Fatalf("migration result differs from the version 4 snapshot: %s", d)
	}
	if d := diff(s.fingerprint, frozen); CurrentVersion == 4 && len(d) != 0 {
		t.Fatalf("version 4 snapshot differs from the current schema: %s", d)
	}
}

// After version 4, distinct cards may share an irid, as the games can derive one irid for two cards. A card still
// has at most one profile per instrument, and its gdid is still its key.
func TestVersion4IRIDIsNotAnIdentity(t *testing.T) {
	s := testSchemas(t)
	_, path, backups := setup(t)
	makeDB(t, path, historySQL(t, baselineV3), v3Rows...)
	prepareOnce(t, s, path, backups, false)
	db, err := openFile(path, "rw")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	insert := func(gameType, gdid int, card string) error {
		_, err := db.Exec(fmt.Sprintf(`INSERT INTO gf11dm10_card_profile (game_type, gdid, cardid, irid, name, pass)
			VALUES (%d, %d, '%s', 'IR1', 'X', '0000')`, gameType, gdid, card))
		return err
	}
	// v1Rows holds a drum profile for CARDD, gdid 42, with irid IR1.
	if err := insert(1, 43, "OTHERCARD"); err != nil {
		t.Errorf("a second card with the same irid was refused: %v", err)
	}
	if err := insert(1, 44, "CARDD"); err == nil {
		t.Error("a second drum profile for one card was accepted")
	}
	if err := insert(1, 42, "THIRDCARD"); err == nil {
		t.Error("a duplicate (game_type, gdid) was accepted")
	}
}
