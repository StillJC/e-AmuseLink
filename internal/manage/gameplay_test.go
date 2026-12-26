package manage

import (
	"database/sql"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	gf10db "github.com/StillJC/e-AmuseLink/services/gf10/db"
	gf11db "github.com/StillJC/e-AmuseLink/services/gf11/db"
	gf8db "github.com/StillJC/e-AmuseLink/services/gf8/db"
	gf9db "github.com/StillJC/e-AmuseLink/services/gf9/db"
)

// Synthetic records with hostile names and recognizable secrets, written while the game service is stopped.
const (
	hostileName = `<script>alert(1)</script>"'&`
	cardA       = "E0040000CAFE0001"
	cardB       = "E0040000CAFE0002"
	iridB       = "IRIDSECRETB"
	serial      = "SERIALSECRET"
	pcbid       = "01201000000000009999"
)

func (e *env) writeRecords() {
	e.t.Helper()
	if err := e.a.Stop(ctx); err != nil {
		e.t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(e.dir, "server.db"))
	if err != nil {
		e.t.Fatal(err)
	}
	defer db.Close()
	must := func(err error) {
		e.t.Helper()
		if err != nil {
			e.t.Fatal(err)
		}
	}
	q10 := gf10db.New(db)
	_, err = q10.CreateCardProfile(ctx, gf10db.CreateCardProfileParams{GameType: 0, Cardid: cardA, Name: hostileName, Pass: "9753"})
	must(err)
	must(q10.SaveScore(ctx, gf10db.SaveScoreParams{GameType: 0, Cardid: cardA, Netid: 12, SeqMode: 1, Score: 777, Clear: 1, Skill: 5}))
	must(q10.SaveScore(ctx, gf10db.SaveScoreParams{GameType: 0, Cardid: "", Netid: 12, SeqMode: 1, Score: 100}))
	must(q10.UpdateShopPoints(ctx, gf10db.UpdateShopPointsParams{GameType: 0, Sid: serial, Pref: 13, Name: `<b>shop</b>`, Points: 4}))
	q11 := gf11db.New(db)
	_, err = q11.CreateCardProfile(ctx, gf11db.CreateCardProfileParams{GameType: 1, Gdid: 123456789, Cardid: cardB, Irid: iridB, Name: "DRUMMER", Pass: "2468"})
	must(err)
	must(q11.SaveScore(ctx, gf11db.SaveScoreParams{GameType: 1, Gdid: 123456789, Netid: -1, Courseid: 3, SeqMode: 2, Score: 555}))
	must(gf9db.New(db).AddMachineToShop(ctx, gf9db.AddMachineToShopParams{GameType: 0, Pcbid: pcbid, Name: "S9", Pref: 1}))
	must(gf8db.New(db).AddRankedScore(ctx, gf8db.AddRankedScoreParams{GameType: 0, Musicid: 4, Seq: 1, Score: 50, Flags: 50, Name: `"><img src=x>`}))
}

var gameplayPages = []string{"/games", "/players", "/players?game=gf10", "/players?game=dm10", "/rankings", "/rankings?game=gf10",
	"/rankings?game=dm10", "/rankings?game=dm10&chart=-1_2_3", "/rankings?game=gf8", "/stats", "/stats?game=gf10", "/stats?game=dm10",
	"/stats?game=gf9"}

func TestGameplayPagesNeedASession(t *testing.T) {
	e := newSignInEnv(t, false)
	for _, p := range append(gameplayPages, "/players/AAAAAAAAAAAAAAAAAAAAAA") {
		resp, _ := e.do("GET", p, nil, nil)
		if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login" {
			t.Errorf("%s without a session: %d %s", p, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
	if resp, body := e.do("GET", "/api/gameplay", nil, nil); resp.StatusCode != http.StatusUnauthorized || strings.Contains(body, "<table") {
		t.Errorf("gameplay section without a session: %d", resp.StatusCode)
	}
}

// Every page escapes what players and cabinets stored, and shows no card ID, GD ID, IR ID, password, serial or
// PCBID, whether the game service runs or not.
func TestGameplayPagesEscapeAndHideIdentities(t *testing.T) {
	e := newEnv(t, true)
	e.writeRecords()
	c := e.signIn()

	check := func(state string) {
		var pages []string
		pages = append(pages, gameplayPages...)
		pages = append(pages, "/api/gameplay")
		_, list := c.get("/players?game=gf10")
		links := regexp.MustCompile(`href="(/players/[A-Za-z0-9_-]{22})"`).FindAllStringSubmatch(list, -1)
		_, list11 := c.get("/players?game=dm10")
		links = append(links, regexp.MustCompile(`href="(/players/[A-Za-z0-9_-]{22})"`).FindAllStringSubmatch(list11, -1)...)
		if len(links) != 2 {
			t.Fatalf("%s: player links: %v", state, links)
		}
		for _, l := range links {
			pages = append(pages, l[1])
		}
		all := ""
		for _, p := range pages {
			resp, body := c.get(p)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("%s: %s answered %d:\n%s", state, p, resp.StatusCode, body)
			}
			all += body
		}
		for _, raw := range []string{"<script>alert", "<b>shop</b>", "<img src=x>"} {
			if strings.Contains(all, raw) {
				t.Fatalf("%s: unescaped %q", state, raw)
			}
		}
		for _, escaped := range []string{"&lt;script&gt;alert(1)&lt;/script&gt;&#34;&#39;&amp;", "&lt;b&gt;shop&lt;/b&gt;", "&#34;&gt;&lt;img src=x&gt;"} {
			if !strings.Contains(all, escaped) {
				t.Fatalf("%s: %q missing; the escaping check proves nothing", state, escaped)
			}
		}
		for _, secret := range []string{"CAFE", "123456789", iridB, "9753", "2468", serial, pcbid} {
			if strings.Contains(all, secret) {
				t.Fatalf("%s: a page shows %q", state, secret)
			}
		}
		if !strings.Contains(all, "••••0001") || !strings.Contains(all, "DRUMMER") || !strings.Contains(all, "OTOKO") || !strings.Contains(all, "course 3") {
			t.Fatalf("%s: expected records missing", state)
		}
	}
	check("stopped")
	if err := e.a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	check("running")

	if logs := strings.Join(e.a.RecentLogs(), "\n"); strings.Contains(logs, "CAFE") || strings.Contains(logs, "/players/") {
		t.Fatalf("log mentions a card or player link:\n%s", logs)
	}
}

func TestGameplayInvalidSelections(t *testing.T) {
	e := newEnv(t, true)
	e.writeRecords()
	c := e.signIn()
	for p, want := range map[string]int{
		"/players?game=zzz":                                  http.StatusBadRequest,
		"/players?game=gf8":                                  http.StatusBadRequest, // no profiles
		"/players?game=gf10&page=abc":                        http.StatusBadRequest,
		"/players?game=gf10&page=0":                          http.StatusBadRequest,
		"/players?game=gf10&page=99999999999999":             http.StatusBadRequest,
		"/rankings?game=gf10&chart=12_1":                     http.StatusBadRequest,
		"/rankings?game=gf10&chart=12_1_3":                   http.StatusBadRequest, // a course on a game without courses
		"/rankings?game=gf10&chart=a_b_c":                    http.StatusBadRequest,
		"/rankings?game=gf10&mode=named":                     http.StatusBadRequest,
		"/rankings?game=gf10&metric=name":                    http.StatusBadRequest,
		"/rankings?game=gf8&metric=skill":                    http.StatusBadRequest,
		"/rankings?game=../etc":                              http.StatusBadRequest,
		"/stats?game=%3Cscript%3E":                           http.StatusBadRequest,
		"/players/AAAA":                                      http.StatusNotFound,
		"/players/AAAAAAAAAAAAAAAAAAAAAA":                    http.StatusNotFound,
		"/players/" + strings.Repeat("Z", 500):               http.StatusNotFound,
		"/players?game=gf10&q=" + strings.Repeat("%25", 400): http.StatusOK,
		"/rankings?game=gf10&chart=999_9_-1":                 http.StatusOK, // a chart without records: an empty ranking
	} {
		resp, body := c.get(p)
		if resp.StatusCode != want {
			t.Errorf("%s: %d, want %d", p, resp.StatusCode, want)
		}
		if strings.Contains(body, "<script>alert") || strings.Contains(body, "Z"+strings.Repeat("Z", 50)) {
			t.Errorf("%s: echoes request text", p)
		}
	}
}

// The overview's status, polled every 5 seconds, does not count records; the gameplay section is loaded apart.
func TestOverviewLoadsGameplaySeparately(t *testing.T) {
	e := newEnv(t, true)
	e.writeRecords()
	c := e.signIn()
	_, page := c.get("/")
	if !strings.Contains(page, `data-fragment="/api/gameplay"`) || strings.Contains(page, "result records") {
		t.Fatal("the overview counts records itself")
	}
	_, status := c.get("/api/status")
	if strings.Contains(status, "records") {
		t.Fatalf("the status counts records: %s", status)
	}
	_, part := c.get("/api/gameplay")
	if !strings.Contains(part, "Latest recorded results") || !strings.Contains(part, "GuitarFreaks 10th Mix") || strings.Contains(part, "<html") {
		t.Fatalf("gameplay section:\n%s", part)
	}
}

func TestGameplayPagesWithoutADatabase(t *testing.T) {
	e := newEnv(t, true)
	if err := e.a.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(e.dir, "server.db")
	if err := os.Rename(db, db+".away"); err != nil {
		t.Fatal(err)
	}
	c := e.signIn()
	resp, body := c.get("/games")
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(body, "cannot be read") {
		t.Fatalf("games without a database: %d\n%s", resp.StatusCode, body)
	}
	if _, part := c.get("/api/gameplay"); !strings.Contains(part, "cannot be read") {
		t.Fatalf("gameplay section without a database:\n%s", part)
	}
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Fatal("a page created the database")
	}
}
