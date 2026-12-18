package modules

import (
	"database/sql"
	"fmt"
	"testing"

	"github.com/StillJC/e-AmuseLink/internal/dbtest"
	"github.com/StillJC/e-AmuseLink/services/gf10/models"
)

const srcid = "0140010203040506070B"

func newTestModule(t *testing.T) (*moduleLocal, *sql.DB) {
	t.Helper()
	conn := dbtest.Open(t, "../sql/schema.sql")
	m := NewModuleLocal(conn, 0)
	if _, err := dbtest.Call(t, m, srcid, "gamedata", "cardreg",
		`<gamedata method="cardreg"><card id="0123456789abcdef" name="A" pass="0000" type="0" update="0" recovery="0"/></gamedata>`); err != nil {
		t.Fatal(err)
	}
	return m, conn
}

func gameEnd(ex string) string {
	return `<gamedata method="gameend"><id sid="SID000000001" pcbid="` + srcid + `"/>` +
		`<shoprank point="5" shopname="TEST" pref="13"/><stagedata mode="1" nr="1"><stage no="1" netid="10"/></stagedata>` +
		`<player no="0" cardid="0123456789abcdef" name="A"><play nr="1" clear="1">` +
		`<stage netid="10" seqmode="1" flags="0" score="1000" clear="1" skill="100" combo="10" perc="50"/></play>` +
		ex + `</player></gamedata>`
}

const exCleared = `<ex round="1" exid="0" seen="1" clear="1"/>`

func call(t *testing.T, m *moduleLocal, body string) (*models.Response_GameData_GameEnd, error) {
	t.Helper()
	reply, err := dbtest.Call(t, m, srcid, "gamedata", "gameend", body)
	if err != nil {
		return nil, err
	}
	return reply.(*models.Response_GameData_GameEnd), nil
}

// Score, EX challenge progress and serial, skill and shop points are saved together; the answer reads them from
// the same transaction. Identical repeated results are all kept.
func TestGameEndSavesWholeResultsAndKeepsRepeats(t *testing.T) {
	m, conn := newTestModule(t)
	for play := 1; play <= 2; play++ {
		r, err := call(t, m, gameEnd(exCleared))
		if err != nil {
			t.Fatal(err)
		}
		p := r.Players[0]
		if p.Skill != 100 || p.Stages[0].All != play || p.Ex.Serial != 1 {
			t.Errorf("play %d: answered %+v", play, p)
		}
	}
	rows := dbtest.Rows(t, conn)
	if rows["gf10dm9_scores"] != 2 || rows["gf10dm9_ex_progress"] != 1 || rows["gf10dm9_shops"] != 1 ||
		rows["gf10dm9_card_profile"] != 1 {
		t.Errorf("rows %v", rows)
	}
}

// Every write, including the score, the skill recalculation and the shop points whose errors were ignored or only
// logged, now saves nothing of the result when it fails.
func TestGameEndFailureSavesNothing(t *testing.T) {
	cases := []struct{ table, op string }{
		{"gf10dm9_scores", "INSERT"}, {"gf10dm9_ex_progress", "INSERT"}, {"gf10dm9_ex_progress", "UPDATE"},
		{"gf10dm9_card_profile", "UPDATE"}, {"gf10dm9_shops", "INSERT"},
	}
	for _, c := range cases {
		t.Run(c.table+" "+c.op, func(t *testing.T) {
			m, conn := newTestModule(t)
			before := dbtest.Rows(t, conn)
			dbtest.FailWrites(t, conn, c.table, c.op)
			_, err := call(t, m, gameEnd(exCleared))
			dbtest.Injected(t, err, "injected failure")
			dbtest.Unchanged(t, conn, before)
		})
	}
}

// A card player who sent no <ex> element is answered with serial 0. This used to dereference a nil pointer after
// the score had been saved, so the game's retries each saved the score again.
func TestGameEndWithoutExElement(t *testing.T) {
	m, conn := newTestModule(t)
	r, err := call(t, m, gameEnd(""))
	if err != nil {
		t.Fatal(err)
	}
	if r.Players[0].Ex.Serial != 0 {
		t.Errorf("serial %d, want 0", r.Players[0].Ex.Serial)
	}
	if n := dbtest.Rows(t, conn)["gf10dm9_scores"]; n != 1 {
		t.Errorf("%d scores, want 1", n)
	}
}

// An EX challenge number outside the ten challenges is refused before anything is written: saved, it would make
// every later gametop and gameend index past the challenge list.
func TestGameEndRefusesUnknownExChallenge(t *testing.T) {
	for _, exid := range []int{-1, 10, 1000} {
		m, conn := newTestModule(t)
		before := dbtest.Rows(t, conn)
		_, err := call(t, m, gameEnd(fmt.Sprintf(`<ex round="1" exid="%d" seen="1" clear="1"/>`, exid)))
		dbtest.Injected(t, err, "does not exist")
		dbtest.Unchanged(t, conn, before)
		if _, err := call(t, m, gameEnd(exCleared)); err != nil {
			t.Fatalf("a valid result afterwards: %v", err)
		}
	}
}

// Both players' puzzle progress is saved, or neither.
func TestRoulettEndIsAtomic(t *testing.T) {
	const body = `<gamedata method="roulettend"><player cardid="AAAA"><puzzle no="1" flags="3" hidden="0"/></player>` +
		`<player cardid="BBBB"><puzzle no="1" flags="5" hidden="0"/></player></gamedata>`
	m, conn := newTestModule(t)
	before := dbtest.Rows(t, conn)
	dbtest.Exec(t, conn, `CREATE TRIGGER dbtest_fail_b BEFORE INSERT ON gf10dm9_puzzle WHEN NEW.cardid = 'BBBB'
		BEGIN SELECT RAISE(ABORT, 'injected failure'); END`)
	_, err := dbtest.Call(t, m, srcid, "gamedata", "roulettend", body)
	dbtest.Injected(t, err, "injected failure")
	dbtest.Unchanged(t, conn, before)

	dbtest.Exec(t, conn, "DROP TRIGGER dbtest_fail_b")
	if _, err := dbtest.Call(t, m, srcid, "gamedata", "roulettend", body); err != nil {
		t.Fatal(err)
	}
	if n := dbtest.Rows(t, conn)["gf10dm9_puzzle"]; n != 2 {
		t.Errorf("%d puzzle rows, want 2", n)
	}
}
