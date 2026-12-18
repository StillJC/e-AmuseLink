package modules

import (
	"database/sql"
	"testing"

	"github.com/StillJC/e-AmuseLink/internal/dbtest"
	"github.com/StillJC/e-AmuseLink/services/gf9/models"
)

func newTestModule(t *testing.T) (*moduleLocal, *sql.DB) {
	t.Helper()
	conn := dbtest.Open(t, "../sql/schema.sql")
	return NewModuleLocal(conn, 1), conn
}

const gameEnd = `<gamedata method="gameend"><favorite nr="1" musicnums="114?"/>` +
	`<shoprank point="5" shopname="TEST" pref="13"/><session flag="0"/>` +
	`<player no="0" cardid="0123456789abcdef" name="%41"><condition styles="0" hidden="0" recovery="0"/>` +
	`<puzzle no="1" flags="0" out="0"/><play nr="1" clear="1" gamemode="1">` +
	`<stage musicnum="114" seqmode="1" flags="0" score="1000" clear="1" skill="130" combo="10"/></play></player></gamedata>`

// The profile is created by the first result and updated by later ones; repeated identical scores are all kept,
// and the skill answered is the one recalculated in the same transaction.
func TestGameEndSavesWholeResultsAndKeepsRepeats(t *testing.T) {
	m, conn := newTestModule(t)
	for play := 1; play <= 2; play++ {
		reply, err := dbtest.Call(t, m, "0140010203040506070B", "gamedata", "gameend", gameEnd)
		if err != nil {
			t.Fatal(err)
		}
		r := reply.(*models.Response_GameData_GameEnd)
		if r.Players[0].Skill != 130 || r.Players[0].Stages[0].All != play {
			t.Errorf("play %d: answered %+v", play, r.Players[0])
		}
	}
	rows := dbtest.Rows(t, conn)
	if rows["gf9dm8_scores"] != 2 || rows["gf9dm8_card_profile"] != 1 || rows["gf9dm8_puzzles"] != 1 ||
		rows["gf9dm8_shops"] != 1 || rows["gf9dm8_shop_machines"] != 1 || rows["gf9dm8_favorites"] != 1 {
		t.Errorf("rows %v", rows)
	}
}

// A failure in any write saves nothing of the result. The skill recalculation (an UPDATE of the profile after the
// scores) used to ignore its errors.
func TestGameEndFailureSavesNothing(t *testing.T) {
	cases := []struct{ table, op string }{
		{"gf9dm8_favorites", "INSERT"}, {"gf9dm8_shop_machines", "INSERT"}, {"gf9dm8_shops", "INSERT"},
		{"gf9dm8_scores", "INSERT"}, {"gf9dm8_card_profile", "INSERT"}, {"gf9dm8_puzzles", "INSERT"},
		{"gf9dm8_card_profile", "UPDATE"},
	}
	for _, c := range cases {
		t.Run(c.table+" "+c.op, func(t *testing.T) {
			m, conn := newTestModule(t)
			if _, err := dbtest.Call(t, m, "0140010203040506070B", "gamedata", "gameend", gameEnd); err != nil {
				t.Fatal(err)
			}
			before := dbtest.Rows(t, conn)
			dbtest.FailWrites(t, conn, c.table, c.op)
			_, err := dbtest.Call(t, m, "0140010203040506070B", "gamedata", "gameend", gameEnd)
			dbtest.Injected(t, err, "injected failure")
			dbtest.Unchanged(t, conn, before)
		})
	}
}
