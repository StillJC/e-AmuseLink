package modules

import (
	"strings"
	"testing"
	"time"

	"github.com/StillJC/e-AmuseLink/internal/dbtest"
)

// The puzzle number comes from the no attribute the games send. Each puzzle keeps its own row: a card moving on to
// another puzzle used to break cardid UNIQUE and lose the whole result.
func TestPuzzleProgressIsKeptPerPuzzle(t *testing.T) {
	m, conn := newTestModule(t)
	for _, body := range []string{gameEnd, strings.Replace(gameEnd, `<puzzle no="1" flags="0"`, `<puzzle no="2" flags="6"`, 1)} {
		if _, err := dbtest.Call(t, m, "0140010203040506070B", "gamedata", "gameend", body); err != nil {
			t.Fatal(err)
		}
	}
	if n := dbtest.Int(t, conn, "SELECT COUNT(*) FROM gf9dm8_puzzles WHERE number IN (1, 2)"); n != 2 {
		t.Errorf("%d puzzle rows for numbers 1 and 2", n)
	}
	if f := dbtest.Int(t, conn, "SELECT flags FROM gf9dm8_puzzles WHERE number = 2"); f != 6 {
		t.Errorf("puzzle 2 flags %d", f)
	}
}

// One card plays guitar and drums: each instrument has its own profile, and a drum result recalculates only the
// drum profile's skill.
func TestOneCardOnBothInstruments(t *testing.T) {
	drums, conn := newTestModule(t)
	guitar := NewModuleLocal(conn, 0)
	if _, err := dbtest.Call(t, guitar, "0140010203040506070B", "gamedata", "gameend", gameEnd); err != nil {
		t.Fatal(err)
	}
	if _, err := dbtest.Call(t, drums, "0140010203040506070B", "gamedata", "gameend", strings.Replace(gameEnd, `skill="130"`, `skill="70"`, 1)); err != nil {
		t.Fatal(err)
	}
	if s := dbtest.Int(t, conn, "SELECT skill FROM gf9dm8_card_profile WHERE game_type = 0"); s != 130 {
		t.Errorf("guitar skill %d, want 130", s)
	}
	if s := dbtest.Int(t, conn, "SELECT skill FROM gf9dm8_card_profile WHERE game_type = 1"); s != 70 {
		t.Errorf("drum skill %d, want 70", s)
	}
}

// Results record when they were stored; the profile when it was made and last changed.
func TestResultsAndProfileAreTimed(t *testing.T) {
	m, conn := newTestModule(t)
	from := time.Now().Unix()
	if _, err := dbtest.Call(t, m, "0140010203040506070B", "gamedata", "gameend", gameEnd); err != nil {
		t.Fatal(err)
	}
	to := time.Now().Unix()
	dbtest.Timed(t, conn, "SELECT created_at FROM gf9dm8_scores", from, to)
	dbtest.Timed(t, conn, "SELECT created_at FROM gf9dm8_card_profile", from, to)
	dbtest.Timed(t, conn, "SELECT updated_at FROM gf9dm8_card_profile", from, to)
}
