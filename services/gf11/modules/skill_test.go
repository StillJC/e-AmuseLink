package modules

import (
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/StillJC/e-AmuseLink/internal/dbtest"
	"github.com/StillJC/e-AmuseLink/services/gf11/models"
)

// A skill total is the sum of the player's best cleared skill per song, top 30 songs. A player with no cleared
// song has none: the recalculation used to store NULL into the NOT NULL skill column, which failed the whole
// gameend (H10B L5, GF11 and DM10).

type stage struct{ netid, clear, skill, score int }

// endFor builds a gameend for players given by gdid ("" for a player without a card), each playing stages.
// Stage numbers are given per song, as the games send them in <stagedata>.
func endFor(gdids []string, stages [][]stage) string {
	var sd, pl strings.Builder
	seen := map[int]bool{}
	for _, ss := range stages {
		for _, s := range ss {
			if !seen[s.netid] {
				seen[s.netid] = true
				fmt.Fprintf(&sd, `<stage no="%d" netid="%d"/>`, s.netid, s.netid)
			}
		}
	}
	for i, gdid := range gdids {
		attr := ""
		if gdid != "" {
			attr = ` gdid="` + gdid + `"`
		}
		fmt.Fprintf(&pl, `<player no="%d"%s name="A"><play clear="0">`, i, attr)
		for _, s := range stages[i] {
			fmt.Fprintf(&pl, `<stage no="%d" seqmode="1" flags="0" perc="50" score="%d" clear="%d" skill="%d" combo="10"/>`,
				s.netid, s.score, s.clear, s.skill)
		}
		pl.WriteString(`</play></player>`)
	}
	return `<gamedata method="gameend"><id sid="SID000000001" pcbid="` + srcid + `"/>` +
		`<stagedata mode="1" nr="1">` + sd.String() + `</stagedata><shoprank point="5" shopname="TEST" pref="13"/>` +
		pl.String() + `</gamedata>`
}

func newInstrument(t *testing.T, gameType int) (*moduleLocal, *sql.DB) {
	t.Helper()
	conn := dbtest.Open(t, "../sql/schema.sql")
	return NewModuleLocal(conn, gameType), conn
}

func mustRegister(t *testing.T, m *moduleLocal, card, irid string) string {
	t.Helper()
	gdid, err := register(t, m, card, irid)
	if err != nil {
		t.Fatal(err)
	}
	return gdid
}

func end(t *testing.T, m *moduleLocal, body string) *models.Response_GameData_GameEnd {
	t.Helper()
	reply, err := dbtest.Call(t, m, srcid, "gamedata", "gameend", body)
	if err != nil {
		t.Fatalf("gameend: %v", err)
	}
	r := reply.(*models.Response_GameData_GameEnd)
	if r.System.Status != 0 {
		t.Errorf("status %d", r.System.Status)
	}
	return r
}

// checkPlayers checks the answer names each player in request order with its skill and one stage answer per
// stage played.
func checkPlayers(t *testing.T, r *models.Response_GameData_GameEnd, skills []int, stages []int) {
	t.Helper()
	if len(r.Players) != len(skills) {
		t.Fatalf("%d players answered, want %d", len(r.Players), len(skills))
	}
	for i, p := range r.Players {
		if p.Number != i || p.Skill != skills[i] || len(p.Stages) != stages[i] {
			t.Errorf("player %d answered no %d skill %d with %d stages, want skill %d with %d stages",
				i, p.Number, p.Skill, len(p.Stages), skills[i], stages[i])
		}
	}
}

func skillOf(t *testing.T, conn *sql.DB, gameType int, gdid string) int64 {
	t.Helper()
	return dbtest.Int(t, conn, "SELECT skill FROM gf11dm10_card_profile WHERE game_type = ? AND gdid = ?", gameType, gdid)
}

func scores(t *testing.T, conn *sql.DB, gdid string) int64 {
	t.Helper()
	return dbtest.Int(t, conn, "SELECT COUNT(*) FROM gf11dm10_scores WHERE gdid = ?", gdid)
}

func forBoth(t *testing.T, f func(t *testing.T, gameType int)) {
	for _, gameType := range []int{0, 1} {
		t.Run([]string{"guitar", "drums"}[gameType], func(t *testing.T) { f(t, gameType) })
	}
}

func TestFailedFirstPlayIsSaved(t *testing.T) {
	forBoth(t, func(t *testing.T, gameType int) {
		m, conn := newInstrument(t, gameType)
		gdid := mustRegister(t, m, "0123456789abcdef", "IR1")
		if s := skillOf(t, conn, gameType, gdid); s != 0 {
			t.Fatalf("new player's skill %d", s)
		}
		// A failed stage can carry a skill value; it does not count.
		r := end(t, m, endFor([]string{gdid}, [][]stage{{{netid: 10, clear: 0, skill: 55, score: 300}}}))
		checkPlayers(t, r, []int{0}, []int{1})
		if r.Players[0].Stages[0].All != 1 {
			t.Errorf("answered %+v", r.Players[0].Stages[0])
		}
		if s := skillOf(t, conn, gameType, gdid); s != 0 {
			t.Errorf("skill %d after a failed first play", s)
		}
		if n := scores(t, conn, gdid); n != 1 {
			t.Errorf("%d scores saved", n)
		}
	})
}

func TestFailedPlayKeepsEarlierSkill(t *testing.T) {
	forBoth(t, func(t *testing.T, gameType int) {
		m, conn := newInstrument(t, gameType)
		gdid := mustRegister(t, m, "0123456789abcdef", "IR1")
		end(t, m, endFor([]string{gdid}, [][]stage{{{netid: 10, clear: 1, skill: 100, score: 900}}}))
		// A failed play of another song, and a failed better play of the cleared one.
		r := end(t, m, endFor([]string{gdid}, [][]stage{{{netid: 11, clear: 0, skill: 40}, {netid: 10, clear: 0, skill: 150}}}))
		checkPlayers(t, r, []int{100}, []int{2})
		if s := skillOf(t, conn, gameType, gdid); s != 100 {
			t.Errorf("skill %d, want 100", s)
		}
		if n := scores(t, conn, gdid); n != 3 {
			t.Errorf("%d scores saved", n)
		}
	})
}

// The best cleared skill per song counts, for the 30 best songs.
func TestClearedPlaysCountBestPerSongTop30(t *testing.T) {
	forBoth(t, func(t *testing.T, gameType int) {
		m, conn := newInstrument(t, gameType)
		gdid := mustRegister(t, m, "0123456789abcdef", "IR1")
		r := end(t, m, endFor([]string{gdid}, [][]stage{{{netid: 10, clear: 1, skill: 100}, {netid: 11, clear: 1, skill: 30}}}))
		checkPlayers(t, r, []int{130}, []int{2})
		end(t, m, endFor([]string{gdid}, [][]stage{{{netid: 10, clear: 1, skill: 80}}}))
		if s := skillOf(t, conn, gameType, gdid); s != 130 {
			t.Errorf("skill %d, want 130", s)
		}

		// 31 more songs, skills 1 to 31: only the 30 best of the 33 songs count.
		var ss []stage
		all := []int{100, 30}
		for i := 1; i <= 31; i++ {
			ss = append(ss, stage{netid: 100 + i, clear: 1, skill: i})
			all = append(all, i)
		}
		end(t, m, endFor([]string{gdid}, [][]stage{ss}))
		if s, want := skillOf(t, conn, gameType, gdid), top30(all); s != int64(want) {
			t.Errorf("skill %d, want %d", s, want)
		}
	})
}

func top30(skills []int) int {
	sorted := append([]int(nil), skills...)
	sort.Sort(sort.Reverse(sort.IntSlice(sorted)))
	sum := 0
	for _, s := range sorted[:min(30, len(sorted))] {
		sum += s
	}
	return sum
}

// A linked session's gameend carries a player with no clears next to an established one: both are saved.
func TestSessionWithNewAndEstablishedPlayers(t *testing.T) {
	forBoth(t, func(t *testing.T, gameType int) {
		m, conn := newInstrument(t, gameType)
		established := mustRegister(t, m, "0123456789abcdef", "IR1")
		end(t, m, endFor([]string{established}, [][]stage{{{netid: 10, clear: 1, skill: 100}}}))
		newcomer := mustRegister(t, m, "fedcba9876543210", "IR2")

		r := end(t, m, endFor([]string{newcomer, established},
			[][]stage{{{netid: 10, clear: 0, skill: 20}}, {{netid: 10, clear: 1, skill: 120}}}))
		checkPlayers(t, r, []int{0, 120}, []int{1, 1})
		for _, p := range r.Players {
			if p.SkillAll != 2 || p.Stages[0].All != 3 {
				t.Errorf("player %d answered %+v", p.Number, p)
			}
		}
		if s := skillOf(t, conn, gameType, newcomer); s != 0 {
			t.Errorf("newcomer's skill %d", s)
		}
		if s := skillOf(t, conn, gameType, established); s != 120 {
			t.Errorf("established player's skill %d, want 120", s)
		}
		if a, b := scores(t, conn, newcomer), scores(t, conn, established); a != 1 || b != 2 {
			t.Errorf("scores %d and %d, want 1 and 2", a, b)
		}
	})
}

// A player without a card is saved under gdid -1 and touches no profile.
func TestAnonymousPlayIsUnchanged(t *testing.T) {
	forBoth(t, func(t *testing.T, gameType int) {
		m, conn := newInstrument(t, gameType)
		gdid := mustRegister(t, m, "0123456789abcdef", "IR1")
		end(t, m, endFor([]string{gdid}, [][]stage{{{netid: 10, clear: 1, skill: 100}}}))

		r := end(t, m, endFor([]string{""}, [][]stage{{{netid: 10, clear: 1, skill: 200, score: 990}}}))
		checkPlayers(t, r, []int{0}, []int{1})
		if r.Players[0].SkillOrder != 0 || r.Players[0].Stages[0].All != 2 || r.Players[0].Stages[0].Best != 1 {
			t.Errorf("answered %+v", r.Players[0])
		}
		if n := scores(t, conn, "-1"); n != 1 {
			t.Errorf("%d anonymous scores", n)
		}
		if n := dbtest.Int(t, conn, "SELECT COUNT(*) FROM gf11dm10_card_profile"); n != 1 {
			t.Errorf("%d profiles", n)
		}
		if s := skillOf(t, conn, gameType, gdid); s != 100 {
			t.Errorf("registered player's skill %d", s)
		}
	})
}

// A real database failure still saves nothing of the result, for a player with no clears and for the second
// player of a session after the first was written.
func TestNoClearResultStillRollsBackOnFailure(t *testing.T) {
	forBoth(t, func(t *testing.T, gameType int) {
		m, conn := newInstrument(t, gameType)
		first := mustRegister(t, m, "0123456789abcdef", "IR1")
		second := mustRegister(t, m, "fedcba9876543210", "IR2")
		failed := endFor([]string{first}, [][]stage{{{netid: 10, clear: 0, skill: 0}}})
		session := endFor([]string{first, second}, [][]stage{{{netid: 10, clear: 0}}, {{netid: 10, clear: 1, skill: 50}}})

		before := dbtest.Rows(t, conn)
		dbtest.FailWrites(t, conn, "gf11dm10_card_profile", "UPDATE")
		_, err := dbtest.Call(t, m, srcid, "gamedata", "gameend", failed)
		dbtest.Injected(t, err, "injected failure")
		dbtest.Unchanged(t, conn, before)
		dbtest.Exec(t, conn, "DROP TRIGGER dbtest_fail_gf11dm10_card_profile_UPDATE")

		dbtest.Exec(t, conn, `CREATE TRIGGER dbtest_fail_second BEFORE UPDATE ON gf11dm10_card_profile
			WHEN NEW.gdid = `+second+` BEGIN SELECT RAISE(ABORT, 'injected failure'); END`)
		_, err = dbtest.Call(t, m, srcid, "gamedata", "gameend", session)
		dbtest.Injected(t, err, "injected failure")
		dbtest.Unchanged(t, conn, before)

		dbtest.Exec(t, conn, "DROP TRIGGER dbtest_fail_second")
		checkPlayers(t, end(t, m, session), []int{0, 50}, []int{1, 1})
	})
}

// The gameend shape the games sent in H10B L5, with identities replaced: a two-player GF11 request for an
// unplayed stage, whose play element has no score, clear, skill or combo attributes, plus the session, IR, land,
// judge and condition elements the server reads but does not use. Every attempt failed before the fix.
func TestGameEndAsSentInL5(t *testing.T) {
	forBoth(t, func(t *testing.T, gameType int) {
		m, conn := newInstrument(t, gameType)
		p1 := mustRegister(t, m, "0123456789abcdef", "IR1")
		p2 := mustRegister(t, m, "fedcba9876543210", "IR2")
		player := func(no int, gdid string) string {
			return fmt.Sprintf(`<player no="%d" gdid="%s" name="A">`, no, gdid) +
				`<condition styles="32" hidden="0" recovery="0"/>` +
				`<judge perfect="0" great="0" good="0" poor="0" miss="35"/>` +
				`<play clear="0" time="291" mnr="2" nnr="2"><stage no="0" seqmode="1" flags="4096" perc="-1"/></play>` +
				`<land team="4" point="0" spoint="0"/></player>`
		}
		body := `<gamedata method="gameend"><id sid="SID000000001" pcbid="` + srcid + `"/>` +
			`<stagedata mode="1" nr="1"><stage no="0" netid="10"/></stagedata>` +
			`<shoprank point="0" shopname="TEST" pref="13"/><session flag="2"/><ir irall="4" ircom="4"/>` +
			`<landdata round="4"/>` + player(0, p1) + player(1, p2) + `</gamedata>`

		before := dbtest.Rows(t, conn)
		r := end(t, m, body)
		checkPlayers(t, r, []int{0, 0}, []int{1, 1})
		for _, p := range r.Players {
			if p.SkillAll != 2 || p.Stages[0].All != 2 {
				t.Errorf("player %d answered %+v", p.Number, p)
			}
		}
		after := dbtest.Rows(t, conn)
		if after["gf11dm10_scores"] != before["gf11dm10_scores"]+2 {
			t.Errorf("%d scores saved, want 2", after["gf11dm10_scores"]-before["gf11dm10_scores"])
		}
		for _, gdid := range []string{p1, p2} {
			var score, clear, skill, combo, perc, flags int64
			if err := conn.QueryRow(`SELECT score, clear, skill, combo, perc, flags FROM gf11dm10_scores WHERE gdid = ?`,
				gdid).Scan(&score, &clear, &skill, &combo, &perc, &flags); err != nil {
				t.Fatal(err)
			}
			if score != 0 || clear != 0 || skill != 0 || combo != 0 || perc != -1 || flags != 4096 {
				t.Errorf("stored %d %d %d %d %d %d", score, clear, skill, combo, perc, flags)
			}
			if s := skillOf(t, conn, gameType, gdid); s != 0 {
				t.Errorf("skill %d", s)
			}
		}
	})
}
