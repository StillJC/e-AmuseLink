package gameplay

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Source runs reads; app.App.Read is the one in use.
type Source interface {
	Read(ctx context.Context, fn func(ctx context.Context, conn *sql.Conn, generation uint64) error) error
}

// Service answers the gameplay pages' questions. Aggregates that read a whole table are kept for cacheTTL, and
// for one database generation only, so that a page shown again, or by several tabs, does not read the table again.
type Service struct {
	src Source
	ids *ids
	now func() time.Time
	// Log, when set, receives controlled messages (no request text): the song catalog not being in use.
	Log func(format string, args ...any)

	mu      sync.Mutex
	summary *cached[*Summary]
	stats   map[string]*cached[*Stats]
	catalog *catalogNames // song and course names of the last generation read
	// One whole-table aggregate at a time: a second page asking waits for the first's result instead of
	// reading the table again beside it.
	computing sync.Mutex
}

type cached[T any] struct {
	gen  uint64
	at   time.Time
	data T
}

// cacheTTL is how long aggregates are kept. New results appear on the pages after at most this long.
var cacheTTL = 30 * time.Second

func New(src Source) *Service {
	return &Service{src: src, ids: newIDs(), now: time.Now, stats: map[string]*cached[*Stats]{}}
}

// Errors the pages tell apart.
var (
	ErrNoPlayer  = errors.New("no such player")
	ErrStaleLink = errors.New("this link is from before the database was reopened or replaced")
	ErrBadQuery  = errors.New("invalid selection")
	ErrChanged   = errors.New("the database changed while the page was being prepared")
)

// Limits on what a request can ask for.
const (
	PlayersPerPage = 25
	RankingPerPage = 50
	MaxPage        = 2000
	MaxSearch      = 32 // characters
	latestResults  = 20
	maxBests       = 200
	maxCharts      = 5000
	topN           = 10
	buckets        = 10
)

// Player names a result's player for a page. Link is an opaque identifier, "" when there is no profile to show.
type Player struct {
	Kind   string // player, guest, named, anonymous or missing
	Name   string
	Masked string
	Link   string
}

// Result is one stored result. Fields a family does not store are zero; see the Family flags.
type Result struct {
	Rank     int64
	Player   Player
	Song     int64
	MusicNum int64
	Chart    int64
	Course   int64 // -1 for a song result
	Score    int64
	Clear    int64
	Combo    int64
	Skill    int64
	Perc     int64
	Stored   sql.NullInt64 // Unix time the result was stored; not valid for results stored before schema version 2
	Name     Name          // the song or course, from the catalog
}

// resultCols selects a family's result fields under fixed names, with constants for fields it does not store.
func (f *Family) resultCols(a string) string {
	c := func(ok bool, col, def string) string {
		if ok {
			return a + "." + col
		}
		return def
	}
	return strings.Join([]string{
		a + ".id AS r_id",
		a + "." + f.Song + " AS r_song",
		c(f.MusicNum, "musicnum", "0") + " AS r_musicnum",
		a + "." + f.Chart + " AS r_chart",
		c(f.Course, "courseid", "-1") + " AS r_course",
		a + ".score AS r_score",
		c(f.Detail, "clear", "0") + " AS r_clear",
		c(f.Detail, "combo", "0") + " AS r_combo",
		c(f.Detail, "skill", "0") + " AS r_skill",
		c(f.Perc, "perc", "0") + " AS r_perc",
		a + ".created_at AS r_at",
	}, ", ")
}

func (r *Result) dest(id *int64) []any {
	return []any{id, &r.Song, &r.MusicNum, &r.Chart, &r.Course, &r.Score, &r.Clear, &r.Combo, &r.Skill, &r.Perc, &r.Stored}
}

// who is the player part of a result query: the result's identity and its profile, if any.
type who struct {
	ident any
	rowid sql.NullInt64
	name  sql.NullString
	card  sql.NullString
}

func (w *who) dest() []any { return []any{&w.ident, &w.rowid, &w.name, &w.card} }

// profileJoin joins a result row (alias s) to its profile (alias p). Guest results join nothing.
func (f *Family) profileJoin() string {
	return fmt.Sprintf("LEFT JOIN %s AS p ON p.game_type = s.game_type AND p.%s = s.%s AND s.%s != %s",
		f.Profiles, f.Ident, f.Ident, f.Ident, f.Guest)
}

func (f *Family) whoCols() string {
	return fmt.Sprintf("s.%s, p.rowid, p.name, p.cardid", f.Ident)
}

func (s *Service) player(gen uint64, g *Game, w who) Player {
	f := g.Family
	if identString(w.ident) == strings.Trim(f.Guest, "'") {
		return Player{Kind: "guest", Name: "Guest (no card)"}
	}
	if !w.rowid.Valid {
		return Player{Kind: "missing", Name: "Card without a profile"}
	}
	return Player{Kind: "player", Name: w.name.String, Masked: maskCard(w.card.String),
		Link: s.ids.encode(gen, gameIndex(g), w.rowid.Int64, identString(w.ident))}
}

// read runs fn, and fails with ErrChanged when the generation is not want (when want is not 0).
func (s *Service) read(ctx context.Context, want uint64, fn func(ctx context.Context, c *sql.Conn, gen uint64) error) (uint64, error) {
	var got uint64
	err := s.src.Read(ctx, func(ctx context.Context, c *sql.Conn, gen uint64) error {
		got = gen
		if want != 0 && gen != want {
			return ErrChanged
		}
		return fn(ctx, c, gen)
	})
	return got, err
}

func queryInts(ctx context.Context, c *sql.Conn, q string, args ...any) ([][]int64, error) {
	rows, err := c.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	var out [][]int64
	for rows.Next() {
		v := make([]int64, len(cols))
		p := make([]any, len(cols))
		n := make([]sql.NullInt64, len(cols))
		for i := range p {
			p[i] = &n[i]
		}
		if err := rows.Scan(p...); err != nil {
			return nil, err
		}
		for i := range n {
			v[i] = n[i].Int64
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// Summary: the Overview and Games pages.

type GameCount struct {
	Game     *Game
	Records  int64 // result rows: anonymous rows for GF8/DM7
	Guests   int64 // of those, recorded without a card
	Named    int64 // named ranking records (GF8/DM7)
	Profiles int64
	Latest   *Result // the latest recorded result, by record order
	Day      int64   // results (named records included) stored in the last 24 hours
	Week     int64   // in the last 7 days
	Untimed  int64   // stored before times were recorded (schema version 1 and eamold)
}

func (c GameCount) Active() bool { return c.Records+c.Named > 0 }

type Summary struct {
	Games         []GameCount
	TotalRecords  int64
	TotalProfiles int64
	TotalDay      int64
	TotalWeek     int64
	TotalUntimed  int64
	ActiveGames   int
	At            time.Time
}

// timeCounts counts rows stored since day and since week, up to now, and rows with no time. Its arguments are day,
// now, week, now. A time after now (a clock set back since the row was stored) is not counted as recent.
const timeCounts = "IFNULL(SUM(created_at >= ? AND created_at <= ?), 0), IFNULL(SUM(created_at >= ? AND created_at <= ?), 0), " +
	"IFNULL(SUM(created_at IS NULL), 0)"

// Summary counts each game's records and profiles and finds its latest result. Kept for cacheTTL.
func (s *Service) Summary(ctx context.Context) (*Summary, error) {
	s.computing.Lock()
	defer s.computing.Unlock()

	var sum *Summary
	gen, err := s.read(ctx, 0, func(ctx context.Context, c *sql.Conn, gen uint64) error {
		s.mu.Lock()
		hit := s.summary
		s.mu.Unlock()
		if hit != nil && hit.gen == gen && s.now().Sub(hit.at) < cacheTTL {
			sum = hit.data
		}
		return nil
	})
	if err != nil || sum != nil {
		return sum, err
	}

	sum = &Summary{At: s.now()}
	counts := map[*Family]map[int64][]int64{}
	named := map[int64][]int64{}
	day, week, now := sum.At.Add(-24*time.Hour).Unix(), sum.At.Add(-7*24*time.Hour).Unix(), sum.At.Unix()
	profiles := map[*Family]map[int64]int64{}
	for _, f := range []*Family{famGF8, famGF8PUV, famGF9, famGF10, famGF11} {
		guest := "0"
		if f.Ident != "" {
			guest = fmt.Sprintf("SUM(%s = %s)", f.Ident, f.Guest)
		}
		if _, err := s.read(ctx, gen, func(ctx context.Context, c *sql.Conn, _ uint64) error {
			rows, err := queryInts(ctx, c, fmt.Sprintf("SELECT game_type, COUNT(*), %s, %s FROM %s GROUP BY game_type",
				guest, timeCounts, f.Scores), day, now, week, now)
			if err != nil {
				return err
			}
			counts[f] = map[int64][]int64{}
			for _, r := range rows {
				counts[f][r[0]] = r[1:]
			}
			if f.Named != "" {
				rows, err := queryInts(ctx, c, fmt.Sprintf("SELECT game_type, COUNT(*), %s FROM %s GROUP BY game_type",
					timeCounts, f.Named), day, now, week, now)
				if err != nil {
					return err
				}
				for _, r := range rows {
					named[r[0]] = r[1:]
				}
			}
			if f.Profiles != "" {
				rows, err := queryInts(ctx, c, fmt.Sprintf("SELECT game_type, COUNT(*) FROM %s GROUP BY game_type", f.Profiles))
				if err != nil {
					return err
				}
				profiles[f] = map[int64]int64{}
				for _, r := range rows {
					profiles[f][r[0]] = r[1]
				}
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}

	for _, g := range Games {
		gc := GameCount{Game: g}
		if v := counts[g.Family][g.GameType]; v != nil {
			gc.Records, gc.Guests, gc.Day, gc.Week, gc.Untimed = v[0], v[1], v[2], v[3], v[4]
		}
		if v := named[g.GameType]; g.Family.Named != "" && v != nil {
			gc.Named = v[0]
			gc.Day, gc.Week, gc.Untimed = gc.Day+v[1], gc.Week+v[2], gc.Untimed+v[3]
		}
		gc.Profiles = profiles[g.Family][g.GameType]
		if gc.Records > 0 {
			latest, err := s.latest(ctx, gen, g, 0, 1)
			if err != nil {
				return nil, err
			}
			nm, err := s.names(ctx, gen)
			if err != nil {
				return nil, err
			}
			nm.results(g.Family, latest)
			if len(latest) > 0 {
				gc.Latest = &latest[0]
			}
		}
		sum.TotalRecords += gc.Records + gc.Named
		sum.TotalProfiles += gc.Profiles
		sum.TotalDay += gc.Day
		sum.TotalWeek += gc.Week
		sum.TotalUntimed += gc.Untimed
		if gc.Active() {
			sum.ActiveGames++
		}
		sum.Games = append(sum.Games, gc)
	}

	s.mu.Lock()
	s.summary = &cached[*Summary]{gen: gen, at: sum.At, data: sum}
	s.mu.Unlock()
	return sum, nil
}

// latest returns the game's latest recorded results, newest first, optionally for one profile (rowid). Record order
// is the order results were stored in; results stored before schema version 2 have no time.
func (s *Service) latest(ctx context.Context, gen uint64, g *Game, rowid int64, n int) ([]Result, error) {
	f := g.Family
	var out []Result
	_, err := s.read(ctx, gen, func(ctx context.Context, c *sql.Conn, gen uint64) error {
		var q string
		args := []any{g.GameType}
		if f.Ident == "" {
			q = fmt.Sprintf("SELECT %s FROM %s AS s WHERE s.game_type = ? ORDER BY s.id DESC LIMIT ?", f.resultCols("s"), f.Scores)
		} else if rowid == 0 {
			q = fmt.Sprintf("SELECT %s, %s FROM %s AS s %s WHERE s.game_type = ? ORDER BY s.id DESC LIMIT ?",
				f.resultCols("s"), f.whoCols(), f.Scores, f.profileJoin())
		} else {
			q = fmt.Sprintf("SELECT %s, %s FROM %s AS p JOIN %s AS s ON s.game_type = p.game_type AND s.%s = p.%s "+
				"WHERE p.rowid = ? AND p.game_type = ? ORDER BY s.id DESC LIMIT ?",
				f.resultCols("s"), f.whoCols(), f.Profiles, f.Scores, f.Ident, f.Ident)
			args = []any{rowid, g.GameType}
		}
		rows, err := c.QueryContext(ctx, q, append(args, n)...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r Result
			var id int64
			var w who
			d := r.dest(&id)
			if f.Ident != "" {
				d = append(d, w.dest()...)
			}
			if err := rows.Scan(d...); err != nil {
				return err
			}
			if f.Ident == "" {
				r.Player = Player{Kind: "anonymous", Name: "Anonymous result"}
			} else {
				r.Player = s.player(gen, g, w)
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

// Players.

type PlayerRow struct {
	Player  Player
	Skill   int64
	Changed sql.NullInt64 // when a game last changed the profile
	Expired bool
	Results int64
}

type PlayerList struct {
	Game   *Game
	Search string
	Page   int
	Pages  int
	Total  int64
	Rows   []PlayerRow
}

// cleanSearch bounds and trims a name search.
func cleanSearch(q string) string {
	q = strings.TrimSpace(q)
	if !utf8.ValidString(q) {
		return ""
	}
	if utf8.RuneCountInString(q) > MaxSearch {
		q = string([]rune(q)[:MaxSearch])
	}
	return q
}

func likePattern(q string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(q) + "%"
}

func pageOf(page int) int {
	if page < 1 {
		return 1
	}
	if page > MaxPage {
		return MaxPage
	}
	return page
}

func pages(total int64, per int) int {
	n := int((total + int64(per) - 1) / int64(per))
	if n > MaxPage {
		n = MaxPage
	}
	if n < 1 {
		n = 1
	}
	return n
}

// Players lists a game's profiles by name, optionally those whose name contains search.
func (s *Service) Players(ctx context.Context, g *Game, search string, page int) (*PlayerList, error) {
	if g == nil || !g.HasProfiles() {
		return nil, ErrBadQuery
	}
	f := g.Family
	l := &PlayerList{Game: g, Search: cleanSearch(search), Page: pageOf(page)}
	skill := "0"
	if f.ProfileSkill {
		skill = "p.skill"
	}
	where := "p.game_type = ?"
	args := []any{g.GameType}
	if l.Search != "" {
		where += ` AND p.name LIKE ? ESCAPE '\'`
		args = append(args, likePattern(l.Search))
	}
	_, err := s.read(ctx, 0, func(ctx context.Context, c *sql.Conn, gen uint64) error {
		if err := c.QueryRowContext(ctx, fmt.Sprintf("SELECT COUNT(*) FROM %s AS p WHERE %s", f.Profiles, where), args...).Scan(&l.Total); err != nil {
			return err
		}
		l.Pages = pages(l.Total, PlayersPerPage)
		rows, err := c.QueryContext(ctx, fmt.Sprintf("SELECT p.rowid, p.%s, p.cardid, p.name, %s, p.expired, p.updated_at FROM %s AS p "+
			"WHERE %s ORDER BY p.name, p.rowid LIMIT ? OFFSET ?", f.Ident, skill, f.Profiles, where),
			append(args, PlayersPerPage, (l.Page-1)*PlayersPerPage)...)
		if err != nil {
			return err
		}
		defer rows.Close()
		var idents []any
		byIdent := map[string]int{}
		for rows.Next() {
			var w who
			var expired int64
			var row PlayerRow
			if err := rows.Scan(&w.rowid, &w.ident, &w.card, &w.name, &row.Skill, &expired, &row.Changed); err != nil {
				return err
			}
			row.Player = s.player(gen, g, w)
			row.Expired = expired != 0
			byIdent[identString(w.ident)] = len(l.Rows)
			idents = append(idents, w.ident)
			l.Rows = append(l.Rows, row)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows.Close()
		if len(idents) == 0 {
			return nil
		}
		// One pass over the game's results for the page's players.
		q := fmt.Sprintf("SELECT %s, COUNT(*) FROM %s WHERE game_type = ? AND %s IN (?%s) GROUP BY %s",
			f.Ident, f.Scores, f.Ident, strings.Repeat(", ?", len(idents)-1), f.Ident)
		counts, err := c.QueryContext(ctx, q, append([]any{g.GameType}, idents...)...)
		if err != nil {
			return err
		}
		defer counts.Close()
		for counts.Next() {
			var ident any
			var n int64
			if err := counts.Scan(&ident, &n); err != nil {
				return err
			}
			if i, ok := byIdent[identString(ident)]; ok {
				l.Rows[i].Results = n
			}
		}
		return counts.Err()
	})
	if err != nil {
		return nil, err
	}
	return l, nil
}

// One player.

type PuzzleRow struct{ Number, Flags, Second int64 }
type ExRow struct{ ExID, Clear, Seen, Serial int64 }

type PlayerPage struct {
	Game        *Game
	Player      Player
	Skill       int64
	SkillStored bool // false: computed as the game does, from results (GF8/DM7 Power-Up)
	Expired     bool
	Recovery    int64
	Created     sql.NullInt64 // when the profile was made, from schema version 2 on
	Changed     sql.NullInt64 // when a game last changed it
	PuzzleNo    int64         // GF11/DM10: the current puzzle
	Results     int64
	Latest      []Result
	Bests       []Result
	BestsTotal  int64
	Puzzles     []PuzzleRow
	Ex          []ExRow

	rowid int64
}

// Player shows the profile an identifier names.
func (s *Service) Player(ctx context.Context, link string) (*PlayerPage, error) {
	var page *PlayerPage
	gen, err := s.read(ctx, 0, func(ctx context.Context, c *sql.Conn, gen uint64) error {
		ref, ok := s.ids.decode(gen, link)
		if !ok {
			if len(link) == 22 {
				return ErrStaleLink // well formed: most likely from another process or generation
			}
			return ErrNoPlayer
		}
		g := Games[ref.game]
		f := g.Family
		skill := "0"
		if f.ProfileSkill {
			skill = "skill"
		}
		puzzleNo := "0"
		if f == famGF11 {
			puzzleNo = "puzzle_no"
		}
		var w who
		var expired int64
		p := &PlayerPage{Game: g, SkillStored: f.ProfileSkill}
		err := c.QueryRowContext(ctx, fmt.Sprintf("SELECT rowid, %s, cardid, name, %s, expired, recovery, %s, created_at, updated_at FROM %s "+
			"WHERE rowid = ? AND game_type = ?", f.Ident, skill, puzzleNo, f.Profiles), ref.rowid, g.GameType).
			Scan(&w.rowid, &w.ident, &w.card, &w.name, &p.Skill, &expired, &p.Recovery, &p.PuzzleNo, &p.Created, &p.Changed)
		if errors.Is(err, sql.ErrNoRows) || err == nil && s.ids.check(ref.game, identString(w.ident)) != ref.check {
			return ErrStaleLink
		}
		if err != nil {
			return err
		}
		p.Player = s.player(gen, g, w)
		p.Expired = expired != 0
		p.rowid = ref.rowid
		ident := w.ident

		if err := c.QueryRowContext(ctx, fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE game_type = ? AND %s = ?", f.Scores, f.Ident),
			g.GameType, ident).Scan(&p.Results); err != nil {
			return err
		}
		if !f.ProfileSkill && f.Detail {
			// As GetSkillPointsByCardId in services/gf8puv: the skill of the 30 highest-scoring cleared results.
			if err := c.QueryRowContext(ctx, fmt.Sprintf("SELECT CAST(IFNULL(SUM(t.skill), 0) AS INTEGER) FROM ("+
				"SELECT skill FROM %s WHERE %s = ? AND game_type = ? AND skill > 0 AND clear > 0 ORDER BY score DESC LIMIT 30) AS t",
				f.Scores, f.Ident), ident, g.GameType).Scan(&p.Skill); err != nil {
				return err
			}
		}

		// Personal bests: the highest score on each song and chart (and course), the earliest such result.
		bests := fmt.Sprintf("SELECT %s, COUNT(*) OVER () FROM (SELECT s.*, ROW_NUMBER() OVER ("+
			"PARTITION BY s.%s, s.%s%s ORDER BY s.score DESC, s.id ASC) AS n FROM %s AS s WHERE s.game_type = ? AND s.%s = ?) AS s "+
			"WHERE s.n = 1 ORDER BY r_course, r_song, r_chart LIMIT ?",
			f.resultCols("s"), f.Song, f.Chart, courseCol(f, ", s."), f.Scores, f.Ident)
		rows, err := c.QueryContext(ctx, bests, g.GameType, ident, maxBests)
		if err != nil {
			return err
		}
		for rows.Next() {
			var r Result
			var id int64
			if err := rows.Scan(append(r.dest(&id), &p.BestsTotal)...); err != nil {
				rows.Close()
				return err
			}
			r.Player = p.Player
			p.Bests = append(p.Bests, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}

		if f.Puzzles != "" {
			pz, err := queryInts(ctx, c, fmt.Sprintf("SELECT %s, flags, %s FROM %s WHERE game_type = ? AND %s = ? ORDER BY %s LIMIT 100",
				f.PuzzleNo, f.PuzzleSub, f.Puzzles, f.Ident, f.PuzzleNo), g.GameType, ident)
			if err != nil {
				return err
			}
			for _, r := range pz {
				p.Puzzles = append(p.Puzzles, PuzzleRow{r[0], r[1], r[2]})
			}
		}
		if f.Ex != "" {
			ex, err := queryInts(ctx, c, fmt.Sprintf("SELECT exid, clear, seen, serial FROM %s WHERE game_type = ? AND %s = ? ORDER BY exid LIMIT 100",
				f.Ex, f.Ident), g.GameType, ident)
			if err != nil {
				return err
			}
			for _, r := range ex {
				p.Ex = append(p.Ex, ExRow{r[0], r[1], r[2], r[3]})
			}
		}
		page = p
		return nil
	})
	if err != nil {
		return nil, err
	}
	// In the same generation only: after a restore the rowid may name another player.
	page.Latest, err = s.latest(ctx, gen, page.Game, page.rowid, latestResults)
	if err != nil {
		return nil, err
	}
	nm, err := s.names(ctx, gen)
	if err != nil {
		return nil, err
	}
	nm.results(page.Game.Family, page.Latest)
	nm.results(page.Game.Family, page.Bests)
	return page, nil
}

func courseCol(f *Family, prefix string) string {
	if f.Course {
		return prefix + "courseid"
	}
	return ""
}

// Rankings.

// Ranking modes.
const (
	ModeBest      = "best"      // each card player's best result
	ModeAll       = "all"       // every result, guests' included
	ModeNamed     = "named"     // GF8/DM7: named ranking records
	ModeAnonymous = "anonymous" // GF8/DM7: anonymous results
)

type RankingQuery struct {
	Game   *Game
	Mode   string
	Course bool  // GF11/DM10: a course ranking; Song is then the course ID
	Song   int64 // the song key, or course ID
	Chart  int64
	Metric string // score or skill
	Page   int
}

// Modes lists the ranking modes the game supports, the default first.
func (g *Game) Modes() []string {
	if g.Family.Named != "" {
		return []string{ModeNamed, ModeAnonymous}
	}
	return []string{ModeBest, ModeAll}
}

// Metrics lists what a ranking can be ordered by.
func (g *Game) Metrics() []string {
	if g.Family.Detail {
		return []string{"score", "skill"}
	}
	return []string{"score"}
}

type Ranking struct {
	Query RankingQuery
	Total int64
	Pages int
	Rows  []Result
}

func oneOf(v string, set []string) bool {
	for _, s := range set {
		if v == s {
			return true
		}
	}
	return false
}

// Validate checks q against the game and fills in defaults.
func (q *RankingQuery) Validate() error {
	g := q.Game
	if g == nil {
		return ErrBadQuery
	}
	if q.Mode == "" {
		q.Mode = g.Modes()[0]
	}
	if q.Metric == "" {
		q.Metric = "score"
	}
	if !oneOf(q.Mode, g.Modes()) || !oneOf(q.Metric, g.Metrics()) || q.Course && !g.Family.Course {
		return ErrBadQuery
	}
	if q.Song < -1 || q.Song > 1<<31 || q.Chart < -1 || q.Chart > 1<<31 {
		return ErrBadQuery
	}
	q.Page = pageOf(q.Page)
	return nil
}

// Ranking ranks results on one chart of one game. Equal values share a rank (1, 1, 3); among them the result
// recorded first is listed first. In ModeBest each card player appears once, with the result that is their best
// by the metric (the earliest of equal ones) and that result's other values; guest results are left out, since
// nothing tells which guest is which. ModeAll ranks every result, repeats and guests included.
func (s *Service) Ranking(ctx context.Context, q RankingQuery) (*Ranking, error) {
	if err := q.Validate(); err != nil {
		return nil, err
	}
	g, f := q.Game, q.Game.Family
	rk := &Ranking{Query: q}
	offset := (q.Page - 1) * RankingPerPage
	gen, err := s.read(ctx, 0, func(ctx context.Context, c *sql.Conn, gen uint64) error {
		var sqlText string
		args := []any{g.GameType}
		withWho := false
		switch q.Mode {
		case ModeNamed:
			sqlText = fmt.Sprintf("SELECT RANK() OVER (ORDER BY score DESC), COUNT(*) OVER (), id, musicid, 0, seq, -1, score, "+
				"0, 0, 0, 0, created_at, name FROM %s WHERE game_type = ? AND musicid = ? AND seq = ? ORDER BY score DESC, id ASC LIMIT ? OFFSET ?", f.Named)
			args = append(args, q.Song, q.Chart)
		case ModeAnonymous:
			sqlText = fmt.Sprintf("SELECT RANK() OVER (ORDER BY s.score DESC), COUNT(*) OVER (), %s FROM %s AS s "+
				"WHERE s.game_type = ? AND s.%s = ? AND s.%s = ? ORDER BY s.score DESC, s.id ASC LIMIT ? OFFSET ?",
				f.resultCols("s"), f.Scores, f.Song, f.Chart)
			args = append(args, q.Song, q.Chart)
		default:
			withWho = true
			chart := fmt.Sprintf("s.%s = ? AND s.%s = ?", f.Song, f.Chart)
			if f.Course && q.Course {
				chart = fmt.Sprintf("s.%s = -1 AND s.courseid = ? AND s.%s = ?", f.Song, f.Chart)
			} else if f.Course {
				chart += " AND s.courseid = -1"
			}
			args = append(args, q.Song, q.Chart)
			m := q.Metric
			if q.Mode == ModeAll {
				sqlText = fmt.Sprintf("SELECT RANK() OVER (ORDER BY s.%s DESC), COUNT(*) OVER (), %s, %s FROM %s AS s %s "+
					"WHERE s.game_type = ? AND %s ORDER BY s.%s DESC, s.id ASC LIMIT ? OFFSET ?",
					m, f.resultCols("s"), f.whoCols(), f.Scores, f.profileJoin(), chart, m)
			} else {
				sqlText = fmt.Sprintf("WITH e AS (SELECT s.*, ROW_NUMBER() OVER (PARTITION BY s.%s ORDER BY s.%s DESC, s.id ASC) AS n "+
					"FROM %s AS s WHERE s.game_type = ? AND %s AND s.%s != %s) "+
					"SELECT RANK() OVER (ORDER BY s.%s DESC), COUNT(*) OVER (), %s, %s FROM e AS s %s "+
					"WHERE s.n = 1 ORDER BY s.%s DESC, s.id ASC LIMIT ? OFFSET ?",
					f.Ident, m, f.Scores, chart, f.Ident, f.Guest, m, f.resultCols("s"), f.whoCols(), f.profileJoin(), m)
			}
		}
		rows, err := c.QueryContext(ctx, sqlText, append(args, RankingPerPage, offset)...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r Result
			var id int64
			var w who
			var name sql.NullString
			d := append([]any{&r.Rank, &rk.Total}, r.dest(&id)...)
			switch {
			case withWho:
				d = append(d, w.dest()...)
			case q.Mode == ModeNamed:
				d = append(d, &name)
			}
			if err := rows.Scan(d...); err != nil {
				return err
			}
			switch {
			case withWho:
				r.Player = s.player(gen, g, w)
			case q.Mode == ModeNamed:
				r.Player = Player{Kind: "named", Name: name.String}
			default:
				r.Player = Player{Kind: "anonymous", Name: "Anonymous result"}
			}
			rk.Rows = append(rk.Rows, r)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	rk.Pages = pages(rk.Total, RankingPerPage)
	nm, err := s.names(ctx, gen)
	if err != nil {
		return nil, err
	}
	nm.results(f, rk.Rows)
	return rk, nil
}

// Statistics.

type Bucket struct {
	Label string
	Count int64
	Pct   int // of the largest bucket, for the bar's width
}

type Chart struct {
	Song, Chart, Course, Records int64
	Name                         Name
}

type Named struct {
	Label  string
	Value  int64
	Detail string
	Number int64 // the song number Label shows, for song lists
	Name   Name  // the song, from the catalog, for song lists
}

type Stats struct {
	Game         *Game
	Records      int64
	Guests       int64
	Named        int64
	Players      int64 // profiles with at least one result
	Bests        int64 // distinct player, song and chart combinations
	Profiles     int64
	Expired      int64
	Charts       []Chart // chart keys with results, for the ranking selectors
	NamedCharts  []Chart // GF8/DM7: chart keys of named ranking records
	ChartsCapped bool
	TopSongs     []Named
	PerChart     []Bucket
	Clears       []Bucket
	Scores       []Bucket
	Skills       []Bucket // stored profile skill totals
	Favorites    []Named
	Shops        []Named
	ShopCount    int64
	Timed        int64    // results (named records included) stored with a time
	Days         []Bucket // results stored on each of the last 14 days, local time, oldest first
	At           time.Time
}

// statsDays is how many days Stats counts results for.
const statsDays = 14

// dayStarts returns the first instants of the n local calendar days ending with now's day, and of the day after:
// n+1 instants in now's location. A day lasts from its start to the next day's, 23 or 25 hours across a daylight
// saving change. Where a change skips midnight itself, time.Date may resolve the missing 00:00 to an hour before it,
// still on the previous day; the day then starts an hour later, at the change.
func dayStarts(now time.Time, n int) []time.Time {
	y, m, d := now.Date()
	out := make([]time.Time, n+1)
	for i := range out {
		t := time.Date(y, m, d-(n-1)+i, 0, 0, 0, 0, now.Location())
		if _, _, td := t.Date(); td != time.Date(y, m, d-(n-1)+i, 12, 0, 0, 0, now.Location()).Day() {
			t = t.Add(time.Hour)
		}
		out[i] = t
	}
	return out
}

// Stats computes a game's statistics, one aggregate per read so that none keeps the database for long. Kept for
// cacheTTL.
func (s *Service) Stats(ctx context.Context, g *Game) (*Stats, error) {
	if g == nil {
		return nil, ErrBadQuery
	}
	s.computing.Lock()
	defer s.computing.Unlock()

	var st *Stats
	gen, err := s.read(ctx, 0, func(ctx context.Context, c *sql.Conn, gen uint64) error {
		s.mu.Lock()
		hit := s.stats[g.Key]
		s.mu.Unlock()
		if hit != nil && hit.gen == gen && s.now().Sub(hit.at) < cacheTTL {
			st = hit.data
		}
		return nil
	})
	if err != nil || st != nil {
		return st, err
	}

	f := g.Family
	st = &Stats{Game: g, At: s.now()}
	gt := g.GameType
	step := func(fn func(ctx context.Context, c *sql.Conn) error) error {
		_, err := s.read(ctx, gen, func(ctx context.Context, c *sql.Conn, _ uint64) error { return fn(ctx, c) })
		return err
	}
	var maxScore int64
	steps := []func(ctx context.Context, c *sql.Conn) error{
		func(ctx context.Context, c *sql.Conn) error {
			guests, players := "0", "0"
			if f.Ident != "" {
				guests = fmt.Sprintf("SUM(%s = %s)", f.Ident, f.Guest)
				players = fmt.Sprintf("COUNT(DISTINCT CASE WHEN %s != %s THEN %s END)", f.Ident, f.Guest, f.Ident)
			}
			r, err := queryInts(ctx, c, fmt.Sprintf("SELECT COUNT(*), IFNULL(%s, 0), %s, IFNULL(MAX(score), 0) FROM %s WHERE game_type = ?",
				guests, players, f.Scores), gt)
			if err == nil && len(r) == 1 {
				st.Records, st.Guests, st.Players, maxScore = r[0][0], r[0][1], r[0][2], r[0][3]
			}
			return err
		},
		func(ctx context.Context, c *sql.Conn) error {
			var err error
			st.Charts, st.ChartsCapped, err = charts(ctx, c, fmt.Sprintf("SELECT %s, %s, %s, COUNT(*) FROM %s WHERE game_type = ? "+
				"GROUP BY 1, 2, 3 ORDER BY 3, 1, 2 LIMIT %d", f.Song, f.Chart, orDefault(courseCol(f, ""), "-1"), f.Scores, maxCharts+1), gt)
			return err
		},
		func(ctx context.Context, c *sql.Conn) error {
			if f.Named == "" {
				return nil
			}
			r, err := queryInts(ctx, c, fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE game_type = ?", f.Named), gt)
			if err != nil {
				return err
			}
			st.Named = r[0][0]
			var capped bool
			st.NamedCharts, capped, err = charts(ctx, c, fmt.Sprintf("SELECT musicid, seq, -1, COUNT(*) FROM %s WHERE game_type = ? "+
				"GROUP BY 1, 2 ORDER BY 1, 2 LIMIT %d", f.Named, maxCharts+1), gt)
			st.ChartsCapped = st.ChartsCapped || capped
			return err
		},
		func(ctx context.Context, c *sql.Conn) error {
			if f.Ident == "" {
				return nil
			}
			r, err := queryInts(ctx, c, fmt.Sprintf("SELECT COUNT(*) FROM (SELECT 1 FROM %s WHERE game_type = ? AND %s != %s GROUP BY %s, %s, %s%s)",
				f.Scores, f.Ident, f.Guest, f.Ident, f.Song, f.Chart, courseCol(f, ", ")), gt)
			if err == nil {
				st.Bests = r[0][0]
			}
			return err
		},
		func(ctx context.Context, c *sql.Conn) error {
			if !f.Detail {
				return nil
			}
			r, err := queryInts(ctx, c, fmt.Sprintf("SELECT clear, COUNT(*) FROM %s WHERE game_type = ? GROUP BY clear ORDER BY clear LIMIT 50", f.Scores), gt)
			for _, v := range r {
				st.Clears = append(st.Clears, Bucket{Label: strconv.FormatInt(v[0], 10), Count: v[1]})
			}
			return err
		},
		func(ctx context.Context, c *sql.Conn) error {
			var err error
			st.Scores, err = histogram(ctx, c, fmt.Sprintf("score FROM %s WHERE game_type = ?", f.Scores), maxScore, gt)
			return err
		},
		func(ctx context.Context, c *sql.Conn) error {
			if f.Profiles == "" {
				return nil
			}
			maxSkill := "0"
			if f.ProfileSkill {
				maxSkill = "IFNULL(MAX(skill), 0)"
			}
			r, err := queryInts(ctx, c, fmt.Sprintf("SELECT COUNT(*), IFNULL(SUM(expired != 0), 0), %s FROM %s WHERE game_type = ?", maxSkill, f.Profiles), gt)
			if err != nil {
				return err
			}
			st.Profiles, st.Expired = r[0][0], r[0][1]
			if f.ProfileSkill && st.Profiles > 0 {
				st.Skills, err = histogram(ctx, c, fmt.Sprintf("skill FROM %s WHERE game_type = ?", f.Profiles), r[0][2], gt)
			}
			return err
		},
		func(ctx context.Context, c *sql.Conn) error {
			// Local calendar days, each from its own local midnight to the next: 23 or 25 hours long across a
			// daylight saving change. Only times up to now count.
			starts := dayStarts(st.At, statsDays)
			from, now := starts[0].Unix(), st.At.Unix()
			var day strings.Builder
			var bounds []any
			day.WriteString("CASE")
			for i := 1; i < statsDays; i++ {
				fmt.Fprintf(&day, " WHEN created_at < ? THEN %d", i-1)
				bounds = append(bounds, starts[i].Unix())
			}
			fmt.Fprintf(&day, " ELSE %d END", statsDays-1)
			byDay := map[int64]int64{}
			for _, table := range []string{f.Scores, f.Named} {
				if table == "" {
					continue
				}
				r, err := queryInts(ctx, c, fmt.Sprintf("SELECT COUNT(created_at), IFNULL(SUM(created_at >= ? AND created_at <= ?), 0) FROM %s WHERE game_type = ?", table),
					from, now, gt)
				if err != nil {
					return err
				}
				st.Timed += r[0][0]
				if r[0][1] == 0 {
					continue
				}
				r, err = queryInts(ctx, c, fmt.Sprintf("SELECT %s, COUNT(*) FROM %s WHERE game_type = ? AND created_at >= ? AND created_at <= ? GROUP BY 1",
					day.String(), table), append(bounds[:len(bounds):len(bounds)], gt, from, now)...)
				if err != nil {
					return err
				}
				for _, v := range r {
					byDay[v[0]] += v[1]
				}
			}
			if st.Timed == 0 {
				return nil
			}
			var most int64
			for i := range statsDays {
				n := byDay[int64(i)]
				most = max(most, n)
				st.Days = append(st.Days, Bucket{Label: starts[i].Format("Mon 01-02"), Count: n})
			}
			for i := range st.Days {
				if most > 0 {
					st.Days[i].Pct = int(st.Days[i].Count * 100 / most)
				}
			}
			return nil
		},
		func(ctx context.Context, c *sql.Conn) error {
			if f.Favorites == "" {
				return nil
			}
			r, err := queryInts(ctx, c, fmt.Sprintf("SELECT musicid, count FROM %s WHERE game_type = ? ORDER BY count DESC, musicid LIMIT %d", f.Favorites, topN), gt)
			for _, v := range r {
				st.Favorites = append(st.Favorites, Named{Label: strconv.FormatInt(v[0], 10), Value: v[1], Number: v[0]})
			}
			return err
		},
		func(ctx context.Context, c *sql.Conn) error {
			if f.Shops == "" {
				return nil
			}
			if err := c.QueryRowContext(ctx, fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE game_type = ?", f.Shops), gt).Scan(&st.ShopCount); err != nil {
				return err
			}
			rows, err := c.QueryContext(ctx, fmt.Sprintf("SELECT name, pref, points FROM %s WHERE game_type = ? ORDER BY points DESC, name LIMIT %d", f.Shops, topN), gt)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var n Named
				var pref int64
				if err := rows.Scan(&n.Label, &pref, &n.Value); err != nil {
					return err
				}
				n.Detail = "prefecture " + strconv.FormatInt(pref, 10)
				st.Shops = append(st.Shops, n)
			}
			return rows.Err()
		},
	}
	for _, fn := range steps {
		if err := step(fn); err != nil {
			return nil, err
		}
	}

	// Derived from the chart list: records per song (all charts) and per chart value.
	perSong := map[int64]int64{}
	perChart := map[int64]int64{}
	for _, ch := range st.Charts {
		if ch.Course != -1 {
			continue
		}
		perSong[ch.Song] += ch.Records
		perChart[ch.Chart] += ch.Records
	}
	songs := make([]int64, 0, len(perSong))
	for k := range perSong {
		songs = append(songs, k)
	}
	sort.Slice(songs, func(i, j int) bool {
		if perSong[songs[i]] != perSong[songs[j]] {
			return perSong[songs[i]] > perSong[songs[j]]
		}
		return songs[i] < songs[j]
	})
	for i, k := range songs {
		if i == topN {
			break
		}
		st.TopSongs = append(st.TopSongs, Named{Label: strconv.FormatInt(k, 10), Value: perSong[k], Number: k})
	}
	keys := make([]int64, 0, len(perChart))
	for k := range perChart {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	for _, k := range keys {
		st.PerChart = append(st.PerChart, Bucket{Label: strconv.FormatInt(k, 10), Count: perChart[k]})
	}
	scale(st.PerChart)
	scale(st.Clears)

	nm, err := s.names(ctx, gen)
	if err != nil {
		return nil, err
	}
	nm.charts(f, st.Charts)
	nm.charts(famGF8, st.NamedCharts)
	for _, list := range [][]Named{st.TopSongs, st.Favorites} {
		for i := range list {
			list[i].Name = nm.name(f, list[i].Number, -1)
		}
	}

	s.mu.Lock()
	s.stats[g.Key] = &cached[*Stats]{gen: gen, at: st.At, data: st}
	s.mu.Unlock()
	return st, nil
}

func orDefault(v, d string) string {
	if v == "" {
		return d
	}
	return v
}

func charts(ctx context.Context, c *sql.Conn, q string, args ...any) ([]Chart, bool, error) {
	r, err := queryInts(ctx, c, q, args...)
	if err != nil {
		return nil, false, err
	}
	capped := len(r) > maxCharts
	if capped {
		r = r[:maxCharts]
	}
	out := make([]Chart, len(r))
	for i, v := range r {
		out[i] = Chart{Song: v[0], Chart: v[1], Course: v[2], Records: v[3]}
	}
	return out, capped, nil
}

// histogram counts values in ten equal ranges from 0 to max; negative values, which no handler stores, go in
// the first.
func histogram(ctx context.Context, c *sql.Conn, from string, max int64, args ...any) ([]Bucket, error) {
	width := max/buckets + 1
	col := strings.Fields(from)[0]
	r, err := queryInts(ctx, c, fmt.Sprintf("SELECT MIN(MAX(%s, 0) / %d, %d), COUNT(*) FROM (SELECT %s) GROUP BY 1 ORDER BY 1",
		col, width, buckets-1, from), args...)
	if err != nil {
		return nil, err
	}
	out := make([]Bucket, buckets)
	for i := range out {
		lo := int64(i) * width
		out[i].Label = strconv.FormatInt(lo, 10) + "–" + strconv.FormatInt(lo+width-1, 10)
	}
	for _, v := range r {
		if v[0] >= 0 && v[0] < buckets {
			out[v[0]].Count = v[1]
		}
	}
	scale(out)
	return out, nil
}

func scale(b []Bucket) {
	var top int64
	for _, x := range b {
		if x.Count > top {
			top = x.Count
		}
	}
	for i := range b {
		if top > 0 {
			b[i].Pct = int(b[i].Count * 100 / top)
			if b[i].Count > 0 && b[i].Pct == 0 {
				b[i].Pct = 1
			}
		}
	}
}
