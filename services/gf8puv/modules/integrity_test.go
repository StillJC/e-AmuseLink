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
	gameEnd(t, m, fullGameEnd)
	gameEnd(t, m, strings.Replace(fullGameEnd, `<puzzle no="1" flags="0"`, `<puzzle no="2" flags="5"`, 1))
	if n := dbtest.Int(t, conn, "SELECT COUNT(*) FROM gf8dm7puv_puzzles WHERE number IN (1, 2)"); n != 2 {
		t.Errorf("%d puzzle rows for numbers 1 and 2", n)
	}
	if f := dbtest.Int(t, conn, "SELECT flags FROM gf8dm7puv_puzzles WHERE number = 2"); f != 5 {
		t.Errorf("puzzle 2 flags %d", f)
	}
	if n := scoreRows(t, conn); n != 2 {
		t.Errorf("%d scores", n)
	}
}

// One card plays guitar and drums: each instrument has its own profile and puzzle progress.
func TestOneCardOnBothInstruments(t *testing.T) {
	gf, conn := newTestModule(t) // drums (game type 1)
	guitar := NewModuleLocal(conn, 0)
	gameEnd(t, gf, fullGameEnd)
	gameEnd(t, guitar, fullGameEnd)
	if n := dbtest.Int(t, conn, "SELECT COUNT(DISTINCT game_type) FROM gf8dm7puv_card_profile WHERE cardid = '0123456789abcdef'"); n != 2 {
		t.Errorf("%d profiles", n)
	}
	if n := dbtest.Int(t, conn, "SELECT COUNT(*) FROM gf8dm7puv_puzzles"); n != 2 {
		t.Errorf("%d puzzle rows", n)
	}
}

// Results record when they were stored; the profile when it was made and last changed.
func TestResultsAndProfileAreTimed(t *testing.T) {
	m, conn := newTestModule(t)
	from := time.Now().Unix()
	gameEnd(t, m, fullGameEnd)
	to := time.Now().Unix()
	dbtest.Timed(t, conn, "SELECT created_at FROM gf8dm7puv_scores", from, to)
	dbtest.Timed(t, conn, "SELECT created_at FROM gf8dm7puv_card_profile", from, to)
	dbtest.Timed(t, conn, "SELECT updated_at FROM gf8dm7puv_card_profile", from, to)

	dbtest.Exec(t, conn, "UPDATE gf8dm7puv_card_profile SET created_at = 100, updated_at = 100")
	from = time.Now().Unix()
	gameEnd(t, m, fullGameEnd)
	to = time.Now().Unix()
	if c := dbtest.Int(t, conn, "SELECT created_at FROM gf8dm7puv_card_profile"); c != 100 {
		t.Errorf("created_at changed to %d", c)
	}
	dbtest.Timed(t, conn, "SELECT updated_at FROM gf8dm7puv_card_profile", from, to)
}
