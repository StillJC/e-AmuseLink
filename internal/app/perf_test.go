//go:build perf

package app

// Measurements for the gameplay pages on large synthetic databases. Not part of the normal test run:
//
//	go test -tags perf -run TestGameplayPerformance -timeout 60m ./internal/app -v
//
// EAMUSELINK_PERF_ROWS sets the number of results (default 100000); EAMUSELINK_PERF_INDEXES=1 measures again with
// the candidate indexes of the S3 report added to a copy. Every database is made here, in a temporary folder, from
// synthetic values, and deleted afterwards.

import (
	"context"
	"database/sql"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/StillJC/e-AmuseLink/internal/gameplay"
)

var candidateIndexes = []string{
	"CREATE INDEX perf_gf10_player ON gf10dm9_scores (game_type, cardid)",
	"CREATE INDEX perf_gf10_chart ON gf10dm9_scores (game_type, netid, seq_mode, score)",
}

func populate(t *testing.T, path string, rows, profiles int) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	r := rand.New(rand.NewSource(1))
	pst, _ := tx.Prepare("INSERT INTO gf10dm9_card_profile (game_type, cardid, name, pass, skill) VALUES (?, ?, ?, '0000', ?)")
	for i := 0; i < profiles; i++ {
		if _, err := pst.Exec(i%2, fmt.Sprintf("E004PERF%08d", i), fmt.Sprintf("PLAYER%05d", i), r.Intn(9000)); err != nil {
			t.Fatal(err)
		}
	}
	sst, _ := tx.Prepare("INSERT INTO gf10dm9_scores (cardid, game_type, netid, seq_mode, flags, score, clear, combo, skill, perc) " +
		"VALUES (?, ?, ?, ?, 0, ?, ?, ?, ?, ?)")
	for i := 0; i < rows; i++ {
		p := r.Intn(profiles)
		card := fmt.Sprintf("E004PERF%08d", p)
		if r.Intn(10) == 0 {
			card = "" // a guest
		}
		// Popular songs get more plays: a skewed song distribution over 300 songs and 4 charts.
		song := int(r.ExpFloat64()*40) % 300
		if _, err := sst.Exec(card, p%2, song, r.Intn(4), r.Intn(1000000), r.Intn(3), r.Intn(800), r.Intn(500), r.Intn(101)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

type timing []time.Duration

func (d timing) String() string {
	if len(d) == 0 {
		return "-"
	}
	s := append(timing(nil), d...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	p := func(q float64) time.Duration { return s[int(float64(len(s)-1)*q)] }
	return fmt.Sprintf("p50 %v, p95 %v, max %v (n=%d)", p(.5).Round(time.Millisecond/10), p(.95).Round(time.Millisecond/10), s[len(s)-1].Round(time.Millisecond/10), len(s))
}

func measure(n int, f func() error) (timing, error) {
	var d timing
	for i := 0; i < n; i++ {
		start := time.Now()
		if err := f(); err != nil {
			return d, err
		}
		d = append(d, time.Since(start))
	}
	return d, nil
}

func TestGameplayPerformance(t *testing.T) {
	rows := 100000
	if v := os.Getenv("EAMUSELINK_PERF_ROWS"); v != "" {
		rows, _ = strconv.Atoi(v)
	}
	profiles := 5000
	a, dir := readyApp(t)
	db := filepath.Join(dir, "server.db")
	start := time.Now()
	populate(t, db, rows, profiles)
	info, _ := os.Stat(db)
	t.Logf("synthetic database: %d results, %d profiles, %.1f MiB, written in %v", rows, profiles, float64(info.Size())/(1<<20), time.Since(start).Round(time.Second))

	run := func(label string, src gameplay.Source, withApp bool) {
		// A new Service for each aggregate, so that every call computes rather than using the cache.
		fresh := func() *gameplay.Service { return gameplay.New(src) }
		svc := fresh()
		g := gameplay.GameByKey("gf10")
		var link string
		results := map[string]timing{}
		// A measurement that fails (a read stopped at the read limit) is reported, and the others go on.
		record := func(name string, n int, f func() error) {
			d, err := measure(n, f)
			results[name] = d
			if err != nil {
				t.Logf("[%s] %s: %v", label, name, err)
			}
		}
		record("summary (all games, cold)", 5, func() error { _, err := fresh().Summary(ctx); return err })
		record("statistics GF10 (cold)", 5, func() error { _, err := fresh().Stats(ctx, g); return err })
		record("players page 1", 10, func() error {
			l, err := svc.Players(ctx, g, "", 1)
			if err == nil {
				link = l.Rows[0].Player.Link
			}
			return err
		})
		record("players search", 10, func() error { _, err := svc.Players(ctx, g, "PLAYER004", 1); return err })
		record("player page (profile, latest, bests)", 10, func() error { _, err := svc.Player(ctx, link); return err })
		for _, mode := range []string{gameplay.ModeBest, gameplay.ModeAll} {
			record("ranking, most-played chart, "+mode, 10, func() error {
				_, err := svc.Ranking(ctx, gameplay.RankingQuery{Game: g, Mode: mode, Song: 0, Chart: 0})
				return err
			})
		}
		keys := make([]string, 0, len(results))
		for k := range results {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			t.Logf("[%s] %-40s %s", label, k, results[k])
		}

		// Game results written while the pages read: a separate read-write pool, as the game service has, with its
		// busy timeout and BEGIN IMMEDIATE, each result in its own transaction as the handlers do.
		w, err := sql.Open("sqlite", "file:"+filepath.ToSlash(db)+"?_pragma=busy_timeout(5000)&_txlock=immediate")
		if err != nil {
			t.Fatal(err)
		}
		defer w.Close()
		write := func(stop <-chan struct{}) (timing, int) {
			var lat timing
			failed := 0
			for i := 0; ; i++ {
				select {
				case <-stop:
					return lat, failed
				default:
				}
				begin := time.Now()
				tx, err := w.BeginTx(context.Background(), nil)
				if err == nil {
					_, err = tx.Exec("INSERT INTO gf10dm9_scores (cardid, game_type, netid, seq_mode, flags, score, clear, combo, skill, perc) VALUES ('E004PERF00000001', 0, 1, 1, 0, ?, 1, 1, 1, 1)", i)
					if err == nil {
						err = tx.Commit()
					} else {
						tx.Rollback()
					}
				}
				if err != nil {
					failed++
				}
				lat = append(lat, time.Since(begin))
				time.Sleep(20 * time.Millisecond)
			}
		}
		stop := make(chan struct{})
		var quiet timing
		var quietFailed int
		done := make(chan struct{})
		go func() { quiet, quietFailed = write(stop); close(done) }()
		time.Sleep(3 * time.Second)
		close(stop)
		<-done
		t.Logf("[%s] game writes alone: %s, failed %d", label, quiet, quietFailed)

		stop = make(chan struct{})
		var busy timing
		var busyFailed int
		var readErrs, reads atomic.Int64
		done = make(chan struct{})
		go func() { busy, busyFailed = write(stop); close(done) }()
		var wg sync.WaitGroup
		deadline := time.Now().Add(8 * time.Second)
		for r := 0; r < 3; r++ { // three browser tabs reloading as fast as they can
			wg.Add(1)
			go func(r int) {
				defer wg.Done()
				for time.Now().Before(deadline) {
					var err error
					switch r {
					case 0:
						_, err = fresh().Stats(ctx, g)
					case 1:
						_, err = svc.Ranking(ctx, gameplay.RankingQuery{Game: g, Song: 0, Chart: 0})
					default:
						_, err = svc.Player(ctx, link)
					}
					reads.Add(1)
					if err != nil {
						readErrs.Add(1)
					}
				}
			}(r)
		}
		wg.Wait()
		close(stop)
		<-done
		t.Logf("[%s] game writes during continuous page reads: %s, failed %d; %d page reads, %d failed", label, busy, busyFailed, reads.Load(), readErrs.Load())
		w.Close() // the simulated game service's pool, closed as a stop would
		if !withApp {
			return
		}

		// Stop and restart during reads.
		if err := a.Start(ctx); err != nil {
			t.Fatal(err)
		}
		var stopTime time.Duration
		readStop := make(chan struct{})
		var bg sync.WaitGroup
		bg.Add(1)
		go func() {
			defer bg.Done()
			for {
				select {
				case <-readStop:
					return
				default:
					fresh().Stats(ctx, g)
				}
			}
		}()
		time.Sleep(500 * time.Millisecond)
		begin := time.Now()
		if err := a.Stop(ctx); err != nil {
			t.Fatal(err)
		}
		stopTime = time.Since(begin)
		close(readStop)
		bg.Wait()
		t.Logf("[%s] stop during continuous statistics reads took %v", label, stopTime.Round(time.Millisecond))

		// Restore during reads.
		backup, err := a.Backup(ctx)
		if err != nil {
			t.Fatal(err)
		}
		readStop = make(chan struct{})
		bg.Add(1)
		go func() {
			defer bg.Done()
			for {
				select {
				case <-readStop:
					return
				default:
					fresh().Stats(ctx, g)
				}
			}
		}()
		time.Sleep(500 * time.Millisecond)
		begin = time.Now()
		if _, err := a.Restore(ctx, backup); err != nil {
			t.Fatal(err)
		}
		t.Logf("[%s] restore during continuous statistics reads took %v", label, time.Since(begin).Round(time.Millisecond))
		close(readStop)
		bg.Wait()
		os.Remove(backup)
	}

	plans(t, a)
	run("no indexes", a, true)

	if os.Getenv("EAMUSELINK_PERF_INDEXES") == "1" {
		w, err := sql.Open("sqlite", db)
		if err != nil {
			t.Fatal(err)
		}
		begin := time.Now()
		for _, s := range candidateIndexes {
			if _, err := w.Exec(s); err != nil {
				t.Fatal(err)
			}
		}
		w.Close()
		info, _ := os.Stat(db)
		t.Logf("candidate indexes built in %v; database now %.1f MiB", time.Since(begin).Round(time.Millisecond), float64(info.Size())/(1<<20))
		// The indexes are not in the schema, so the App would refuse this copy as unknown: it is read through a
		// plain read-only pool instead, with the App closed.
		if err := a.Close(ctx); err != nil {
			t.Fatal(err)
		}
		ro, err := sql.Open("sqlite", "file:"+filepath.ToSlash(db)+"?mode=ro&_pragma=busy_timeout(5000)")
		if err != nil {
			t.Fatal(err)
		}
		ro.SetMaxOpenConns(2)
		defer ro.Close()
		src := plainSource{ro}
		plans(t, src)
		run("candidate indexes", src, false)
	}
}

type plainSource struct{ db *sql.DB }

func (p plainSource) Read(ctx context.Context, fn func(ctx context.Context, conn *sql.Conn, generation uint64) error) error {
	ctx, cancel := context.WithTimeout(ctx, readLimit)
	defer cancel()
	c, err := p.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	return fn(ctx, c, 1)
}

// plans prints the query plan of the main gameplay queries.
func plans(t *testing.T, a gameplay.Source) {
	queries := map[string]string{
		"result counts per game": "SELECT game_type, COUNT(*), SUM(cardid = '') FROM gf10dm9_scores GROUP BY game_type",
		"ranking, best per player": "WITH e AS (SELECT s.*, ROW_NUMBER() OVER (PARTITION BY s.cardid ORDER BY s.score DESC, s.id ASC) AS n " +
			"FROM gf10dm9_scores AS s WHERE s.game_type = 0 AND s.netid = 0 AND s.seq_mode = 0 AND s.cardid != '') " +
			"SELECT RANK() OVER (ORDER BY s.score DESC), s.id, p.name FROM e AS s LEFT JOIN gf10dm9_card_profile AS p " +
			"ON p.game_type = s.game_type AND p.cardid = s.cardid AND s.cardid != '' WHERE s.n = 1 ORDER BY s.score DESC, s.id ASC LIMIT 50",
		"player's result count":   "SELECT COUNT(*) FROM gf10dm9_scores WHERE game_type = 0 AND cardid = 'E004PERF00000001'",
		"player's latest results": "SELECT s.id FROM gf10dm9_card_profile AS p JOIN gf10dm9_scores AS s ON s.game_type = p.game_type AND s.cardid = p.cardid WHERE p.rowid = 1 AND p.game_type = 0 ORDER BY s.id DESC LIMIT 20",
		"profile by link":         "SELECT name FROM gf10dm9_card_profile WHERE rowid = 1 AND game_type = 0",
		"players page":            "SELECT p.rowid, p.name FROM gf10dm9_card_profile AS p WHERE p.game_type = 0 ORDER BY p.name, p.rowid LIMIT 25 OFFSET 0",
	}
	keys := make([]string, 0, len(queries))
	for k := range queries {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		var lines []string
		err := a.Read(ctx, func(ctx context.Context, c *sql.Conn, _ uint64) error {
			rows, err := c.QueryContext(ctx, "EXPLAIN QUERY PLAN "+queries[k])
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var id, parent, notused int
				var detail string
				if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
					return err
				}
				lines = append(lines, detail)
			}
			return rows.Err()
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("plan, %s: %s", k, strings.Join(lines, " | "))
	}
}
