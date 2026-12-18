package modules

import (
	"database/sql"
	"testing"

	"github.com/StillJC/e-AmuseLink/internal/dbtest"
	"github.com/StillJC/e-AmuseLink/services/gf8/models"
)

func newTestModule(t *testing.T) (*moduleLocal, *sql.DB) {
	t.Helper()
	conn := dbtest.Open(t, "../sql/schema.sql")
	return NewModuleLocal(conn, 1), conn
}

// GF8 results have no card: favorite songs, the shop's points and the stage scores used for rankings.
const gameEnd = `<gamedata method="gameend"><favorite nr="1" musicid="500?"/>` +
	`<shoprank point="5" shopname="TEST" pref="13"/>` +
	`<rank stage_nr="1" musicid="500?"><player no="0" seq="1?" score="1000?"/></rank></gamedata>`

func TestGameEndSavesWholeResultsAndKeepsRepeats(t *testing.T) {
	m, conn := newTestModule(t)
	for play, all := range []string{"1?", "2?"} {
		reply, err := dbtest.Call(t, m, "", "gamedata", "gameend", gameEnd)
		if err != nil {
			t.Fatal(err)
		}
		if r := reply.(*models.Response_GameData_GameEnd); r.Rank.All != all {
			t.Errorf("play %d: all=%q, want %q", play+1, r.Rank.All, all)
		}
	}
	rows := dbtest.Rows(t, conn)
	if rows["gf8dm7_scores"] != 2 || rows["gf8dm7_favorites"] != 1 || rows["gf8dm7_shops"] != 1 {
		t.Errorf("rows %v", rows)
	}
}

// The favorite and shop writes used to ignore their errors; a failure in any write now saves nothing.
func TestGameEndFailureSavesNothing(t *testing.T) {
	for _, table := range []string{"gf8dm7_favorites", "gf8dm7_scores", "gf8dm7_shops"} {
		t.Run(table, func(t *testing.T) {
			m, conn := newTestModule(t)
			before := dbtest.Rows(t, conn)
			dbtest.FailWrites(t, conn, table, "INSERT")
			reply, err := dbtest.Call(t, m, "", "gamedata", "gameend", gameEnd)
			dbtest.Injected(t, err, "injected failure")
			if reply != nil {
				t.Errorf("failed call answered %+v", reply)
			}
			dbtest.Unchanged(t, conn, before)
		})
	}
}

// Both players' ranked scores are saved, or neither.
func TestRankSetIsAtomic(t *testing.T) {
	const rankSet = `<gamedata method="rankset"><rank stage_nr="1" musicid="500?">` +
		`<player seq="1?" score="10?" flags="0?" name="A"/><player seq="1?" score="20?" flags="0?" name="B"/></rank></gamedata>`
	m, conn := newTestModule(t)
	if _, err := dbtest.Call(t, m, "", "gamedata", "rankset", rankSet); err != nil {
		t.Fatal(err)
	}
	before := dbtest.Rows(t, conn)
	if before["gf8dm7_ranked_scores"] != 2 {
		t.Fatalf("rows %v", before)
	}
	dbtest.Exec(t, conn, `CREATE TRIGGER dbtest_fail_b BEFORE INSERT ON gf8dm7_ranked_scores WHEN NEW.name = 'B'
		BEGIN SELECT RAISE(ABORT, 'injected failure'); END`)
	_, err := dbtest.Call(t, m, "", "gamedata", "rankset", rankSet)
	dbtest.Injected(t, err, "injected failure")
	dbtest.Unchanged(t, conn, before)
}
