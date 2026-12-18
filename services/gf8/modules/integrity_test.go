package modules

import (
	"testing"
	"time"

	"github.com/StillJC/e-AmuseLink/internal/dbtest"
)

// GF8 and DM7 send flags in their own attribute; they used to be stored as a second copy of the score. Named and
// anonymous results record when they were stored.
func TestRankSetStoresFlagsAndTimes(t *testing.T) {
	m, conn := newTestModule(t)
	from := time.Now().Unix()
	if _, err := dbtest.Call(t, m, "", "gamedata", "rankset", `<gamedata method="rankset"><rank stage_nr="2" musicid="500?501?">`+
		`<player seq="1?2?" score="900?800?" flags="3?0?" name="A"/></rank></gamedata>`); err != nil {
		t.Fatal(err)
	}
	if _, err := dbtest.Call(t, m, "", "gamedata", "gameend", gameEnd); err != nil {
		t.Fatal(err)
	}
	to := time.Now().Unix()
	if f := dbtest.Int(t, conn, "SELECT flags FROM gf8dm7_ranked_scores WHERE musicid = 500"); f != 3 {
		t.Errorf("flags %d, want 3", f)
	}
	if f := dbtest.Int(t, conn, "SELECT flags FROM gf8dm7_ranked_scores WHERE musicid = 501"); f != 0 {
		t.Errorf("flags %d, want 0", f)
	}
	dbtest.Timed(t, conn, "SELECT created_at FROM gf8dm7_ranked_scores", from, to)
	dbtest.Timed(t, conn, "SELECT created_at FROM gf8dm7_scores", from, to)
}
