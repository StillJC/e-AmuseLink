package gameplay

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/StillJC/e-AmuseLink/internal/catalog"
	gf11db "github.com/StillJC/e-AmuseLink/services/gf11/db"
)

// testCatalog is synthetic catalog data. The second GF10/DM9 title is marked as possibly cut short; GF11/DM10
// spells song 9002 its own way; netid 50 to 60 of GF10/DM9 are ambiguous.
const testCatalog = `{"data_version": 7,
"songs": [{"family": "gf10dm9", "code": 9001, "title": "Whole Title", "complete": true},
 {"family": "gf10dm9", "code": 9002, "title": "Cut Title Abcde", "complete": false},
 {"family": "gf11dm10", "code": 9002, "title": "Other Spelling", "complete": true}],
"numbers": [{"family": "gf10dm9", "kind": "netid", "ambiguous": [[50, 60]], "map": [[7, 9001], [8, 9002]]},
 {"family": "gf11dm10", "kind": "netid", "map": [[7, 9002]]}],
"courses": [{"family": "gf11dm10", "number": 4, "name": "TEST COURSE", "songs": [9002]}]}`

// useCatalog makes src the built-in catalog for the test and, when store is set, writes it into the fixture
// database as e-AmuseLink's start does.
func (f *fixture) useCatalog(src string, store bool) *catalog.Data {
	f.t.Helper()
	d, err := catalog.Parse([]byte(src))
	f.must(err)
	saved := builtinCatalog
	builtinCatalog = func() (*catalog.Data, error) { return d, nil }
	f.t.Cleanup(func() { builtinCatalog = saved })
	if store {
		tx, err := f.db.BeginTx(f.ctx, nil)
		f.must(err)
		f.must(catalog.Sync(f.ctx, tx, d))
		f.must(tx.Commit())
	}
	return d
}

func (f *fixture) exec(stmts ...string) {
	f.t.Helper()
	for _, s := range stmts {
		_, err := f.db.ExecContext(f.ctx, s)
		f.must(err)
	}
}

// catalogFixture has GF10 results for netid 7, 8, 55 (ambiguous) and 99, and GF11 results for netid 7 and
// courses 4 and 5.
func catalogFixture(t *testing.T) *fixture {
	f := newFixture(t)
	f.gf10Profile(0, 1, "TEN")
	for _, n := range []int64{7, 8, 55, 99} {
		f.gf10Score(0, card(1), n, 1, 900-n, 10)
	}
	q := gf11db.New(f.db)
	_, err := q.CreateCardProfile(f.ctx, gf11db.CreateCardProfileParams{GameType: 0, Gdid: 11, Cardid: card(2), Irid: "IRID-SECRET-0002", Name: "EL", Pass: "1357"})
	f.must(err)
	f.must(q.SaveScore(f.ctx, gf11db.SaveScoreParams{GameType: 0, Gdid: 11, Netid: 7, Courseid: -1, SeqMode: 1, Score: 100}))
	f.must(q.SaveScore(f.ctx, gf11db.SaveScoreParams{GameType: 0, Gdid: 11, Netid: -1, Courseid: 4, SeqMode: 1, Score: 200}))
	f.must(q.SaveScore(f.ctx, gf11db.SaveScoreParams{GameType: 0, Gdid: 11, Netid: -1, Courseid: 5, SeqMode: 1, Score: 300}))
	return f
}

var gf10, gf11 = Games[6], Games[8]

func (f *fixture) nameOf(g *Game, song int64, course bool) Name {
	f.t.Helper()
	r := f.ranking(RankingQuery{Game: g, Song: song, Chart: 1, Course: course})
	if len(r.Rows) != 1 {
		f.t.Fatalf("%s %d: %d rows", g.Key, song, len(r.Rows))
	}
	return r.Rows[0].Name
}

// With the catalog in use, results, rankings and statistics carry the names the catalog gives the stored number
// in that family's column; anything else has no name and keeps its number.
func TestCatalogNames(t *testing.T) {
	f := catalogFixture(t)
	f.useCatalog(testCatalog, true)
	if gf10.Key != "gf10" || gf11.Key != "gf11" {
		t.Fatal("game order changed")
	}
	want := map[int64]Name{7: {Title: "Whole Title", Complete: true}, 8: {Title: "Cut Title Abcde"}, 55: {Ambiguous: true}, 99: {}}
	for song, n := range want {
		if got := f.nameOf(gf10, song, false); got != n {
			t.Errorf("gf10 netid %d: %+v", song, got)
		}
	}
	// The same number in another family means another song; a song's title is that family's.
	if got := f.nameOf(gf11, 7, false); got != (Name{Title: "Other Spelling", Complete: true}) {
		t.Errorf("gf11 netid 7: %+v", got)
	}
	if got := f.nameOf(gf11, 4, true); got != (Name{Title: "TEST COURSE", Complete: true, Course: true}) {
		t.Errorf("gf11 course 4: %+v", got)
	}
	if got := f.nameOf(gf11, 5, true); got.Title != "" {
		t.Errorf("gf11 course 5: %+v", got)
	}

	st, err := f.svc.Stats(f.ctx, gf10)
	f.must(err)
	got := map[int64]Name{}
	for _, s := range st.TopSongs {
		got[s.Number] = s.Name
	}
	for song, n := range want {
		if got[song] != n {
			t.Errorf("top song %d: %+v", song, got[song])
		}
	}
	for _, c := range st.Charts {
		if c.Name != want[c.Song] {
			t.Errorf("chart %+v", c)
		}
	}
	sum, err := f.svc.Summary(f.ctx)
	f.must(err)
	for _, g := range sum.Games {
		if g.Game == gf10 && (g.Latest == nil || g.Latest.Song != 99 || g.Latest.Name != (Name{})) {
			t.Errorf("gf10 latest %+v", g.Latest)
		}
	}
	status, err := f.svc.Catalog(f.ctx)
	f.must(err)
	if !status.InUse || status.Version != 7 || status.Coverage != (catalog.Coverage{Titles: 3, Shortened: 1, Numbers: 3, Courses: 1}) {
		t.Errorf("status %+v", status)
	}
}

// A catalog that cannot be used names nothing: every page shows numbers (ambiguity, a fact about the games, is
// still marked when the built-in data is valid), and the pages work.
func TestCatalogFallback(t *testing.T) {
	cases := map[string]struct {
		prepare func(f *fixture)
		problem string
	}{
		"empty tables": {func(f *fixture) { f.useCatalog(testCatalog, false) }, "no complete song catalog"},
		"row changed": {func(f *fixture) {
			f.useCatalog(testCatalog, true)
			f.exec("UPDATE catalog_song SET title = 'Tampered' WHERE code = 9001")
		}, "not the one built into"},
		"row missing": {func(f *fixture) {
			f.useCatalog(testCatalog, true)
			f.exec("DELETE FROM catalog_course_song")
		}, "not the one built into"},
		"other version": {func(f *fixture) {
			f.useCatalog(testCatalog, true)
			f.exec("UPDATE catalog_info SET data_version = 8")
		}, "data version 8"},
		"invalid built-in data": {func(f *fixture) {
			saved := builtinCatalog
			builtinCatalog = func() (*catalog.Data, error) { return nil, errors.New("bad data") }
			f.t.Cleanup(func() { builtinCatalog = saved })
		}, "invalid"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := catalogFixture(t)
			var logged []string
			f.svc.Log = func(format string, args ...any) { logged = append(logged, format) }
			c.prepare(f)
			for _, song := range []int64{7, 8, 99} {
				if got := f.nameOf(gf10, song, false); got.Title != "" {
					t.Errorf("netid %d named %q", song, got.Title)
				}
			}
			if got := f.nameOf(gf11, 4, true); got.Title != "" {
				t.Errorf("course named %q", got.Title)
			}
			if _, err := f.svc.Stats(f.ctx, gf10); err != nil {
				t.Fatal(err)
			}
			status, err := f.svc.Catalog(f.ctx)
			f.must(err)
			if status.InUse || !strings.Contains(status.Problem, c.problem) {
				t.Errorf("status %+v", status)
			}
			if len(logged) != 1 {
				t.Errorf("logged %d times", len(logged))
			}
		})
	}
}

// The catalog is checked once per database generation: a change shows after the next one.
func TestCatalogFollowsGeneration(t *testing.T) {
	f := catalogFixture(t)
	f.useCatalog(testCatalog, true)
	if got := f.nameOf(gf10, 7, false); got.Title != "Whole Title" {
		t.Fatalf("%+v", got)
	}
	f.exec("DELETE FROM catalog_song")
	if got := f.nameOf(gf10, 7, false); got.Title != "Whole Title" {
		t.Errorf("same generation: %+v", got)
	}
	f.src.gen.Add(1)
	if got := f.nameOf(gf10, 7, false); got.Title != "" {
		t.Errorf("next generation still named: %+v", got)
	}
}

// Reading the catalog fails like any other read: an error from the database reaches the page.
func TestCatalogReadErrorIsNotHidden(t *testing.T) {
	f := catalogFixture(t)
	f.useCatalog(testCatalog, true)
	ctx, cancel := context.WithCancel(f.ctx)
	cancel()
	if _, err := f.svc.Catalog(ctx); err == nil {
		t.Fatal("a cancelled read succeeded")
	}
}

// Every number list and course in the built-in catalog belongs to a family, in the column that family stores; the
// only ambiguous range is GF10/DM9 netid 159 to 176.
func TestBuiltinCatalogMatchesFamilies(t *testing.T) {
	fams := map[string]*Family{}
	for _, g := range Games {
		fams[g.Family.Key] = g.Family
	}
	d, err := catalog.Builtin()
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range d.Numbers {
		f := fams[n.Family]
		if f == nil || n.Kind != f.Song && !(n.Kind == "musicnum" && f.MusicNum) {
			t.Errorf("number list %s %s matches no family column", n.Family, n.Kind)
		}
		if len(n.Ambiguous) > 0 && (n.Family != "gf10dm9" || len(n.Ambiguous) != 1 || n.Ambiguous[0] != [2]int64{159, 176}) {
			t.Errorf("ambiguous %s %s %v", n.Family, n.Kind, n.Ambiguous)
		}
	}
	for _, c := range d.Courses {
		if f := fams[c.Family]; f == nil || !f.Course {
			t.Errorf("course %s %d: the family stores no courses", c.Family, c.Number)
		}
	}
}
