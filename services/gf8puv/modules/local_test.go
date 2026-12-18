package modules

import (
	"database/sql"
	"testing"

	"github.com/StillJC/e-AmuseLink/internal/dbtest"
	"github.com/StillJC/e-AmuseLink/services/gf8puv/models"
)

func newTestModule(t *testing.T) (*moduleLocal, *sql.DB) {
	t.Helper()
	conn := dbtest.Open(t, "../sql/schema.sql")
	return NewModuleLocal(conn, 1), conn
}

func gameEndCall(t *testing.T, m *moduleLocal, body string) (*models.Response_GameData_GameEnd, error) {
	t.Helper()
	reply, err := dbtest.Call(t, m, "0140010203040506070B", "gamedata", "gameend", body)
	if err != nil {
		if reply != nil {
			t.Errorf("failed call answered %+v", reply)
		}
		return nil, err
	}
	return reply.(*models.Response_GameData_GameEnd), nil
}

func gameEnd(t *testing.T, m *moduleLocal, body string) *models.Response_GameData_GameEnd {
	t.Helper()
	r, err := gameEndCall(t, m, body)
	if err != nil {
		t.Fatalf("gameend: %v", err)
	}
	return r
}

func scoreRows(t *testing.T, conn *sql.DB) int {
	t.Helper()
	return dbtest.Rows(t, conn)["gf8dm7puv_scores"]
}

const player = `<player no="0" cardid="0123456789abcdef" name="%41" color="0">
	<condition styles="0" hidden="0" recovery="0"/>
	<puzzle no="1" flags="0" out="0"/>
	<play time="100" nr="1" mode="1">
		<stage musicid="750" musicnum="113" seq="1" flags="0" score="1000" clear="0"/>
	</play>
</player>`

// Every table a GF8 PUV result writes to: favorite, shop and its machine, profile, puzzle, score.
const fullGameEnd = `<gamedata method="gameend"><favorite nr="1"><music id="750"/></favorite>` +
	`<shoprank point="3" shopname="TEST" pref="13"/>` + player + `</gamedata>`

// A cabinet whose shop name and prefecture are not set sends no shoprank (the H9 correction).
func TestGameEndWithoutShop(t *testing.T) {
	m, conn := newTestModule(t)
	r := gameEnd(t, m, `<gamedata method="gameend">`+player+`</gamedata>`)
	if r.ShopRank.Point != 0 || r.ShopRank.Order != 0 {
		t.Errorf("shoprank = %+v, want point 0 order 0", r.ShopRank)
	}
	if len(r.Players) != 1 || r.Players[0].Status != 1 {
		t.Errorf("players = %+v, want one card player", r.Players)
	}
	if n := scoreRows(t, conn); n != 1 {
		t.Errorf("score rows = %d, want 1", n)
	}
}

// With a shop, its points and rank are answered as before.
func TestGameEndWithShop(t *testing.T) {
	m, conn := newTestModule(t)
	r := gameEnd(t, m, `<gamedata method="gameend"><shoprank point="3" shopname="TEST" pref="13"/>`+player+`</gamedata>`)
	if r.ShopRank.Point != 3 || r.ShopRank.Order != 1 {
		t.Errorf("shoprank = %+v, want point 3 order 1", r.ShopRank)
	}
	if n := scoreRows(t, conn); n != 1 {
		t.Errorf("score rows = %d, want 1", n)
	}
}

// One result is saved whole, and the answer counts it: the rankings are read inside the same transaction.
// Playing the same song with the same score again is a new, legitimate result.
func TestGameEndSavesWholeResultsAndKeepsRepeats(t *testing.T) {
	m, conn := newTestModule(t)
	for play := 1; play <= 2; play++ {
		r := gameEnd(t, m, fullGameEnd)
		if got := r.Players[0].Stages[0].All; got != play {
			t.Errorf("play %d: stage answered all=%d, want %d", play, got, play)
		}
		if r.ShopRank.Point != 3*play {
			t.Errorf("play %d: shop points %d, want %d", play, r.ShopRank.Point, 3*play)
		}
	}
	want := map[string]int{
		"gf8dm7puv_favorites": 1, "gf8dm7puv_shops": 1, "gf8dm7puv_shop_machines": 1,
		"gf8dm7puv_card_profile": 1, "gf8dm7puv_puzzles": 1, "gf8dm7puv_scores": 2,
	}
	got := dbtest.Rows(t, conn)
	for table, n := range want {
		if got[table] != n {
			t.Errorf("%s: %d rows, want %d", table, got[table], n)
		}
	}
}

// A failure at any write, including the ones whose errors used to be ignored (favorite, shop), leaves the whole
// result unsaved and fails the call; the profile written earlier in the same call is rolled back with it.
func TestGameEndFailureSavesNothing(t *testing.T) {
	for _, table := range []string{"gf8dm7puv_favorites", "gf8dm7puv_shop_machines", "gf8dm7puv_shops",
		"gf8dm7puv_card_profile", "gf8dm7puv_puzzles", "gf8dm7puv_scores"} {
		t.Run(table, func(t *testing.T) {
			m, conn := newTestModule(t)
			gameEnd(t, m, fullGameEnd) // an earlier, complete result
			before := dbtest.Rows(t, conn)
			dbtest.FailWrites(t, conn, table, "INSERT")
			_, err := gameEndCall(t, m, fullGameEnd)
			dbtest.Injected(t, err, "injected failure")
			dbtest.Unchanged(t, conn, before)
		})
	}
}

// When the commit itself fails, the call fails and nothing is saved; the connection is usable afterwards.
func TestGameEndCommitFailure(t *testing.T) {
	m, conn := newTestModule(t)
	before := dbtest.Rows(t, conn)
	dbtest.FailCommit(t, conn, "gf8dm7puv_scores")
	_, err := gameEndCall(t, m, fullGameEnd)
	dbtest.Injected(t, err, "committing")
	dbtest.Unchanged(t, conn, before)

	dbtest.Exec(t, conn, "DROP TRIGGER dbtest_commit_gf8dm7puv_scores")
	gameEnd(t, m, fullGameEnd)
	if n := scoreRows(t, conn); n != 1 {
		t.Errorf("score rows after a later result = %d, want 1", n)
	}
}
