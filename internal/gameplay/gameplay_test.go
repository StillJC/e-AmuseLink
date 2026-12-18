package gameplay

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/StillJC/e-AmuseLink/internal/database"
	gf10db "github.com/StillJC/e-AmuseLink/services/gf10/db"
	gf11db "github.com/StillJC/e-AmuseLink/services/gf11/db"
	gf8db "github.com/StillJC/e-AmuseLink/services/gf8/db"
	gf8puvdb "github.com/StillJC/e-AmuseLink/services/gf8puv/db"
	gf9db "github.com/StillJC/e-AmuseLink/services/gf9/db"
)

// Fixtures are written with the game services' own queries, so that rows look as the handlers store them; values
// are synthetic. Card IDs, GD IDs, IR IDs, passwords and machine serials use recognizable patterns that the privacy
// test searches every result for.

type testSource struct {
	r   *database.Reader
	gen atomic.Uint64
}

func (t *testSource) Read(ctx context.Context, fn func(ctx context.Context, conn *sql.Conn, generation uint64) error) error {
	c, err := t.r.DB.Conn(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	return fn(ctx, c, t.gen.Load())
}

type fixture struct {
	t   *testing.T
	db  *sql.DB // read-write, for writing fixtures
	src *testSource
	svc *Service
	ctx context.Context
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	schemas, err := database.LoadSchemas(os.DirFS(filepath.Join("..", "..")))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	if err := database.Create(path, schemas); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	r, err := database.OpenReader(context.Background(), path, filepath.Join(dir, "backups"), schemas, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	src := &testSource{r: r}
	src.gen.Store(1)
	return &fixture{t: t, db: db, src: src, svc: New(src), ctx: context.Background()}
}

func (f *fixture) must(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}

// card makes a synthetic card ID that the privacy check recognizes.
func card(n int) string { return fmt.Sprintf("E0040000CAFE%04d", n) }

func (f *fixture) gf10Profile(gameType int64, n int, name string) {
	_, err := gf10db.New(f.db).CreateCardProfile(f.ctx, gf10db.CreateCardProfileParams{GameType: gameType, Cardid: card(n),
		Name: name, Pass: "9753"})
	f.must(err)
}

func (f *fixture) gf10Score(gameType int64, cardID string, netid, seq, score, skill int64) {
	f.must(gf10db.New(f.db).SaveScore(f.ctx, gf10db.SaveScoreParams{GameType: gameType, Cardid: cardID, Netid: netid,
		SeqMode: seq, Score: score, Skill: skill, Clear: 1, Combo: score / 10, Perc: 50}))
}

func (f *fixture) players(g *Game, search string, page int) *PlayerList {
	f.t.Helper()
	l, err := f.svc.Players(f.ctx, g, search, page)
	f.must(err)
	return l
}

func (f *fixture) ranking(q RankingQuery) *Ranking {
	f.t.Helper()
	r, err := f.svc.Ranking(f.ctx, q)
	f.must(err)
	return r
}

func names(rows []Result) string {
	var b []string
	for _, r := range rows {
		b = append(b, fmt.Sprintf("%d:%s:%d", r.Rank, r.Player.Name, r.Score))
	}
	return strings.Join(b, " ")
}

func TestEmptyDatabase(t *testing.T) {
	f := newFixture(t)
	sum, err := f.svc.Summary(f.ctx)
	f.must(err)
	if len(sum.Games) != 10 || sum.TotalRecords != 0 || sum.TotalProfiles != 0 || sum.ActiveGames != 0 {
		t.Fatalf("summary of an empty database: %+v", sum)
	}
	for _, g := range Games {
		st, err := f.svc.Stats(f.ctx, g)
		if err != nil {
			t.Fatalf("%s stats: %v", g.Key, err)
		}
		if st.Records != 0 || len(st.Charts) != 0 {
			t.Fatalf("%s stats of an empty database: %+v", g.Key, st)
		}
		if g.HasProfiles() {
			if l := f.players(g, "", 1); l.Total != 0 || len(l.Rows) != 0 || l.Pages != 1 {
				t.Fatalf("%s players: %+v", g.Key, l)
			}
		}
		if r := f.ranking(RankingQuery{Game: g, Song: 1, Chart: 0}); r.Total != 0 || len(r.Rows) != 0 {
			t.Fatalf("%s ranking: %+v", g.Key, r)
		}
	}
}

// Guitar and drum games share tables; generations do not. Nothing may cross either line.
func TestGamesAreKeptApart(t *testing.T) {
	f := newFixture(t)
	f.gf10Profile(0, 1, "GUITAR")
	f.gf10Profile(1, 2, "DRUMS")
	f.gf10Score(0, card(1), 100, 2, 800, 10)
	f.gf10Score(1, card(2), 100, 2, 900, 10)
	// The same song key in the next generation.
	_, err := gf11db.New(f.db).CreateCardProfile(f.ctx, gf11db.CreateCardProfileParams{GameType: 0, Gdid: 4242, Cardid: card(3),
		Irid: "IRID-SECRET-0003", Name: "ELEVEN", Pass: "8642"})
	f.must(err)
	f.must(gf11db.New(f.db).SaveScore(f.ctx, gf11db.SaveScoreParams{GameType: 0, Gdid: 4242, Netid: 100, Courseid: -1, SeqMode: 2, Score: 999}))

	gf10, dm9, gf11 := GameByKey("gf10"), GameByKey("dm9"), GameByKey("gf11")
	if got := names(f.ranking(RankingQuery{Game: gf10, Song: 100, Chart: 2}).Rows); got != "1:GUITAR:800" {
		t.Fatalf("GF10 ranking: %s", got)
	}
	if got := names(f.ranking(RankingQuery{Game: dm9, Song: 100, Chart: 2}).Rows); got != "1:DRUMS:900" {
		t.Fatalf("DM9 ranking: %s", got)
	}
	if got := names(f.ranking(RankingQuery{Game: gf11, Song: 100, Chart: 2}).Rows); got != "1:ELEVEN:999" {
		t.Fatalf("GF11 ranking: %s", got)
	}
	if l := f.players(gf10, "", 1); l.Total != 1 || l.Rows[0].Player.Name != "GUITAR" || l.Rows[0].Results != 1 {
		t.Fatalf("GF10 players: %+v", l.Rows)
	}
	sum, err := f.svc.Summary(f.ctx)
	f.must(err)
	for _, gc := range sum.Games {
		want := map[string]int64{"gf10": 1, "dm9": 1, "gf11": 1}[gc.Game.Key]
		if gc.Records != want || gc.Profiles != want {
			t.Fatalf("%s: %d records, %d profiles", gc.Game.Key, gc.Records, gc.Profiles)
		}
	}
	if sum.ActiveGames != 3 || sum.TotalRecords != 3 || sum.TotalProfiles != 3 {
		t.Fatalf("summary: %+v", sum)
	}
}

func TestRankingTiesRepeatsAndGuests(t *testing.T) {
	f := newFixture(t)
	g := GameByKey("gf10")
	f.gf10Profile(0, 1, "ALPHA")
	f.gf10Profile(0, 2, "BRAVO")
	f.gf10Profile(0, 3, "CHARLIE")
	f.gf10Score(0, card(2), 7, 1, 500, 30) // BRAVO first reaches 500
	f.gf10Score(0, card(1), 7, 1, 500, 20) // ALPHA ties later
	f.gf10Score(0, card(1), 7, 1, 400, 90) // ALPHA's lower score, higher skill
	f.gf10Score(0, card(3), 7, 1, 300, 10)
	f.gf10Score(0, "", 7, 1, 700, 5)      // a guest beats everyone
	f.gf10Score(0, card(3), 7, 1, 300, 1) // CHARLIE repeats a score
	f.gf10Score(0, card(1), 7, 2, 999, 1) // another chart
	f.gf10Score(0, card(1), 8, 1, 999, 1) // another song

	best := f.ranking(RankingQuery{Game: g, Song: 7, Chart: 1})
	if got := names(best.Rows); got != "1:BRAVO:500 1:ALPHA:500 3:CHARLIE:300" || best.Total != 3 {
		t.Fatalf("best per player: %s (total %d)", got, best.Total)
	}
	// The best result's other values come from the same row: ALPHA's 500 had skill 20, not 90.
	if best.Rows[1].Skill != 20 || best.Rows[2].Skill != 10 {
		t.Fatalf("secondary values: %+v", best.Rows)
	}
	all := f.ranking(RankingQuery{Game: g, Mode: ModeAll, Song: 7, Chart: 1})
	if got := names(all.Rows); got != "1:Guest (no card):700 2:BRAVO:500 2:ALPHA:500 4:ALPHA:400 5:CHARLIE:300 5:CHARLIE:300" {
		t.Fatalf("all results: %s", got)
	}
	bySkill := f.ranking(RankingQuery{Game: g, Song: 7, Chart: 1, Metric: "skill"})
	if got := names(bySkill.Rows); got != "1:ALPHA:400 2:BRAVO:500 3:CHARLIE:300" {
		t.Fatalf("best by skill: %s", got)
	}
	// Deterministic: the same query gives the same order every time.
	for range 5 {
		if names(f.ranking(RankingQuery{Game: g, Mode: ModeAll, Song: 7, Chart: 1}).Rows) != names(all.Rows) {
			t.Fatal("order changed between runs")
		}
	}
}

func TestRankingPagesAndInvalidSelections(t *testing.T) {
	f := newFixture(t)
	g := GameByKey("gf9")
	q := gf9db.New(f.db)
	for i := range RankingPerPage + 5 {
		f.must(q.UpdateCardProfile(f.ctx, gf9db.UpdateCardProfileParams{GameType: 0, Cardid: card(i), Name: fmt.Sprintf("P%03d", i)}))
		f.must(q.AddScore(f.ctx, gf9db.AddScoreParams{GameType: 0, Cardid: card(i), MusicNum: 3, SeqMode: 0, Score: int64(1000 - i)}))
	}
	p1 := f.ranking(RankingQuery{Game: g, Song: 3, Chart: 0})
	p2 := f.ranking(RankingQuery{Game: g, Song: 3, Chart: 0, Page: 2})
	if len(p1.Rows) != RankingPerPage || len(p2.Rows) != 5 || p1.Pages != 2 || p2.Rows[0].Rank != RankingPerPage+1 {
		t.Fatalf("pages: %d + %d rows, %d pages, first rank on page 2 %d", len(p1.Rows), len(p2.Rows), p1.Pages, p2.Rows[0].Rank)
	}
	if r := f.ranking(RankingQuery{Game: g, Song: 3, Chart: 0, Page: 1 << 30}); r.Query.Page != MaxPage || len(r.Rows) != 0 {
		t.Fatalf("a page past the end: %+v", r.Query)
	}
	for _, bad := range []RankingQuery{
		{Game: nil},
		{Game: g, Mode: "named"},
		{Game: g, Mode: "drop table"},
		{Game: g, Metric: "name"},
		{Game: g, Course: true},
		{Game: g, Song: -2},
		{Game: g, Chart: 1 << 40},
		{Game: GameByKey("gf8"), Mode: ModeBest},
		{Game: GameByKey("gf8"), Metric: "skill"},
	} {
		if _, err := f.svc.Ranking(f.ctx, bad); !errors.Is(err, ErrBadQuery) {
			t.Fatalf("%+v: %v", bad, err)
		}
	}
	if _, err := f.svc.Players(f.ctx, GameByKey("gf8"), "", 1); !errors.Is(err, ErrBadQuery) {
		t.Fatalf("players of a game without profiles: %v", err)
	}
}

// GF11 stores course results with netid -1 and their course ID; they are ranked apart from songs.
func TestCoursesAreSeparate(t *testing.T) {
	f := newFixture(t)
	g := GameByKey("gf11")
	q := gf11db.New(f.db)
	_, err := q.CreateCardProfile(f.ctx, gf11db.CreateCardProfileParams{GameType: 0, Gdid: 11, Cardid: card(1), Irid: "IRID-SECRET-0001", Name: "AA", Pass: "1357"})
	f.must(err)
	f.must(q.SaveScore(f.ctx, gf11db.SaveScoreParams{GameType: 0, Gdid: 11, Netid: 5, Courseid: -1, SeqMode: 1, Score: 100}))
	f.must(q.SaveScore(f.ctx, gf11db.SaveScoreParams{GameType: 0, Gdid: 11, Netid: -1, Courseid: 5, SeqMode: 1, Score: 900}))
	f.must(q.SaveScore(f.ctx, gf11db.SaveScoreParams{GameType: 0, Gdid: -1, Netid: 5, Courseid: -1, SeqMode: 1, Score: 50}))

	if got := names(f.ranking(RankingQuery{Game: g, Song: 5, Chart: 1}).Rows); got != "1:AA:100" {
		t.Fatalf("song 5: %s", got)
	}
	if got := names(f.ranking(RankingQuery{Game: g, Course: true, Song: 5, Chart: 1}).Rows); got != "1:AA:900" {
		t.Fatalf("course 5: %s", got)
	}
	if got := names(f.ranking(RankingQuery{Game: g, Mode: ModeAll, Song: 5, Chart: 1}).Rows); got != "1:AA:100 2:Guest (no card):50" {
		t.Fatalf("song 5, all: %s", got)
	}
	st, err := f.svc.Stats(f.ctx, g)
	f.must(err)
	if st.Records != 3 || st.Guests != 1 || st.Players != 1 || st.Bests != 2 || len(st.Charts) != 2 {
		t.Fatalf("stats: %+v", st)
	}
	if len(st.TopSongs) != 1 || st.TopSongs[0].Value != 2 {
		t.Fatalf("course results counted as a song: %+v", st.TopSongs)
	}
}

// GF8/DM7 keep named ranking records, which are not accounts: each is its own entry, whatever its name.
func TestNamedAndAnonymousRecords(t *testing.T) {
	f := newFixture(t)
	g := GameByKey("gf8")
	q := gf8db.New(f.db)
	f.must(q.AddRankedScore(f.ctx, gf8db.AddRankedScoreParams{GameType: 0, Musicid: 9, Seq: 1, Score: 700, Flags: 700, Name: "AAA"}))
	f.must(q.AddRankedScore(f.ctx, gf8db.AddRankedScoreParams{GameType: 0, Musicid: 9, Seq: 1, Score: 800, Flags: 800, Name: "AAA"}))
	f.must(q.AddRankedScore(f.ctx, gf8db.AddRankedScoreParams{GameType: 1, Musicid: 9, Seq: 1, Score: 999, Flags: 999, Name: "DRM"}))
	f.must(q.AddScore(f.ctx, gf8db.AddScoreParams{GameType: 0, Musicid: 9, Seq: 1, Score: 650}))

	if got := names(f.ranking(RankingQuery{Game: g, Song: 9, Chart: 1}).Rows); got != "1:AAA:800 2:AAA:700" {
		t.Fatalf("named records: %s", got)
	}
	if got := names(f.ranking(RankingQuery{Game: g, Mode: ModeAnonymous, Song: 9, Chart: 1}).Rows); got != "1:Anonymous result:650" {
		t.Fatalf("anonymous results: %s", got)
	}
	st, err := f.svc.Stats(f.ctx, g)
	f.must(err)
	if st.Records != 1 || st.Named != 2 || len(st.NamedCharts) != 1 || st.Profiles != 0 {
		t.Fatalf("stats: %+v", st)
	}
	sum, err := f.svc.Summary(f.ctx)
	f.must(err)
	if sum.Games[0].Named != 2 || sum.Games[1].Named != 1 || sum.TotalRecords != 4 {
		t.Fatalf("summary: %+v %+v", sum.Games[0], sum.Games[1])
	}
}

func TestPlayerPage(t *testing.T) {
	f := newFixture(t)
	g := GameByKey("gf10")
	f.gf10Profile(0, 1, "MAIN")
	f.gf10Profile(0, 2, "OTHER")
	for i, sc := range []int64{300, 500, 500, 200} {
		f.gf10Score(0, card(1), 40, 1, sc, int64(i+1))
	}
	f.gf10Score(0, card(1), 41, 2, 100, 0)
	f.gf10Score(0, card(2), 40, 1, 999, 0)
	q := gf10db.New(f.db)
	f.must(q.UpsertPuzzle(f.ctx, gf10db.UpsertPuzzleParams{GameType: 0, Cardid: card(1), PuzzleNo: 3, Flags: 7, Hidden: 1}))
	f.must(q.UpsertExChallenge(f.ctx, gf10db.UpsertExChallengeParams{GameType: 0, Cardid: card(1), Exid: 2, Seen: 1, Clear: 1}))

	l := f.players(g, "MAI", 1)
	if l.Total != 1 || l.Rows[0].Results != 5 || l.Rows[0].Player.Masked != "••••0001" {
		t.Fatalf("player list: %+v", l.Rows)
	}
	p, err := f.svc.Player(f.ctx, l.Rows[0].Player.Link)
	f.must(err)
	if p.Player.Name != "MAIN" || p.Results != 5 || len(p.Latest) != 5 || p.Latest[0].Song != 41 || p.Latest[4].Score != 300 {
		t.Fatalf("player page: %+v", p)
	}
	// Bests: song 40 chart 1 best 500, the earlier of the two (skill 2); song 41 chart 2 100.
	if len(p.Bests) != 2 || p.BestsTotal != 2 || p.Bests[0].Score != 500 || p.Bests[0].Skill != 2 || p.Bests[1].Song != 41 {
		t.Fatalf("bests: %+v", p.Bests)
	}
	if len(p.Puzzles) != 1 || p.Puzzles[0] != (PuzzleRow{3, 7, 1}) || len(p.Ex) != 1 || p.Ex[0].ExID != 2 {
		t.Fatalf("progress: %+v %+v", p.Puzzles, p.Ex)
	}
}

func TestPlayerSearch(t *testing.T) {
	f := newFixture(t)
	g := GameByKey("gf10")
	f.gf10Profile(0, 1, "100%")
	f.gf10Profile(0, 2, "1000")
	f.gf10Profile(0, 3, "A_B")
	f.gf10Profile(0, 4, "AXB")
	if l := f.players(g, "0%", 1); l.Total != 1 || l.Rows[0].Player.Name != "100%" {
		t.Fatalf("%% is literal: %+v", l.Rows)
	}
	if l := f.players(g, "_", 1); l.Total != 1 || l.Rows[0].Player.Name != "A_B" {
		t.Fatalf("_ is literal: %+v", l.Rows)
	}
	if l := f.players(g, strings.Repeat("x", 500), 1); utf8Len(l.Search) != MaxSearch {
		t.Fatalf("search not bounded: %d", len(l.Search))
	}
	if l := f.players(g, "\xff\xfe", 1); l.Search != "" || l.Total != 4 {
		t.Fatalf("invalid UTF-8: %+v", l)
	}
}

func utf8Len(s string) int { return len([]rune(s)) }

func TestPlayerLinks(t *testing.T) {
	f := newFixture(t)
	g := GameByKey("gf10")
	f.gf10Profile(0, 1, "FIRST")
	link := f.players(g, "", 1).Rows[0].Player.Link
	if _, err := f.svc.Player(f.ctx, link); err != nil {
		t.Fatal(err)
	}

	for _, bad := range []string{"", "x", strings.Repeat("A", 22), link[:21] + "B", link + "A", "../../etc", "%00"} {
		if bad == link {
			continue
		}
		if _, err := f.svc.Player(f.ctx, bad); !errors.Is(err, ErrNoPlayer) && !errors.Is(err, ErrStaleLink) {
			t.Fatalf("%q: %v", bad, err)
		}
	}
	// Another process: another key.
	other := New(f.src)
	if _, err := other.Player(f.ctx, link); !errors.Is(err, ErrStaleLink) {
		t.Fatalf("link from another process: %v", err)
	}
	// The row now holds another player: the profile was replaced and its rowid reused.
	_, err := f.db.Exec("DELETE FROM gf10dm9_card_profile")
	f.must(err)
	f.gf10Profile(0, 2, "SECOND")
	if _, err := f.svc.Player(f.ctx, link); !errors.Is(err, ErrStaleLink) {
		t.Fatalf("link to a reused row: %v", err)
	}
	// A new generation, as after a restore.
	link = f.players(g, "", 1).Rows[0].Player.Link
	f.src.gen.Add(1)
	if _, err := f.svc.Player(f.ctx, link); !errors.Is(err, ErrStaleLink) {
		t.Fatalf("link from an earlier generation: %v", err)
	}
	// A link for a game without profiles cannot be made, and one for the drum game does not open the guitar one's.
	f.gf10Profile(1, 3, "DRUMMER")
	dl := f.players(GameByKey("dm9"), "", 1).Rows[0].Player.Link
	p, err := f.svc.Player(f.ctx, dl)
	f.must(err)
	if p.Game.Key != "dm9" || p.Player.Name != "DRUMMER" {
		t.Fatalf("drum link opened %s %s", p.Game.Key, p.Player.Name)
	}
}

// No result of any kind holds a card ID, GD ID, IR ID, password or machine serial.
func TestNothingSensitiveLeaves(t *testing.T) {
	f := newFixture(t)
	f.gf10Profile(0, 1, "N1")
	f.gf10Score(0, card(1), 1, 1, 100, 1)
	f.must(gf10db.New(f.db).UpdateShopPoints(f.ctx, gf10db.UpdateShopPointsParams{GameType: 0, Sid: "SERIALSECRET", Pref: 13, Name: "SHOP", Points: 5}))
	q11 := gf11db.New(f.db)
	_, err := q11.CreateCardProfile(f.ctx, gf11db.CreateCardProfileParams{GameType: 1, Gdid: 987654321, Cardid: card(2), Irid: "IRID-SECRET-0002", Name: "N2", Pass: "2468"})
	f.must(err)
	f.must(q11.SaveScore(f.ctx, gf11db.SaveScoreParams{GameType: 1, Gdid: 987654321, Netid: 1, Courseid: -1, SeqMode: 1, Score: 100}))
	f.must(gf9db.New(f.db).AddMachineToShop(f.ctx, gf9db.AddMachineToShopParams{GameType: 0, Pcbid: "01201000000000000000", Name: "S9", Pref: 1}))
	pq := gf8puvdb.New(f.db)
	f.must(pq.UpdateCardProfile(f.ctx, gf8puvdb.UpdateCardProfileParams{GameType: 0, Cardid: card(3), Name: "N3"}))
	f.must(pq.AddScore(f.ctx, gf8puvdb.AddScoreParams{GameType: 0, Cardid: card(3), Musicid: 1, Seq: 1, Score: 1, Clear: 1, Skill: 5}))

	var out []any
	sum, err := f.svc.Summary(f.ctx)
	f.must(err)
	out = append(out, sum)
	for _, g := range Games {
		st, err := f.svc.Stats(f.ctx, g)
		f.must(err)
		out = append(out, st, f.ranking(RankingQuery{Game: g, Song: 1, Chart: 1}))
		if g.HasProfiles() {
			l := f.players(g, "", 1)
			out = append(out, l, f.ranking(RankingQuery{Game: g, Mode: ModeAll, Song: 1, Chart: 1}))
			for _, r := range l.Rows {
				p, err := f.svc.Player(f.ctx, r.Player.Link)
				f.must(err)
				out = append(out, p)
			}
		}
	}
	b, err := json.Marshal(out)
	f.must(err)
	text := string(b)
	for _, secret := range []string{"CAFE", "987654321", "IRID", "9753", "2468", "SERIALSECRET", "01201000000000000000"} {
		if strings.Contains(text, secret) {
			t.Fatalf("results contain %q", secret)
		}
	}
	if !strings.Contains(text, "N1") || !strings.Contains(text, "N2") || !strings.Contains(text, "N3") || !strings.Contains(text, "SHOP") {
		t.Fatal("fixture data missing from the results; the check would prove nothing")
	}
}

// Aggregates are kept, but not across generations.
func TestStatsCacheFollowsTheGeneration(t *testing.T) {
	f := newFixture(t)
	g := GameByKey("gf10")
	f.gf10Score(0, "", 1, 1, 100, 0)
	st, err := f.svc.Stats(f.ctx, g)
	f.must(err)
	f.gf10Score(0, "", 1, 1, 100, 0)
	if again, _ := f.svc.Stats(f.ctx, g); again.Records != st.Records {
		t.Fatal("the cache was not used")
	}
	f.src.gen.Add(1)
	if again, _ := f.svc.Stats(f.ctx, g); again.Records != 2 {
		t.Fatalf("after a generation change: %d records", again.Records)
	}
}

// GF8/DM7 Power-Up stores no skill total; the profile page computes it as the game does.
func TestComputedSkill(t *testing.T) {
	f := newFixture(t)
	g := GameByKey("dm7puv")
	q := gf8puvdb.New(f.db)
	f.must(q.UpdateCardProfile(f.ctx, gf8puvdb.UpdateCardProfileParams{GameType: 1, Cardid: card(1), Name: "PUV"}))
	f.must(q.AddScore(f.ctx, gf8puvdb.AddScoreParams{GameType: 1, Cardid: card(1), Musicid: 1, Musicnum: 77, Seq: 1, Score: 10, Clear: 1, Skill: 40}))
	f.must(q.AddScore(f.ctx, gf8puvdb.AddScoreParams{GameType: 1, Cardid: card(1), Musicid: 2, Seq: 1, Score: 20, Clear: 0, Skill: 99}))
	want, err := q.GetSkillPointsByCardId(f.ctx, gf8puvdb.GetSkillPointsByCardIdParams{Cardid: card(1), GameType: 1})
	f.must(err)
	l := f.players(g, "", 1)
	p, err := f.svc.Player(f.ctx, l.Rows[0].Player.Link)
	f.must(err)
	if p.SkillStored || p.Skill != want || p.Skill != 40 || p.Latest[1].MusicNum != 77 {
		t.Fatalf("skill %d (stored %v), game computes %d; latest %+v", p.Skill, p.SkillStored, want, p.Latest)
	}
}

// Results stored since schema version 2 carry the time they were stored; older ones have none and count only in
// the totals. Times are counted against the service's clock, by local day.
func TestStoredTimesAndRecentActivity(t *testing.T) {
	f := newFixture(t)
	now := time.Date(2026, 12, 18, 15, 0, 0, 0, time.Local)
	f.svc.now = func() time.Time { return now }
	g := GameByKey("gf10")
	f.gf10Profile(0, 1, "TIMED")
	for i := 0; i < 4; i++ {
		f.gf10Score(0, card(1), 100, 1, int64(500+i), 10)
	}
	// One result from before times were recorded, then results from ten days, three days and an hour ago.
	at := func(d time.Duration) int64 { return now.Add(-d).Unix() }
	_, err := f.db.Exec(`UPDATE gf10dm9_scores SET created_at = CASE score WHEN 500 THEN NULL WHEN 501 THEN ? WHEN 502 THEN ? ELSE ? END`,
		at(72*time.Hour), at(240*time.Hour), at(time.Hour))
	f.must(err)
	f.must(func() error {
		_, err := f.db.Exec(`UPDATE gf10dm9_card_profile SET created_at = ?, updated_at = ?`, at(240*time.Hour), at(time.Hour))
		return err
	}())

	sum, err := f.svc.Summary(f.ctx)
	f.must(err)
	var c GameCount
	for _, x := range sum.Games {
		if x.Game == g {
			c = x
		}
	}
	if c.Day != 1 || c.Week != 2 || c.Untimed != 1 || sum.TotalDay != 1 || sum.TotalWeek != 2 || sum.TotalUntimed != 1 {
		t.Fatalf("summary: %+v", c)
	}
	if c.Latest == nil || c.Latest.Stored.Int64 != at(time.Hour) {
		t.Fatalf("latest: %+v", c.Latest)
	}

	st, err := f.svc.Stats(f.ctx, g)
	f.must(err)
	if st.Timed != 3 || len(st.Days) != statsDays {
		t.Fatalf("stats: timed %d, %d days", st.Timed, len(st.Days))
	}
	if d := st.Days; d[statsDays-1].Count != 1 || d[statsDays-4].Count != 1 || d[statsDays-11].Count != 1 || d[statsDays-1].Pct != 100 {
		t.Fatalf("days: %+v", d)
	}

	list := f.players(g, "", 1)
	if len(list.Rows) != 1 || list.Rows[0].Changed.Int64 != at(time.Hour) {
		t.Fatalf("players: %+v", list.Rows)
	}
	page, err := f.svc.Player(f.ctx, list.Rows[0].Player.Link)
	f.must(err)
	if page.Created.Int64 != at(240*time.Hour) || page.Changed.Int64 != at(time.Hour) {
		t.Fatalf("player: created %v changed %v", page.Created, page.Changed)
	}
	untimed := 0
	for _, r := range page.Latest {
		if !r.Stored.Valid {
			untimed++
		}
	}
	if len(page.Latest) != 4 || untimed != 1 {
		t.Fatalf("player results: %+v", page.Latest)
	}
	rk := f.ranking(RankingQuery{Game: g, Mode: ModeAll, Song: 100, Chart: 1})
	if len(rk.Rows) != 4 || rk.Rows[0].Stored.Int64 != at(time.Hour) || rk.Rows[3].Stored.Valid {
		t.Fatalf("ranking: %+v", rk.Rows)
	}
}

// Named GF8/DM7 ranking records count as results in recent activity.
func TestNamedRecordsCountAsRecentActivity(t *testing.T) {
	f := newFixture(t)
	q := gf8db.New(f.db)
	f.must(q.AddRankedScore(f.ctx, gf8db.AddRankedScoreParams{GameType: 0, Musicid: 9, Seq: 1, Score: 700, Flags: 0, Name: "AAA"}))
	f.must(q.AddScore(f.ctx, gf8db.AddScoreParams{GameType: 0, Musicid: 9, Seq: 1, Score: 650}))
	sum, err := f.svc.Summary(f.ctx)
	f.must(err)
	if c := sum.Games[0]; c.Day != 2 || c.Week != 2 || c.Untimed != 0 {
		t.Fatalf("summary: %+v", c)
	}
	rk := f.ranking(RankingQuery{Game: GameByKey("gf8"), Song: 9, Chart: 1})
	if len(rk.Rows) != 1 || !rk.Rows[0].Stored.Valid {
		t.Fatalf("named ranking: %+v", rk.Rows)
	}
	st, err := f.svc.Stats(f.ctx, GameByKey("gf8"))
	f.must(err)
	if st.Timed != 2 || st.Days[statsDays-1].Count != 2 {
		t.Fatalf("stats: %+v", st.Days)
	}
}
