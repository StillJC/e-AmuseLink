package modules

import (
	"database/sql"
	"strconv"
	"testing"

	"github.com/StillJC/e-AmuseLink/internal/dbtest"
	"github.com/StillJC/e-AmuseLink/services/gf11/models"
)

const srcid = "0140010203040506070B"

// newTestModule registers one card and returns the gdid the server gave it.
func newTestModule(t *testing.T) (*moduleLocal, *sql.DB, string) {
	t.Helper()
	conn := dbtest.Open(t, "../sql/schema.sql")
	m := NewModuleLocal(conn, 0)
	reply, err := dbtest.Call(t, m, srcid, "gamedata", "cardregist",
		`<gamedata method="cardregist"><card id="0123456789abcdef" irid="" name="A" pass="0000" type="0" update="0" pazzleno="0" recovery="0"/></gamedata>`)
	if err != nil {
		t.Fatal(err)
	}
	return m, conn, strconv.Itoa(reply.(*models.Response_GameData_CardRegist).Card.GdId)
}

func gameEnd(gdid string) string {
	return `<gamedata method="gameend"><id sid="SID000000001" pcbid="` + srcid + `"/>` +
		`<stagedata mode="1" nr="1"><stage no="1" netid="10"/></stagedata><shoprank point="5" shopname="TEST" pref="13"/>` +
		`<player no="0" gdid="` + gdid + `" name="A"><play clear="1">` +
		`<stage no="1" seqmode="1" flags="0" perc="50" score="1000" clear="1" skill="100" combo="10"/></play></player></gamedata>`
}

func TestGameEndSavesWholeResultsAndKeepsRepeats(t *testing.T) {
	m, conn, gdid := newTestModule(t)
	for play := 1; play <= 2; play++ {
		reply, err := dbtest.Call(t, m, srcid, "gamedata", "gameend", gameEnd(gdid))
		if err != nil {
			t.Fatal(err)
		}
		p := reply.(*models.Response_GameData_GameEnd).Players[0]
		if p.Skill != 100 || p.Stages[0].All != play {
			t.Errorf("play %d: answered %+v", play, p)
		}
	}
	rows := dbtest.Rows(t, conn)
	if rows["gf11dm10_scores"] != 2 || rows["gf11dm10_shops"] != 1 || rows["gf11dm10_card_profile"] != 1 {
		t.Errorf("rows %v", rows)
	}
}

// The shop update's failure used to be logged while the scores stayed saved; now the result is saved whole or not
// at all, so a retry of the call saves it once.
func TestGameEndFailureSavesNothing(t *testing.T) {
	cases := []struct{ table, op string }{
		{"gf11dm10_scores", "INSERT"}, {"gf11dm10_card_profile", "UPDATE"}, {"gf11dm10_shops", "INSERT"},
	}
	for _, c := range cases {
		t.Run(c.table+" "+c.op, func(t *testing.T) {
			m, conn, gdid := newTestModule(t)
			before := dbtest.Rows(t, conn)
			dbtest.FailWrites(t, conn, c.table, c.op)
			_, err := dbtest.Call(t, m, srcid, "gamedata", "gameend", gameEnd(gdid))
			dbtest.Injected(t, err, "injected failure")
			dbtest.Unchanged(t, conn, before)
		})
	}
}

func TestREndIsAtomic(t *testing.T) {
	const body = `<gamedata method="rend"><player gdid="1"><puzzle no="1" flags="3" hidden="0"/></player>` +
		`<player gdid="2"><puzzle no="1" flags="5" hidden="0"/></player></gamedata>`
	m, conn, _ := newTestModule(t)
	before := dbtest.Rows(t, conn)
	dbtest.Exec(t, conn, `CREATE TRIGGER dbtest_fail_2 BEFORE INSERT ON gf11dm10_puzzle WHEN NEW.gdid = 2
		BEGIN SELECT RAISE(ABORT, 'injected failure'); END`)
	_, err := dbtest.Call(t, m, srcid, "gamedata", "rend", body)
	dbtest.Injected(t, err, "injected failure")
	dbtest.Unchanged(t, conn, before)
}
