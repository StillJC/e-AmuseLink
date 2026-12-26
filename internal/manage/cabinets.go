package manage

import (
	"bytes"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/StillJC/e-AmuseLink/internal/app"
	"github.com/StillJC/e-AmuseLink/internal/gameplay"
)

// Cabinets: what the game service has observed of the cabinets that sent it requests (app.Cabinet), kept in memory
// only. The page and the part of it that its script loads every few seconds show the same thing, and reading them
// changes nothing.

// gameOfModel returns the game that serves a model string, or nil.
func gameOfModel(model string) *gameplay.Game {
	f := strings.Split(model, ":")
	for _, g := range gameplay.Games {
		for _, m := range g.Models {
			if matchesModel(strings.Split(m, ":"), f) {
				return g
			}
		}
	}
	return nil
}

func matchesModel(pattern, fields []string) bool {
	if len(pattern) != len(fields) {
		return false
	}
	for i, p := range pattern {
		if p != "*" && p != fields[i] {
			return false
		}
	}
	return true
}

// isCabinet reports whether an entry stands for a cabinet: a PCBID and a game that e-AmuseLink serves. Anything else
// is requests from something else, or malformed ones, and is never counted as a cabinet.
func isCabinet(c app.Cabinet) bool { return c.SourceID != "" && gameOfModel(c.Model) != nil }

func activeCabinets(list []app.Cabinet) int {
	n := 0
	for _, c := range list {
		if c.Active && isCabinet(c) {
			n++
		}
	}
	return n
}

// maskSourceID shows enough of a PCBID to tell cabinets apart: the first and last four digits.
func maskSourceID(id string) string {
	if len(id) != 20 {
		return "not a PCBID"
	}
	return id[:4] + "…" + id[16:]
}

type cabinetView struct {
	app.Cabinet
	Game   string
	Masked string // the source ID as shown; the whole one is never put on a page
	Ago    string
}

// A cabinetGroup is one generation: the guitar and drum games that share a family of tables.
type cabinetGroup struct {
	Title            string
	Active, Inactive int
	Cabinets         []cabinetView
}

type cabinetsData struct {
	At               time.Time
	State            string
	Running          bool
	Active, Inactive int
	Generations      int // with an active cabinet
	Groups           []cabinetGroup
	Other            []cabinetView // see isCabinet
	Timeout          string
	Max, MaxSource   int
}

func (s *Server) cabinets() cabinetsData {
	st := s.app.Status()
	now := s.now()
	d := cabinetsData{At: now, State: strings.ToLower(stateText[st.State]), Running: st.State == app.Running,
		Timeout: strings.TrimSuffix(duration(st.CabinetTimeout), " 0 s"), Max: app.MaxCabinets, MaxSource: app.MaxSourceCabinets}

	list := make([]cabinetView, 0, len(st.Cabinets))
	for _, c := range st.Cabinets {
		list = append(list, cabinetView{Cabinet: c, Masked: maskSourceID(c.SourceID),
			Ago: duration(now.Sub(c.LastSeen))})
	}
	// An order that requests do not change, so that rows stay in place while the page updates: by model, this
	// computer's first, then by LAN address, then by client, and by first request.
	sort.SliceStable(list, func(i, j int) bool {
		a, b := &list[i], &list[j]
		switch {
		case a.Model != b.Model:
			return a.Model < b.Model
		case a.ClientName != b.ClientName:
			return a.ClientName < b.ClientName
		case a.Client != b.Client:
			return a.Client < b.Client
		case a.LAN != b.LAN:
			return a.LAN < b.LAN
		case !a.FirstSeen.Equal(b.FirstSeen):
			return a.FirstSeen.Before(b.FirstSeen)
		}
		return a.SourceID < b.SourceID
	})

	// Generations and their games in the order of gameplay.Games.
	groups := map[*gameplay.Family]*cabinetGroup{}
	var order []*gameplay.Family
	for _, g := range gameplay.Games {
		group := groups[g.Family]
		if group == nil {
			group = &cabinetGroup{Title: g.Title}
			groups[g.Family] = group
			order = append(order, g.Family)
		} else {
			group.Title += " / " + g.Title
		}
		for _, c := range list {
			if !isCabinet(c.Cabinet) || gameOfModel(c.Model) != g {
				continue
			}
			c.Game = g.Title
			group.Cabinets = append(group.Cabinets, c)
			if c.Active {
				group.Active++
			} else {
				group.Inactive++
			}
		}
	}
	for _, f := range order {
		g := groups[f]
		if len(g.Cabinets) == 0 {
			continue
		}
		d.Groups = append(d.Groups, *g)
		d.Active += g.Active
		d.Inactive += g.Inactive
		if g.Active > 0 {
			d.Generations++
		}
	}
	for _, c := range list {
		if isCabinet(c.Cabinet) {
			continue
		}
		c.Game = "Not a game e-AmuseLink serves"
		if g := gameOfModel(c.Model); g != nil {
			c.Game = g.Title
		}
		d.Other = append(d.Other, c)
	}
	return d
}

func (s *Server) cabinetsPage(w http.ResponseWriter, r *http.Request, req request) {
	s.render(w, http.StatusOK, "cabinets", s.signed(req, "Cabinets", "cabinets", s.cabinets()))
}

// cabinetsPart answers the Cabinets page's script with the part of the page that changes.
func (s *Server) cabinetsPart(w http.ResponseWriter, r *http.Request) {
	var b bytes.Buffer
	if err := s.fragments.ExecuteTemplate(&b, "cabinets", s.cabinets()); err != nil {
		s.log.Printf("management page: cabinets: %v", err)
		http.Error(w, "The section could not be shown; see the log.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(b.Bytes())
}
