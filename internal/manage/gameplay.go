package manage

import (
	"bytes"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/StillJC/e-AmuseLink/internal/app"
	"github.com/StillJC/e-AmuseLink/internal/database"
	"github.com/StillJC/e-AmuseLink/internal/gameplay"
)

// Gameplay pages: Games, Players, Rankings and Statistics, and the Overview's gameplay section. They read the
// database through app.App.Read and change nothing. Player identities appear only as names, masked card numbers
// and opaque links (see internal/gameplay).

// gameplayError shows why a gameplay page could not be prepared. route is the handler's fixed pattern, the only
// request-related text logged.
func (s *Server) gameplayError(w http.ResponseWriter, req request, title, nav, route string, err error) {
	status, text := http.StatusInternalServerError, "The page could not be prepared. The log has details."
	switch {
	case errors.Is(err, gameplay.ErrBadQuery):
		status, text = http.StatusBadRequest, "That selection is not valid. Choose again from the page."
	case errors.Is(err, gameplay.ErrStaleLink):
		status, text = http.StatusNotFound, "This player link no longer applies: links last until e-AmuseLink exits "+
			"or the database is replaced, and the player may have changed. Find the player again on the Players page."
	case errors.Is(err, gameplay.ErrNoPlayer):
		status, text = http.StatusNotFound, "There is no such player link. Find the player on the Players page."
	case errors.Is(err, gameplay.ErrChanged):
		status, text = http.StatusServiceUnavailable, "The database changed while the page was being prepared. Reload the page."
	case errors.Is(err, app.ErrReadBusy):
		status, text = http.StatusServiceUnavailable, "The database is in use by another operation, such as a start, "+
			"stop, check or restore. Reload the page in a moment."
	case errors.Is(err, app.ErrReadTimeout):
		status, text = http.StatusServiceUnavailable, "Reading the records took too long and was stopped, so that "+
			"cabinets saving results are not kept waiting. Reload the page to try again."
	case errors.Is(err, database.ErrMissing), errors.Is(err, database.ErrUnsupported), errors.Is(err, database.ErrInUse):
		status, text = http.StatusServiceUnavailable, "The database cannot be read: "+err.Error()
	default:
		s.log.Printf("management page: reading gameplay records for %s: %v", route, err)
	}
	w.Header().Set("Retry-After", "2")
	s.render(w, status, "unavailable", s.signed(req, title, nav, text))
}

// gameOf returns the game a request names in its game parameter, or the first of games when it names none.
func gameOf(r *http.Request, games []*gameplay.Game) *gameplay.Game {
	key := r.URL.Query().Get("game")
	if key == "" {
		return games[0]
	}
	for _, g := range games {
		if g.Key == key {
			return g
		}
	}
	return nil
}

func profileGames() []*gameplay.Game {
	var out []*gameplay.Game
	for _, g := range gameplay.Games {
		if g.HasProfiles() {
			out = append(out, g)
		}
	}
	return out
}

// intParam reads a bounded integer parameter; def when missing, ok false when present but not a number in range.
func intParam(r *http.Request, name string, def, min, max int64) (int64, bool) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return def, true
	}
	if len(v) > 12 {
		return 0, false
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < min || n > max {
		return 0, false
	}
	return n, true
}

// pager links to a list's other pages, keeping its other parameters.
type pager struct {
	Page, Pages int
	Prev, Next  string
}

func newPager(path string, q url.Values, page, pages int) pager {
	p := pager{Page: page, Pages: pages}
	link := func(n int) string {
		v := url.Values{}
		for k, x := range q {
			v[k] = x
		}
		v.Set("page", strconv.Itoa(n))
		return path + "?" + v.Encode()
	}
	if page > 1 {
		p.Prev = link(page - 1)
	}
	if page < pages {
		p.Next = link(page + 1)
	}
	return p
}

// Games.

type gameRow struct {
	Game  *gameplay.Game
	Count gameplay.GameCount
}

type gamesData struct {
	Rows    []gameRow
	Catalog gameplay.CatalogStatus
}

func (s *Server) gamesPage(w http.ResponseWriter, r *http.Request, req request) {
	sum, err := s.gameplay.Summary(r.Context())
	if err != nil {
		s.gameplayError(w, req, "Games", "games", "GET /games", err)
		return
	}
	d := gamesData{Rows: make([]gameRow, len(sum.Games))}
	for i, gc := range sum.Games {
		d.Rows[i] = gameRow{Game: gc.Game, Count: gc}
	}
	if d.Catalog, err = s.gameplay.Catalog(r.Context()); err != nil {
		s.gameplayError(w, req, "Games", "games", "GET /games", err)
		return
	}
	s.render(w, http.StatusOK, "games", s.signed(req, "Games", "games", d))
}

// Players.

type playersData struct {
	Games []*gameplay.Game
	List  *gameplay.PlayerList
	Pager pager
}

func (s *Server) playersPage(w http.ResponseWriter, r *http.Request, req request) {
	games := profileGames()
	g := gameOf(r, games)
	page, ok := intParam(r, "page", 1, 1, gameplay.MaxPage)
	if g == nil || !ok {
		s.gameplayError(w, req, "Players", "players", "GET /players", gameplay.ErrBadQuery)
		return
	}
	l, err := s.gameplay.Players(r.Context(), g, r.URL.Query().Get("q"), int(page))
	if err != nil {
		s.gameplayError(w, req, "Players", "players", "GET /players", err)
		return
	}
	q := url.Values{"game": {g.Key}}
	if l.Search != "" {
		q.Set("q", l.Search)
	}
	s.render(w, http.StatusOK, "players", s.signed(req, "Players", "players",
		playersData{Games: games, List: l, Pager: newPager("/players", q, l.Page, l.Pages)}))
}

func (s *Server) playerPage(w http.ResponseWriter, r *http.Request, req request) {
	p, err := s.gameplay.Player(r.Context(), r.PathValue("id"))
	if err != nil {
		s.gameplayError(w, req, "Player", "players", "GET /players/{id}", err)
		return
	}
	s.render(w, http.StatusOK, "player", s.signed(req, p.Player.Name, "players", p))
}

// Rankings.

type chartOption struct {
	Value, Label string
	Selected     bool
}

type rankingsData struct {
	Games     []*gameplay.Game
	Game      *gameplay.Game
	Ranking   *gameplay.Ranking
	Charts    []chartOption
	Capped    bool
	Empty     bool
	Pager     pager
	Find      string // the chart search, "" for none
	Matched   int    // charts the search matched
	All       int    // charts with results
	Ambiguous bool   // the chosen chart's number stands for different songs on different cabinets
}

// maxFind bounds the chart search, in characters.
const maxFind = 32

// cleanFind trims and bounds a chart search.
func cleanFind(v string) string {
	v = strings.TrimSpace(v)
	if r := []rune(v); len(r) > maxFind {
		v = string(r[:maxFind])
	}
	return v
}

// chartMatches reports whether a chart's label (title, numbers and chart value) contains the search, ignoring case.
func chartMatches(label, find string) bool {
	return find == "" || strings.Contains(strings.ToLower(label), strings.ToLower(find))
}

// chartLabel names a chart key: the song or course name from the catalog where it is known, with the stored
// numbers and their column names. Difficulty names are not known, so the chart value is shown as stored.
func chartLabel(g *gameplay.Game, c gameplay.Chart) string {
	f := g.Family
	chart := " · " + f.ChartLabel + " " + strconv.FormatInt(c.Chart, 10)
	title := c.Name.Title
	if title != "" && !c.Name.Complete {
		title += "…"
	}
	if c.Name.Ambiguous {
		chart += " · meaning differs between cabinets"
	}
	if c.Course != -1 {
		if title != "" {
			return title + " (course " + strconv.FormatInt(c.Course, 10) + ")" + chart
		}
		return "Course " + strconv.FormatInt(c.Course, 10) + chart
	}
	if title != "" {
		return title + " (" + f.SongLabel + " " + strconv.FormatInt(c.Song, 10) + ")" + chart
	}
	return f.SongLabel + " " + strconv.FormatInt(c.Song, 10) + chart
}

func chartValue(c gameplay.Chart) string {
	return strconv.FormatInt(c.Song, 10) + "_" + strconv.FormatInt(c.Chart, 10) + "_" + strconv.FormatInt(c.Course, 10)
}

func parseChart(v string) (gameplay.Chart, bool) {
	f := strings.Split(v, "_")
	if len(v) > 40 || len(f) != 3 {
		return gameplay.Chart{}, false
	}
	var n [3]int64
	for i, x := range f {
		var err error
		if n[i], err = strconv.ParseInt(x, 10, 64); err != nil {
			return gameplay.Chart{}, false
		}
	}
	return gameplay.Chart{Song: n[0], Chart: n[1], Course: n[2]}, true
}

func (s *Server) rankingsPage(w http.ResponseWriter, r *http.Request, req request) {
	const route = "GET /rankings"
	g := gameOf(r, gameplay.Games)
	page, ok := intParam(r, "page", 1, 1, gameplay.MaxPage)
	if g == nil || !ok {
		s.gameplayError(w, req, "Rankings", "rankings", route, gameplay.ErrBadQuery)
		return
	}
	query := r.URL.Query()
	q := gameplay.RankingQuery{Game: g, Mode: query.Get("mode"), Metric: query.Get("metric"), Page: int(page)}
	if err := q.Validate(); err != nil {
		s.gameplayError(w, req, "Rankings", "rankings", route, err)
		return
	}
	st, err := s.gameplay.Stats(r.Context(), g)
	if err != nil {
		s.gameplayError(w, req, "Rankings", "rankings", route, err)
		return
	}
	charts := st.Charts
	if q.Mode == gameplay.ModeNamed {
		charts = st.NamedCharts
	}
	data := rankingsData{Games: gameplay.Games, Game: g, Capped: st.ChartsCapped, Find: cleanFind(query.Get("find")), All: len(charts)}
	matching := charts
	if data.Find != "" {
		matching = nil
		for _, c := range charts {
			if chartMatches(chartLabel(g, c), data.Find) {
				matching = append(matching, c)
			}
		}
		data.Matched = len(matching)
		if len(matching) == 0 {
			matching = charts // nothing matched: the page says so and lists every chart
		}
	}

	var picked gameplay.Chart
	if v := query.Get("chart"); v != "" {
		if picked, ok = parseChart(v); !ok || picked.Course != -1 && !g.Family.Course {
			s.gameplayError(w, req, "Rankings", "rankings", route, gameplay.ErrBadQuery)
			return
		}
	} else {
		// The chart with the most records, of those the search matched: a useful first view.
		for _, c := range matching {
			if c.Records > picked.Records {
				picked = c
			}
		}
		if len(charts) == 0 {
			data.Empty = true
			s.render(w, http.StatusOK, "rankings", s.signed(req, "Rankings", "rankings", data))
			return
		}
	}
	listed := false
	for _, c := range matching {
		sel := c.Song == picked.Song && c.Chart == picked.Chart && c.Course == picked.Course
		listed = listed || sel
		data.Ambiguous = data.Ambiguous || sel && c.Name.Ambiguous
		data.Charts = append(data.Charts, chartOption{Value: chartValue(c), Selected: sel,
			Label: chartLabel(g, c) + " (" + strconv.FormatInt(c.Records, 10) + ")"})
	}
	if !listed {
		// The chosen chart is not among those the search matched, or has no records: listed first, as chosen.
		for _, c := range charts {
			if c.Song == picked.Song && c.Chart == picked.Chart && c.Course == picked.Course {
				data.Ambiguous = c.Name.Ambiguous
				data.Charts = append([]chartOption{{Value: chartValue(c), Selected: true,
					Label: chartLabel(g, c) + " (" + strconv.FormatInt(c.Records, 10) + ")"}}, data.Charts...)
				listed = true
			}
		}
	}
	if !listed {
		// A chart asked for by address that has no records here: shown as chosen, so the list does not name another.
		data.Charts = append([]chartOption{{Value: chartValue(picked), Selected: true, Label: chartLabel(g, picked) + " (no records)"}}, data.Charts...)
	}
	q.Course = picked.Course != -1
	q.Song, q.Chart = picked.Song, picked.Chart
	if q.Course {
		q.Song = picked.Course
	}
	rk, err := s.gameplay.Ranking(r.Context(), q)
	if err != nil {
		s.gameplayError(w, req, "Rankings", "rankings", route, err)
		return
	}
	data.Ranking = rk
	if len(rk.Rows) > 0 && rk.Rows[0].Name.Ambiguous {
		data.Ambiguous = true
	}
	pagerValues := url.Values{"game": {g.Key}, "mode": {rk.Query.Mode}, "metric": {rk.Query.Metric}, "chart": {chartValue(picked)}}
	if data.Find != "" {
		pagerValues.Set("find", data.Find)
	}
	data.Pager = newPager("/rankings", pagerValues, rk.Query.Page, rk.Pages)
	s.render(w, http.StatusOK, "rankings", s.signed(req, "Rankings", "rankings", data))
}

// Statistics.

type statsData struct {
	Games []*gameplay.Game
	Stats *gameplay.Stats
}

func (s *Server) statsPage(w http.ResponseWriter, r *http.Request, req request) {
	g := gameOf(r, gameplay.Games)
	if g == nil {
		s.gameplayError(w, req, "Statistics", "stats", "GET /stats", gameplay.ErrBadQuery)
		return
	}
	st, err := s.gameplay.Stats(r.Context(), g)
	if err != nil {
		s.gameplayError(w, req, "Statistics", "stats", "GET /stats", err)
		return
	}
	s.render(w, http.StatusOK, "stats", s.signed(req, "Statistics", "stats", statsData{Games: gameplay.Games, Stats: st}))
}

// gameplaySummary is the Overview's gameplay section, an HTML fragment the page's script loads once after the page
// itself, and again on request: the status the page polls every 5 seconds reads no records.
func (s *Server) gameplaySummary(w http.ResponseWriter, r *http.Request) {
	var data struct {
		Summary *gameplay.Summary
		Problem string
	}
	sum, err := s.gameplay.Summary(r.Context())
	switch {
	case err == nil:
		data.Summary = sum
	case errors.Is(err, app.ErrReadBusy), errors.Is(err, app.ErrReadTimeout), errors.Is(err, gameplay.ErrChanged):
		data.Problem = "The records cannot be read just now; the database is busy. Try again in a moment."
	case errors.Is(err, database.ErrMissing), errors.Is(err, database.ErrUnsupported), errors.Is(err, database.ErrInUse):
		data.Problem = "The records cannot be read: " + err.Error()
	default:
		s.log.Printf("management page: reading gameplay records for GET /api/gameplay: %v", err)
		data.Problem = "The records could not be read. The log has details."
	}
	var b bytes.Buffer
	if err := s.fragments.ExecuteTemplate(&b, "summary", data); err != nil {
		s.log.Printf("management page: gameplay summary: %v", err)
		http.Error(w, "The section could not be shown; see the log.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(b.Bytes())
}
