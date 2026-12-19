package app

import (
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

// S4.5 card interoperability, over the game protocol against a running service. The cards and PINs are synthetic.
// What the server supports is tested here; which cards an original game accepts is decided by the game's card unit
// before any request is made (see the S4.5 report).

// call sends one game request for model and returns the HTTP status and reply.
func call(t *testing.T, a *App, model, body string) (int, string) {
	t.Helper()
	req := `<?xml version="1.0"?><call model="` + model + `:2004000000" srcid="0140010203040506070B">` + body + `</call>`
	resp, err := http.Post("http://"+a.Status().Address+"/", "text/xml", strings.NewReader(req))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// ok sends a request that must succeed and returns the reply.
func ok(t *testing.T, a *App, model, body string) string {
	t.Helper()
	status, reply := call(t, a, model, body)
	if status != http.StatusOK || !strings.Contains(reply, "<gamedata") {
		t.Fatalf("%s %.40s: answered %d", model, body, status)
	}
	return reply
}

var (
	statusAttr = regexp.MustCompile(`<(?:card|player)[^>]* status="(\d+)"`)
	gdidAttr   = regexp.MustCompile(`<card[^>]* gdid="(\d+)"`)
)

func attr(t *testing.T, re *regexp.Regexp, reply string) string {
	t.Helper()
	m := re.FindStringSubmatch(reply)
	if m == nil {
		t.Fatalf("no %s in the reply", re)
	}
	return m[1]
}

func startService(t *testing.T) *App {
	t.Helper()
	dir, _ := dataDirWithPort(t)
	a := open(t, dir, true)
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Stop(ctx) })
	return a
}

func (a *App) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := a.db.DB.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

const (
	sharedCard = "00000000000000c1"
	// A 10-character IR registration ID, as GF11 and DM10 send. Both derive it from the card number and PIN with
	// the same routine, so one card with one PIN sends the same irid on either game.
	sharedIRID = "AA0AAAA0AA"
	shopRank   = `<shoprank point="1" shopname="TEST" pref="13"/>`
)

// One card used on every supported game, guitar and drums, in every generation: each game recognizes the card as
// new until it has its own profile there, then as a returning player, and keeps its own skill, results, puzzles and
// settings. Nothing made for one game, instrument or generation is found by another.
func TestOneCardAcrossEveryGame(t *testing.T) {
	a := startService(t)
	type side struct {
		model, styles, skill string
		gameType             int
	}
	guitarDrums := func(g, d string) []side {
		return []side{{g, "1", "120", 0}, {d, "2", "45", 1}}
	}

	// GF8/DM7 Power-Up: gametop reports a new card (0) or a returning one (1); gameend makes the profile.
	for _, s := range guitarDrums("C08:J:B:A", "C07:J:B:A") {
		top := `<gamedata method="gametop"><player no="0" cardid="` + sharedCard + `" recovery="0"/></gamedata>`
		if st := attr(t, statusAttr, ok(t, a, s.model, top)); st != "0" {
			t.Fatalf("%s: new card status %s", s.model, st)
		}
		ok(t, a, s.model, `<gamedata method="gameend">`+shopRank+`<player no="0" cardid="`+sharedCard+`" name="%41" color="0">`+
			`<condition styles="`+s.styles+`" hidden="0" recovery="0"/><puzzle no="1" flags="`+s.styles+`" out="0"/>`+
			`<play time="100" nr="1" mode="1"><stage musicid="750" musicnum="113" seq="1" flags="0" score="1000" clear="1"/></play>`+
			`</player></gamedata>`)
		if st := attr(t, statusAttr, ok(t, a, s.model, top)); st != "1" {
			t.Fatalf("%s: returning card status %s", s.model, st)
		}
	}

	// GF9/DM8: cardchk reports new (1) or registered (2); there is no registration call, gameend makes the profile.
	for _, s := range guitarDrums("C39:J:A:A", "C38:J:A:A") {
		chk := `<gamedata method="cardchk"><card id="` + sharedCard + `"/></gamedata>`
		if st := attr(t, statusAttr, ok(t, a, s.model, chk)); st != "1" {
			t.Fatalf("%s: new card status %s", s.model, st)
		}
		ok(t, a, s.model, `<gamedata method="gameend">`+shopRank+`<session flag="0"/>`+
			`<player no="0" cardid="`+sharedCard+`" name="%41"><condition styles="`+s.styles+`" hidden="0" recovery="0"/>`+
			`<puzzle no="1" flags="`+s.styles+`" out="0"/><play nr="1" clear="1" gamemode="1">`+
			`<stage musicnum="114" seqmode="1" flags="0" score="1000" clear="1" skill="`+s.skill+`" combo="10"/></play></player></gamedata>`)
		if st := attr(t, statusAttr, ok(t, a, s.model, chk)); st != "2" {
			t.Fatalf("%s: returning card status %s", s.model, st)
		}
	}

	// GF10/DM9: cardchk, then cardreg with a name and PIN; cardchk then returns the PIN for the game to check.
	for _, s := range guitarDrums("D10:J:A:A", "D09:J:A:A") {
		chk := `<gamedata method="cardchk"><card id="` + sharedCard + `"/></gamedata>`
		if st := attr(t, statusAttr, ok(t, a, s.model, chk)); st != "1" {
			t.Fatalf("%s: new card status %s", s.model, st)
		}
		ok(t, a, s.model, `<gamedata method="cardreg"><card id="`+sharedCard+`" name="A" pass="1234" type="0" update="1" recovery="0"/></gamedata>`)
		ok(t, a, s.model, `<gamedata method="gameend"><id sid="SID000000001" pcbid="0140010203040506070B"/>`+shopRank+
			`<stagedata mode="1" nr="1"><stage no="1" netid="10"/></stagedata><player no="0" cardid="`+sharedCard+`" name="A">`+
			`<play nr="1" clear="1"><stage netid="10" seqmode="1" flags="0" score="1000" clear="1" skill="`+s.skill+`" combo="10" perc="50"/>`+
			`</play></player></gamedata>`)
		if st := attr(t, statusAttr, ok(t, a, s.model, chk)); st != "2" {
			t.Fatalf("%s: returning card status %s", s.model, st)
		}
	}

	// GF11/DM10: cardcheck, then cardregist with the irid; the profile's key is (game_type, gdid), with the gdid the
	// server assigns, which cardcheck then returns and gameend sends back. The two instruments' gdids may be equal.
	// One card and PIN send the same irid on both games.
	for _, s := range guitarDrums("D39:J:A:A", "D40:J:A:A") {
		chk := `<gamedata method="cardcheck"><card id="` + sharedCard + `"/></gamedata>`
		if st := attr(t, statusAttr, ok(t, a, s.model, chk)); st != "1" {
			t.Fatalf("%s: new card status %s", s.model, st)
		}
		gdid := attr(t, gdidAttr, ok(t, a, s.model, `<gamedata method="cardregist"><card id="`+sharedCard+`" irid="`+sharedIRID+
			`" name="A" pass="1234" type="0" update="1" pazzleno="0" recovery="0"/></gamedata>`))
		ok(t, a, s.model, `<gamedata method="gameend"><id sid="SID000000001" pcbid="0140010203040506070B"/>`+
			`<stagedata mode="1" nr="1"><stage no="1" netid="10"/></stagedata>`+shopRank+`<player no="0" gdid="`+gdid+`" name="A">`+
			`<play clear="1"><stage no="1" seqmode="1" flags="0" perc="50" score="1000" clear="1" skill="`+s.skill+`" combo="10"/>`+
			`</play></player></gamedata>`)
		reply := ok(t, a, s.model, chk)
		if st, g := attr(t, statusAttr, reply), attr(t, gdidAttr, reply); st != "2" || g != gdid {
			t.Fatalf("%s: returning card status %s, same gdid %v", s.model, st, g == gdid)
		}
	}
	// Exactly one profile per game and instrument; each kept its own skill, results, settings and puzzle.
	for _, g := range []struct{ profiles, scores, key string }{
		{"gf8dm7puv_card_profile", "gf8dm7puv_scores", "cardid"},
		{"gf9dm8_card_profile", "gf9dm8_scores", "cardid"},
		{"gf10dm9_card_profile", "gf10dm9_scores", "cardid"},
		{"gf11dm10_card_profile", "gf11dm10_scores", "gdid"},
	} {
		for _, s := range guitarDrums("", "") {
			if n := a.count(t, "SELECT COUNT(*) FROM "+g.profiles+" WHERE game_type = ? AND cardid = ?", s.gameType, sharedCard); n != 1 {
				t.Errorf("%s game_type %d: %d profiles", g.profiles, s.gameType, n)
			}
			scores := "SELECT COUNT(*) FROM " + g.scores + " WHERE game_type = ? AND cardid = ?"
			if g.key == "gdid" {
				scores = "SELECT COUNT(*) FROM gf11dm10_scores s JOIN gf11dm10_card_profile p ON p.game_type = s.game_type AND p.gdid = s.gdid WHERE s.game_type = ? AND p.cardid = ?"
			}
			if n := a.count(t, scores, s.gameType, sharedCard); n != 1 {
				t.Errorf("%s game_type %d: %d results", g.scores, s.gameType, n)
			}
		}
	}
	for _, table := range []string{"gf9dm8_card_profile", "gf10dm9_card_profile", "gf11dm10_card_profile"} {
		for _, s := range guitarDrums("", "") {
			if n := a.count(t, "SELECT skill FROM "+table+" WHERE game_type = ? AND cardid = ?", s.gameType, sharedCard); n != map[int]int{0: 120, 1: 45}[s.gameType] {
				t.Errorf("%s game_type %d: skill %d", table, s.gameType, n)
			}
		}
	}
	for _, table := range []string{"gf8dm7puv", "gf9dm8"} {
		for _, s := range guitarDrums("", "") {
			if n := a.count(t, "SELECT styles FROM "+table+"_card_profile WHERE game_type = ? AND cardid = ?", s.gameType, sharedCard); n != s.gameType+1 {
				t.Errorf("%s game_type %d: styles %d", table, s.gameType, n)
			}
			if n := a.count(t, "SELECT flags FROM "+table+"_puzzles WHERE game_type = ? AND cardid = ? AND number = 1", s.gameType, sharedCard); n != s.gameType+1 {
				t.Errorf("%s game_type %d: puzzle flags %d", table, s.gameType, n)
			}
		}
	}
	if n := a.count(t, "SELECT COUNT(DISTINCT pass) FROM gf10dm9_card_profile WHERE cardid = ?", sharedCard); n != 1 {
		t.Errorf("%d PINs", n)
	}
}

// GF11/DM10 registration. Distinct cards may send the same irid (the games derive it from part of the card number
// and the PIN) and must each register. A card registered on a game is not registered again there: the refusal
// writes nothing and leaves the first profile as it was. A request without irid, which the original games never
// send, is stored with an empty one.
func TestGF11RegistrationAndIRIDs(t *testing.T) {
	a := startService(t)
	regist := func(card, irid string) (int, string) {
		attrIRID := ""
		if irid != "-" {
			attrIRID = ` irid="` + irid + `"`
		}
		return call(t, a, "D39:J:A:A", `<gamedata method="cardregist"><card id="`+card+`"`+attrIRID+
			` name="A" pass="1234" type="0" update="1" pazzleno="0" recovery="0"/></gamedata>`)
	}
	profiles := func() int { return a.count(t, "SELECT COUNT(*) FROM gf11dm10_card_profile") }

	for _, card := range []string{"00000000000000c2", "00000000000000c3"} {
		if status, _ := regist(card, sharedIRID); status != http.StatusOK {
			t.Fatalf("card sharing an irid: answered %d", status)
		}
	}
	if n := a.count(t, "SELECT COUNT(DISTINCT gdid) FROM gf11dm10_card_profile WHERE irid = ?", sharedIRID); n != 2 {
		t.Fatalf("%d distinct profiles share the irid, want 2", n)
	}

	profile := func() string {
		t.Helper()
		var p string
		if err := a.db.DB.QueryRow("SELECT gdid || irid || name || pass FROM gf11dm10_card_profile WHERE cardid = '00000000000000c2'").Scan(&p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	before := profile()
	if status, reply := regist("00000000000000c2", "BB0BBBB0BB"); status == http.StatusOK || strings.Contains(reply, "cardregist") {
		t.Errorf("second registration of one card answered %d", status)
	}
	if after := profile(); profiles() != 2 || after != before {
		t.Errorf("refused registration changed the profiles: %d, unchanged %v", profiles(), after == before)
	}

	for _, card := range []string{"00000000000000c4", "00000000000000c5"} {
		if status, _ := regist(card, "-"); status != http.StatusOK {
			t.Fatalf("card without irid: answered %d", status)
		}
	}
	if profiles() != 4 {
		t.Errorf("%d profiles, want 4", profiles())
	}
	if n := a.count(t, "SELECT COUNT(*) FROM gf11dm10_card_profile WHERE cardid IN ('00000000000000c4', '00000000000000c5') AND irid = ''"); n != 2 {
		t.Errorf("%d of the two registrations without irid stored an empty one", n)
	}
}
