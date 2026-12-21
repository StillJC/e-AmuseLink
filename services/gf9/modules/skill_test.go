package modules

import (
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/StillJC/e-AmuseLink/internal/dbtest"
	"github.com/StillJC/e-AmuseLink/services/gf9/models"
)

// A skill total is the sum of the player's best cleared skill per song, top 30 songs. A player with no cleared
// song has none: the recalculation used to store NULL into the NOT NULL skill column, which failed the whole
// gameend (found in GF11/DM10 in H10B L5; the GF9/DM8 query is the same). GF9/DM8 make the profile at the
// card's first gameend.

const srcid = "0140010203040506070B"

type stage struct{ music, clear, skill, score int }

const (
	cardA = "0123456789abcdef"
	cardB = "fedcba9876543210"
)

// endFor builds a gameend for players given by card ("" for a player without a card), each playing stages.
func endFor(cards []string, stages [][]stage) string {
	var pl strings.Builder
	for i, card := range cards {
		fmt.Fprintf(&pl, `<player no="%d" cardid="%s" name="%%41"><condition styles="0" hidden="0" recovery="0"/>`+
			`<puzzle no="1" flags="0" out="0"/><play nr="%d" clear="0" gamemode="1">`, i, card, len(stages[i]))
		for _, s := range stages[i] {
			fmt.Fprintf(&pl, `<stage musicnum="%d" seqmode="1" flags="0" score="%d" clear="%d" skill="%d" combo="10"/>`,
				s.music, s.score, s.clear, s.skill)
		}
		pl.WriteString(`</play></player>`)
	}
	return `<gamedata method="gameend"><shoprank point="5" shopname="TEST" pref="13"/><session flag="0"/>` +
		pl.String() + `</gamedata>`
}

func newInstrument(t *testing.T, gameType int) (*moduleLocal, *sql.DB) {
	t.Helper()
	conn := dbtest.Open(t, "../sql/schema.sql")
	return NewModuleLocal(conn, gameType), conn
}

func call(t *testing.T, m *moduleLocal, body string) (*models.Response_GameData_GameEnd, error) {
	t.Helper()
	reply, err := dbtest.Call(t, m, srcid, "gamedata", "gameend", body)
	if err != nil {
		return nil, err
	}
	return reply.(*models.Response_GameData_GameEnd), nil
}

func end(t *testing.T, m *moduleLocal, body string) *models.Response_GameData_GameEnd {
	t.Helper()
	r, err := call(t, m, body)
	if err != nil {
		t.Fatalf("gameend: %v", err)
	}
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

func skillOf(t *testing.T, conn *sql.DB, gameType int, card string) int64 {
	t.Helper()
	return dbtest.Int(t, conn, "SELECT skill FROM gf9dm8_card_profile WHERE game_type = ? AND cardid = ?", gameType, card)
}

func scores(t *testing.T, conn *sql.DB, card string) int64 {
	t.Helper()
	return dbtest.Int(t, conn, "SELECT COUNT(*) FROM gf9dm8_scores WHERE cardid = ?", card)
}

func forBoth(t *testing.T, f func(t *testing.T, gameType int)) {
	for _, gameType := range []int{0, 1} {
		t.Run([]string{"guitar", "drums"}[gameType], func(t *testing.T) { f(t, gameType) })
	}
}

// A new card's first play, failed, makes its profile with skill 0.
func TestFailedFirstPlayIsSaved(t *testing.T) {
	forBoth(t, func(t *testing.T, gameType int) {
		m, conn := newInstrument(t, gameType)
		// A failed stage can carry a skill value; it does not count.
		r := end(t, m, endFor([]string{cardA}, [][]stage{{{music: 114, clear: 0, skill: 55, score: 300}}}))
		checkPlayers(t, r, []int{0}, []int{1})
		if r.Players[0].Stages[0].All != 1 || r.Players[0].SkillAll != 1 {
			t.Errorf("answered %+v", r.Players[0])
		}
		if s := skillOf(t, conn, gameType, cardA); s != 0 {
			t.Errorf("skill %d after a failed first play", s)
		}
		if n := scores(t, conn, cardA); n != 1 {
			t.Errorf("%d scores saved", n)
		}
	})
}

func TestFailedPlayKeepsEarlierSkill(t *testing.T) {
	forBoth(t, func(t *testing.T, gameType int) {
		m, conn := newInstrument(t, gameType)
		end(t, m, endFor([]string{cardA}, [][]stage{{{music: 114, clear: 1, skill: 100, score: 900}}}))
		// A failed play of another song, and a failed better play of the cleared one.
		r := end(t, m, endFor([]string{cardA}, [][]stage{{{music: 115, clear: 0, skill: 40}, {music: 114, clear: 0, skill: 150}}}))
		checkPlayers(t, r, []int{100}, []int{2})
		if s := skillOf(t, conn, gameType, cardA); s != 100 {
			t.Errorf("skill %d, want 100", s)
		}
		if n := scores(t, conn, cardA); n != 3 {
			t.Errorf("%d scores saved", n)
		}
	})
}

// The best cleared skill per song counts, for the 30 best songs.
func TestClearedPlaysCountBestPerSongTop30(t *testing.T) {
	forBoth(t, func(t *testing.T, gameType int) {
		m, conn := newInstrument(t, gameType)
		r := end(t, m, endFor([]string{cardA}, [][]stage{{{music: 114, clear: 1, skill: 100}, {music: 115, clear: 1, skill: 30}}}))
		checkPlayers(t, r, []int{130}, []int{2})
		end(t, m, endFor([]string{cardA}, [][]stage{{{music: 114, clear: 1, skill: 80}}}))
		if s := skillOf(t, conn, gameType, cardA); s != 130 {
			t.Errorf("skill %d, want 130", s)
		}

		// 31 more songs, skills 1 to 31: only the 30 best of the 33 songs count.
		var ss []stage
		all := []int{100, 30}
		for i := 1; i <= 31; i++ {
			ss = append(ss, stage{music: 200 + i, clear: 1, skill: i})
			all = append(all, i)
		}
		end(t, m, endFor([]string{cardA}, [][]stage{ss}))
		if s, want := skillOf(t, conn, gameType, cardA), top30(all); s != int64(want) {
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

// A two-player gameend carries a new player with no clears next to an established one: both are saved.
func TestSessionWithNewAndEstablishedPlayers(t *testing.T) {
	forBoth(t, func(t *testing.T, gameType int) {
		m, conn := newInstrument(t, gameType)
		end(t, m, endFor([]string{cardA}, [][]stage{{{music: 114, clear: 1, skill: 100}}}))

		r := end(t, m, endFor([]string{cardB, cardA}, [][]stage{{{music: 114, clear: 0, skill: 20}}, {{music: 114, clear: 1, skill: 120}}}))
		checkPlayers(t, r, []int{0, 120}, []int{1, 1})
		for _, p := range r.Players {
			if p.SkillAll != 2 || p.Stages[0].All != 3 {
				t.Errorf("player %d answered %+v", p.Number, p)
			}
		}
		if s := skillOf(t, conn, gameType, cardB); s != 0 {
			t.Errorf("newcomer's skill %d", s)
		}
		if s := skillOf(t, conn, gameType, cardA); s != 120 {
			t.Errorf("established player's skill %d, want 120", s)
		}
		if a, b := scores(t, conn, cardB), scores(t, conn, cardA); a != 1 || b != 2 {
			t.Errorf("scores %d and %d, want 1 and 2", a, b)
		}
	})
}

// A player without a card is saved with an empty card id and makes no profile.
func TestAnonymousPlayIsUnchanged(t *testing.T) {
	forBoth(t, func(t *testing.T, gameType int) {
		m, conn := newInstrument(t, gameType)
		end(t, m, endFor([]string{cardA}, [][]stage{{{music: 114, clear: 1, skill: 100}}}))

		r := end(t, m, endFor([]string{""}, [][]stage{{{music: 114, clear: 1, skill: 200, score: 990}}}))
		checkPlayers(t, r, []int{0}, []int{1})
		if r.Players[0].SkillOrder != 0 || r.Players[0].Stages[0].All != 2 || r.Players[0].Stages[0].Best != 1 {
			t.Errorf("answered %+v", r.Players[0])
		}
		if n := scores(t, conn, ""); n != 1 {
			t.Errorf("%d anonymous scores", n)
		}
		if n := dbtest.Int(t, conn, "SELECT COUNT(*) FROM gf9dm8_card_profile"); n != 1 {
			t.Errorf("%d profiles", n)
		}
		if s := skillOf(t, conn, gameType, cardA); s != 100 {
			t.Errorf("registered player's skill %d", s)
		}
	})
}

// A real database failure still saves nothing of the result, for a player with no clears and for the second
// player after the first was written.
func TestNoClearResultStillRollsBackOnFailure(t *testing.T) {
	forBoth(t, func(t *testing.T, gameType int) {
		m, conn := newInstrument(t, gameType)
		failed := endFor([]string{cardA}, [][]stage{{{music: 114, clear: 0}}})
		session := endFor([]string{cardA, cardB}, [][]stage{{{music: 114, clear: 0}}, {{music: 114, clear: 1, skill: 50}}})

		before := dbtest.Rows(t, conn)
		dbtest.Exec(t, conn, `CREATE TRIGGER dbtest_fail_skill BEFORE UPDATE OF skill ON gf9dm8_card_profile
			BEGIN SELECT RAISE(ABORT, 'injected failure'); END`)
		_, err := call(t, m, failed)
		dbtest.Injected(t, err, "injected failure")
		dbtest.Unchanged(t, conn, before)
		dbtest.Exec(t, conn, "DROP TRIGGER dbtest_fail_skill")

		dbtest.Exec(t, conn, `CREATE TRIGGER dbtest_fail_second BEFORE UPDATE OF skill ON gf9dm8_card_profile
			WHEN NEW.cardid = '`+cardB+`' BEGIN SELECT RAISE(ABORT, 'injected failure'); END`)
		_, err = call(t, m, session)
		dbtest.Injected(t, err, "injected failure")
		dbtest.Unchanged(t, conn, before)

		dbtest.Exec(t, conn, "DROP TRIGGER dbtest_fail_second")
		checkPlayers(t, end(t, m, session), []int{0, 50}, []int{1, 1})
	})
}
