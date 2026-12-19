package modules

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/StillJC/e-AmuseLink/internal/dbtest"
	"github.com/StillJC/e-AmuseLink/services/gf11/models"
)

func register(t *testing.T, m *moduleLocal, card, irid string) (string, error) {
	t.Helper()
	reply, err := dbtest.Call(t, m, srcid, "gamedata", "cardregist", `<gamedata method="cardregist"><card id="`+card+
		`" irid="`+irid+`" name="A" pass="0000" type="0" update="0" pazzleno="0" recovery="0"/></gamedata>`)
	if err != nil {
		return "", err
	}
	return strconv.Itoa(reply.(*models.Response_GameData_CardRegist).Card.GdId), nil
}

// A card registered on GF11 can register on DM10. Both games derive irid from the card number and PIN with the same
// routine, so the same card and PIN send the same irid on both (newTestModule registered it with this one). A drum
// result recalculates only the drum profile's skill.
func TestOneCardOnBothInstruments(t *testing.T) {
	guitar, conn, guitarID := newTestModule(t)
	drums := NewModuleLocal(conn, 1)
	drumID, err := register(t, drums, "0123456789abcdef", "")
	if err != nil {
		t.Fatalf("drum registration: %v", err)
	}
	if _, err := register(t, guitar, "0123456789abcdef", "IRAGAIN"); err == nil {
		t.Error("second guitar registration accepted")
	}
	if _, err := dbtest.Call(t, guitar, srcid, "gamedata", "gameend", gameEnd(guitarID)); err != nil {
		t.Fatal(err)
	}
	if _, err := dbtest.Call(t, drums, srcid, "gamedata", "gameend", strings.Replace(gameEnd(drumID), `skill="100"`, `skill="30"`, 1)); err != nil {
		t.Fatal(err)
	}
	if s := dbtest.Int(t, conn, "SELECT skill FROM gf11dm10_card_profile WHERE game_type = 0"); s != 100 {
		t.Errorf("guitar skill %d, want 100", s)
	}
	if s := dbtest.Int(t, conn, "SELECT skill FROM gf11dm10_card_profile WHERE game_type = 1"); s != 30 {
		t.Errorf("drum skill %d, want 30", s)
	}
}

func TestResultsAndProfileAreTimed(t *testing.T) {
	from := time.Now().Unix()
	m, conn, gdid := newTestModule(t)
	if _, err := dbtest.Call(t, m, srcid, "gamedata", "gameend", gameEnd(gdid)); err != nil {
		t.Fatal(err)
	}
	to := time.Now().Unix()
	dbtest.Timed(t, conn, "SELECT created_at FROM gf11dm10_scores", from, to)
	dbtest.Timed(t, conn, "SELECT created_at FROM gf11dm10_card_profile", from, to)
	dbtest.Timed(t, conn, "SELECT updated_at FROM gf11dm10_card_profile", from, to)
}
