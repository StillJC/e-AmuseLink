package modules

import (
	"strings"
	"testing"
	"time"

	"github.com/StillJC/e-AmuseLink/internal/dbtest"
)

const cardReg = `<gamedata method="cardreg"><card id="0123456789abcdef" name="A" pass="0000" type="0" update="0" recovery="0"/></gamedata>`

// A card registered on GF10 can register on DM9: each instrument has its own profile, as the table's key always
// said. A second registration for the same instrument is still refused. A drum result recalculates only the drum
// profile's skill.
func TestOneCardOnBothInstruments(t *testing.T) {
	guitar, conn := newTestModule(t) // registers the card for guitar
	drums := NewModuleLocal(conn, 1)
	if _, err := dbtest.Call(t, drums, srcid, "gamedata", "cardreg", cardReg); err != nil {
		t.Fatalf("drum registration: %v", err)
	}
	if _, err := dbtest.Call(t, guitar, srcid, "gamedata", "cardreg", cardReg); err == nil {
		t.Error("second guitar registration accepted")
	}
	if _, err := call(t, guitar, gameEnd("")); err != nil {
		t.Fatal(err)
	}
	if _, err := call(t, drums, strings.Replace(gameEnd(""), `skill="100"`, `skill="40"`, 1)); err != nil {
		t.Fatal(err)
	}
	if s := dbtest.Int(t, conn, "SELECT skill FROM gf10dm9_card_profile WHERE game_type = 0"); s != 100 {
		t.Errorf("guitar skill %d, want 100", s)
	}
	if s := dbtest.Int(t, conn, "SELECT skill FROM gf10dm9_card_profile WHERE game_type = 1"); s != 40 {
		t.Errorf("drum skill %d, want 40", s)
	}
}

// GF10 and DM9 send no course in gameend, so results are stored as songs' (courseid -1), with the time they were
// stored. The profile records when it was made and last changed.
func TestResultsAreSongResultsAndTimed(t *testing.T) {
	from := time.Now().Unix()
	m, conn := newTestModule(t)
	if _, err := call(t, m, gameEnd(exCleared)); err != nil {
		t.Fatal(err)
	}
	to := time.Now().Unix()
	if c := dbtest.Int(t, conn, "SELECT courseid FROM gf10dm9_scores"); c != -1 {
		t.Errorf("courseid %d, want -1", c)
	}
	dbtest.Timed(t, conn, "SELECT created_at FROM gf10dm9_scores", from, to)
	dbtest.Timed(t, conn, "SELECT created_at FROM gf10dm9_card_profile", from, to)
	dbtest.Timed(t, conn, "SELECT updated_at FROM gf10dm9_card_profile", from, to)
}
