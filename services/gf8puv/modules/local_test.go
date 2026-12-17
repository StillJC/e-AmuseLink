package modules

import (
	"database/sql"
	"os"
	"testing"

	"github.com/beevik/etree"
	_ "modernc.org/sqlite"

	internal_models "github.com/StillJC/e-AmuseLink/internal/models"
	"github.com/StillJC/e-AmuseLink/services/gf8puv/db"
	"github.com/StillJC/e-AmuseLink/services/gf8puv/models"
)

func newTestModule(t *testing.T) (*moduleLocal, *sql.DB) {
	t.Helper()
	conn, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	conn.SetMaxOpenConns(1)
	t.Cleanup(func() { conn.Close() })
	schema, err := os.ReadFile("../sql/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(string(schema)); err != nil {
		t.Fatal(err)
	}
	return NewModuleLocal(db.New(conn), 1), conn
}

func gameEnd(t *testing.T, m *moduleLocal, body string) *models.Response_GameData_GameEnd {
	t.Helper()
	doc := etree.NewDocument()
	if err := doc.ReadFromString(body); err != nil {
		t.Fatal(err)
	}
	reply, err := m.Dispatch(internal_models.MethodXmlElement{
		SourceId: "0000000000000000",
		Module:   "gamedata",
		Method:   "gameend",
		Element:  doc.Root(),
	})
	if err != nil {
		t.Fatalf("gameend: %v", err)
	}
	return reply.(*models.Response_GameData_GameEnd)
}

func scoreRows(t *testing.T, conn *sql.DB) int {
	t.Helper()
	var n int
	if err := conn.QueryRow("SELECT COUNT(*) FROM gf8dm7puv_scores").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

const player = `<player no="0" cardid="0123456789abcdef" name="%41" color="0">
	<condition styles="0" hidden="0" recovery="0"/>
	<puzzle no="1" flags="0" out="0"/>
	<play time="100" nr="1" mode="1">
		<stage musicid="750" musicnum="113" seq="1" flags="0" score="1000" clear="0"/>
	</play>
</player>`

// A cabinet whose shop name and prefecture are not set sends no shoprank.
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
