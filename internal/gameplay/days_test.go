package gameplay

import (
	"testing"
	"time"
	_ "time/tzdata" // the test zones, whatever the computer has

	gf10db "github.com/StillJC/e-AmuseLink/services/gf10/db"
)

func zone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// Every day starts at its own first local instant, and the days are contiguous: 24 hours long, except 23 hours on
// the day clocks go forward and 25 on the day they go back. Santiago's changes skip or repeat midnight itself.
func TestDayStartsFollowTheLocalCalendar(t *testing.T) {
	for _, c := range []struct {
		zone       string
		now        [3]int // year, month, day
		short, lng string // the day lasting 23 hours, the one lasting 25, as "01-02"
	}{
		{"America/New_York", [3]int{2026, 3, 15}, "03-08", ""},
		{"America/New_York", [3]int{2026, 11, 5}, "", "11-01"},
		{"Europe/London", [3]int{2026, 4, 2}, "03-29", ""},
		{"Europe/London", [3]int{2026, 10, 30}, "", "10-25"},
		{"America/Santiago", [3]int{2026, 9, 12}, "09-06", ""}, // midnight skipped: Sunday starts at 01:00
		{"America/Santiago", [3]int{2026, 4, 10}, "", "04-04"}, // midnight repeated: Saturday ends at the second 00:00
	} {
		loc := zone(t, c.zone)
		now := time.Date(c.now[0], time.Month(c.now[1]), c.now[2], 15, 0, 0, 0, loc)
		starts := dayStarts(now, statsDays)
		if len(starts) != statsDays+1 {
			t.Fatalf("%d starts", len(starts))
		}
		for i, s := range starts[:statsDays] {
			if s.Add(-time.Second).Day() == s.Day() {
				t.Errorf("%s: %v is not the first instant of its day", c.zone, s)
			}
			h := starts[i+1].Sub(s)
			want := 24 * time.Hour
			switch s.Format("01-02") {
			case c.short:
				want = 23 * time.Hour
			case c.lng:
				want = 25 * time.Hour
			}
			if h != want {
				t.Errorf("%s %s: %v long, want %v", c.zone, s.Format("2006-01-02"), h, want)
			}
		}
		if y, m, d := starts[statsDays-1].Date(); y != c.now[0] || int(m) != c.now[1] || d != c.now[2] {
			t.Errorf("%s: last day %v", c.zone, starts[statsDays-1])
		}
	}
}

// Results are counted on their local calendar day across both daylight saving changes, and a time after now (a clock
// set back) is not recent activity.
func TestStatsDaysAcrossDaylightSaving(t *testing.T) {
	ny := zone(t, "America/New_York")
	for _, c := range []struct {
		name string
		now  time.Time
		at   []time.Time // result times
		want map[string]int64
		week int64 // results in the last 7 days: none after now
	}{
		{"spring forward", time.Date(2026, 3, 10, 12, 0, 0, 0, ny), []time.Time{
			time.Date(2026, 3, 7, 23, 30, 0, 0, ny), // Saturday, just before the 23-hour day
			time.Date(2026, 3, 8, 0, 30, 0, 0, ny),  // the 23-hour day's first hour
			time.Date(2026, 3, 8, 23, 30, 0, 0, ny), // its last hour, 22.5 hours after its start
			time.Date(2026, 3, 9, 0, 0, 0, 0, ny),   // Monday midnight
		}, map[string]int64{"Sat 03-07": 1, "Sun 03-08": 2, "Mon 03-09": 1}, 4},
		{"fall back", time.Date(2026, 11, 3, 12, 0, 0, 0, ny), []time.Time{
			time.Date(2026, 11, 1, 0, 30, 0, 0, ny),                // the 25-hour day's first hour
			time.Date(2026, 11, 1, 1, 30, 0, 0, ny),                // 01:30 EDT
			time.Date(2026, 11, 1, 1, 30, 0, 0, ny).Add(time.Hour), // 01:30 again, EST
			time.Date(2026, 11, 1, 23, 59, 59, 0, ny),              // its last second, 25 hours after its start
			time.Date(2026, 11, 2, 0, 0, 0, 0, ny),                 // Monday midnight
			time.Date(2026, 11, 3, 12, 0, 1, 0, ny),                // a second after now
			time.Date(2026, 11, 20, 0, 0, 0, 0, ny),                // weeks ahead
		}, map[string]int64{"Sun 11-01": 4, "Mon 11-02": 1}, 5},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			f.svc.now = func() time.Time { return c.now }
			for _, at := range c.at {
				f.must(gf10db.New(f.db).SaveScore(f.ctx, gf10db.SaveScoreParams{GameType: 0, Cardid: card(1), Netid: 1,
					Courseid: -1, Score: 1}))
				_, err := f.db.Exec(`UPDATE gf10dm9_scores SET created_at = ? WHERE id = (SELECT MAX(id) FROM gf10dm9_scores)`, at.Unix())
				f.must(err)
			}
			g := GameByKey("gf10")
			st, err := f.svc.Stats(f.ctx, g)
			f.must(err)
			got := map[string]int64{}
			for _, d := range st.Days {
				if d.Count != 0 {
					got[d.Label] = d.Count
				}
			}
			if len(got) != len(c.want) {
				t.Fatalf("days %v, want %v", got, c.want)
			}
			for k, v := range c.want {
				if got[k] != v {
					t.Fatalf("days %v, want %v", got, c.want)
				}
			}
			sum, err := f.svc.Summary(f.ctx)
			f.must(err)
			for _, gc := range sum.Games {
				if gc.Game == g && gc.Week != c.week {
					t.Fatalf("last 7 days %d", gc.Week)
				}
			}
		})
	}
}
