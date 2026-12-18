package manage

import (
	"bytes"
	"database/sql"
	"html"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StillJC/e-AmuseLink/internal/catalog"
	"github.com/StillJC/e-AmuseLink/internal/gameplay"
	gf10db "github.com/StillJC/e-AmuseLink/services/gf10/db"
)

// builtinTitle is the built-in catalog's title for a family's song number.
func builtinTitle(t *testing.T, family, kind string, number int64) string {
	t.Helper()
	d, err := catalog.Builtin()
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range d.Numbers {
		if n.Family != family || n.Kind != kind {
			continue
		}
		for _, m := range n.Map {
			if m[0] == number {
				for _, s := range d.Songs {
					if s.Family == family && s.Code == m[1] {
						return s.Title
					}
				}
			}
		}
	}
	t.Fatalf("%s %s %d not in the catalog", family, kind, number)
	return ""
}

// gf10Charts adds GF10 results for netid 0 and 160 (an ambiguous number) to the records writeRecords made.
func (e *env) gf10Charts() {
	e.t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(e.dir, "server.db"))
	if err != nil {
		e.t.Fatal(err)
	}
	defer db.Close()
	q := gf10db.New(db)
	for _, n := range []int64{0, 160} {
		if err := q.SaveScore(ctx, gf10db.SaveScoreParams{GameType: 0, Cardid: cardA, Netid: n, SeqMode: 1, Score: 300}); err != nil {
			e.t.Fatal(err)
		}
	}
}

func options(page string) []string {
	i := strings.Index(page, `<select id="chart"`)
	if i < 0 {
		return nil
	}
	j := strings.Index(page[i:], "</select>")
	var out []string
	for _, o := range strings.Split(page[i:i+j], "<option")[1:] {
		out = append(out, html.UnescapeString(o[strings.Index(o, ">")+1:strings.Index(o, "</option>")]))
	}
	return out
}

// The rankings chart list can be searched by title and by number; an ambiguous number is chosen only by its
// number, is left unnamed, and is marked as such.
func TestRankingsChartSearch(t *testing.T) {
	e := newEnv(t, true)
	e.writeRecords()
	e.gf10Charts()
	c := e.signIn()
	title12 := builtinTitle(t, "gf10dm9", "netid", 12)

	_, page := c.get("/rankings?game=gf10")
	if all := options(page); len(all) != 3 {
		t.Fatalf("charts %v", all)
	}
	_, page = c.get("/rankings?game=gf10&find=" + strings.ReplaceAll(strings.ToLower(title12), " ", "+"))
	if got := options(page); len(got) != 1 || !strings.Contains(got[0], title12) || !strings.Contains(page, "1 of 3 charts match") {
		t.Fatalf("search by title: %v", got)
	}
	_, page = c.get("/rankings?game=gf10&find=Net+ID+160")
	if got := options(page); len(got) != 1 || !strings.Contains(got[0], "Net ID 160 ") || !strings.Contains(got[0], "meaning differs between cabinets") {
		t.Fatalf("search by number: %v", got)
	}
	if !strings.Contains(page, "may mix results of different songs") || !strings.Contains(page, "(differs by cabinet)") {
		t.Fatal("ambiguous chart not marked")
	}
	_, page = c.get("/rankings?game=gf10&find=Net+ID+12+")
	if got := options(page); len(got) != 1 || strings.Contains(page, "may mix results") {
		t.Fatalf("named chart: %v", got)
	}
	resp, page := c.get("/rankings?game=gf10&find=" + strings.Repeat("z", 80))
	if resp.StatusCode != 200 || !strings.Contains(page, "No chart matches") || len(options(page)) != 3 {
		t.Fatalf("no match: %d %v", resp.StatusCode, options(page))
	}
	if strings.Contains(page, strings.Repeat("z", 33)) {
		t.Fatal("search not bounded")
	}
}

// The Games and About pages say which catalog is in use and how much it covers.
func TestCatalogStatusShown(t *testing.T) {
	e := newEnv(t, true)
	c := e.signIn()
	d, err := catalog.Builtin()
	if err != nil {
		t.Fatal(err)
	}
	cov := d.Coverage()
	for _, p := range []string{"/games", "/about"} {
		_, page := c.get(p)
		if !strings.Contains(page, "Song catalog data version 1:") || !strings.Contains(page, "710 titles (48 possibly shortened), 829 song numbers, 15 courses") ||
			cov.Titles != 710 {
			t.Errorf("%s: catalog status missing", p)
		}
	}
}

// Catalog text and catalog problems reach the pages escaped.
func TestCatalogTextIsEscaped(t *testing.T) {
	pages, err := parsePages()
	if err != nil {
		t.Fatal(err)
	}
	hostile := `<script>alert(1)</script>"'&`
	g := gameplay.Games[8]
	name := gameplay.Name{Title: hostile, Complete: false}
	rk := &gameplay.Ranking{Query: gameplay.RankingQuery{Game: g, Mode: "best", Metric: "score"}, Total: 1, Pages: 1,
		Rows: []gameplay.Result{{Rank: 1, Song: 7, Course: -1, Name: name}}}
	chart := gameplay.Chart{Song: 7, Course: -1, Records: 1, Name: name}
	views := map[string]any{
		"rankings": rankingsData{Games: gameplay.Games, Game: g, Ranking: rk, Find: hostile,
			Charts: []chartOption{{Value: chartValue(chart), Selected: true, Label: chartLabel(g, chart)}}},
		"games": gamesData{Catalog: gameplay.CatalogStatus{Problem: hostile}},
		"about": aboutData{Catalog: &gameplay.CatalogStatus{Problem: hostile}},
	}
	for name, data := range views {
		var b bytes.Buffer
		if err := pages[name].Execute(&b, view{Title: "t", Signed: true, Data: data}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if strings.Contains(b.String(), "<script>alert") {
			t.Errorf("%s: unescaped catalog text", name)
		}
		if !strings.Contains(b.String(), "&lt;script&gt;alert(1)&lt;/script&gt;") {
			t.Errorf("%s: catalog text missing; the check proves nothing", name)
		}
	}
}
