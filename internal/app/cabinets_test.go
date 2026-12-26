package app

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/StillJC/e-AmuseLink/internal/models"
	"github.com/StillJC/e-AmuseLink/internal/services_manager"
)

// The tracker keeps a source ID only in the PCBID form games send, and a model only in its protocol form, so a
// request cannot make it hold arbitrary text; it never holds more than MaxSourceCabinets entries from one source.
func TestCabinetIdentitiesAreBounded(t *testing.T) {
	tr := newCabinetTracker(time.Now)
	long := strings.Repeat("A", 1<<20)
	tr.RequestHandled(models.ModelString("C39:J:A:A:2004000000"), "0140010203040506070B", services_manager.Origin{}, "services.get", true)
	tr.RequestHandled(models.ModelString("C39:J:A:A:"+long), long, services_manager.Origin{}, "services.get", true)
	tr.RequestHandled(models.ModelString("C39:J:A:A"), "TAROYAMADA-86420", services_manager.Origin{}, "services.get", true)
	tr.RequestHandled(models.ModelString(long+":J:A:A"), "0140010203040506070b", services_manager.Origin{}, "services.get", false)

	got := map[string]Cabinet{}
	for _, c := range tr.snapshot() {
		got[c.Model+" "+c.SourceID] = c
		if len(c.Model) > len("unrecognized model") || len(c.SourceID) > 20 {
			t.Errorf("unbounded entry %.40q %.40q", c.Model, c.SourceID)
		}
	}
	if c, ok := got["C39:J:A:A 0140010203040506070B"]; !ok || c.Requests != 1 {
		t.Errorf("PCBID entry %+v", got)
	}
	// Requests with other source IDs count toward one entry per model, without the ID.
	if c, ok := got["C39:J:A:A "]; !ok || c.Requests != 2 {
		t.Errorf("non-PCBID entry %+v", got)
	}
	if c, ok := got["unrecognized model "]; !ok || c.Failures != 1 {
		t.Errorf("unrecognized model entry %+v", got)
	}

	for i := 0; i < 3*MaxSourceCabinets; i++ {
		tr.RequestHandled(models.ModelString("C39:J:A:A"), "0140"+strings.Repeat("0", 12)+strings.ToUpper(hex4(i)), services_manager.Origin{}, "x", true)
	}
	if n := len(tr.snapshot()); n != MaxSourceCabinets {
		t.Errorf("%d cabinets kept", n)
	}
}

func hex4(i int) string {
	const digits = "0123456789abcdef"
	return string([]byte{digits[i>>12&15], digits[i>>8&15], digits[i>>4&15], digits[i&15]})
}

type testClock struct{ t time.Time }

func (c *testClock) now() time.Time { return c.t }

func testPCBID(n int) string { return fmt.Sprintf("0140%016X", n) }

func (t *cabinetTracker) has(client, model, srcid string) bool {
	for _, c := range t.snapshot() {
		if c.Client == client && c.Model == model && c.SourceID == srcid {
			return true
		}
	}
	return false
}

func TestCabinetIdentity(t *testing.T) {
	tr := newCabinetTracker(time.Now)
	for _, r := range []struct {
		client, model string
		id            int
	}{
		{"", "D39:J:A:A", 1}, {"", "D39:J:A:A", 1}, // one cabinet, twice
		{"", "D39:J:A:A", 2},                         // another of the same game
		{"", "D40:J:A:A", 1},                         // the same PCBID reported by another game
		{"a", "D39:J:A:A", 1}, {"b", "D39:J:A:A", 1}, // the same PCBID through two clients
		{"a", "D39:J:A:A", 2}, // two cabinets behind one client
	} {
		tr.RequestHandled(models.ModelString(r.model), testPCBID(r.id), services_manager.Origin{Client: r.client}, "services.get", true)
	}
	list := tr.snapshot()
	if len(list) != 6 {
		t.Fatalf("%d cabinets: %+v", len(list), list)
	}
	for _, c := range list {
		want := uint64(1)
		if c.Client == "" && c.Model == "D39:J:A:A" && c.SourceID == testPCBID(1) {
			want = 2
		}
		if c.Requests != want {
			t.Errorf("%+v: want %d requests", c, want)
		}
	}
}

func TestMarkActive(t *testing.T) {
	start := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	const timeout = 420 * time.Second
	for _, x := range []struct {
		name    string
		srcid   string
		seen    time.Duration // since start
		now     time.Duration
		running bool
		want    bool
	}{
		{"just seen", testPCBID(1), time.Second, time.Second, true, true},
		{"seen as the service started", testPCBID(1), 0, time.Second, true, true},
		{"a moment before the time", testPCBID(1), 0, timeout - 1, true, true},
		{"at the time", testPCBID(1), 0, timeout, true, false},
		{"seen before the service last started", testPCBID(1), -1, time.Second, true, false},
		{"service not running", testPCBID(1), time.Second, time.Second, false, false},
		{"no PCBID", "", time.Second, time.Second, true, false},
	} {
		list := []Cabinet{{SourceID: x.srcid, LastSeen: start.Add(x.seen)}}
		markActive(list, x.running, start, start.Add(x.now), timeout)
		if list[0].Active != x.want {
			t.Errorf("%s: active %v", x.name, list[0].Active)
		}
	}
	for state, want := range map[string]bool{"authorized": true, "revoked": false, "expired": false, "": false} {
		list := []Cabinet{{SourceID: testPCBID(1), LastSeen: start, Client: "x", ClientState: state}}
		markActive(list, true, start, start, timeout)
		if list[0].Active != want {
			t.Errorf("credential %q: active %v", state, list[0].Active)
		}
	}
}

// A full source loses its own cabinet seen longest ago; other sources' stay.
func TestCabinetsOfOneSourceDoNotPushOutOthers(t *testing.T) {
	clock := &testClock{time.Now()}
	tr := newCabinetTracker(clock.now)
	add := func(client string, id int) {
		clock.t = clock.t.Add(time.Second)
		tr.RequestHandled("D39:J:A:A", testPCBID(id), services_manager.Origin{Client: client}, "x", true)
	}
	add("", 1)
	add("quiet", 1)
	for i := 0; i < MaxSourceCabinets; i++ {
		add("busy", i)
	}
	add("busy", 0) // seen again, so the next to go is 1
	add("busy", 1000)
	if !tr.has("busy", "D39:J:A:A", testPCBID(0)) || tr.has("busy", "D39:J:A:A", testPCBID(1)) || !tr.has("busy", "D39:J:A:A", testPCBID(2)) {
		t.Error("not the cabinet seen longest ago was forgotten")
	}
	for i := 0; i < 5*MaxSourceCabinets; i++ {
		add("busy", 2000+i)
	}
	if !tr.has("", "D39:J:A:A", testPCBID(1)) || !tr.has("quiet", "D39:J:A:A", testPCBID(1)) {
		t.Error("one client's cabinets pushed out another's")
	}
	if n := len(tr.snapshot()); n != MaxSourceCabinets+2 {
		t.Errorf("%d cabinets", n)
	}
}

// With every place taken, the cabinet seen longest ago of all is forgotten; of several seen at once, always the same.
func TestCabinetEvictionIsPredictable(t *testing.T) {
	var first string
	for run := 0; run < 20; run++ {
		clock := &testClock{time.Unix(1000, 0)}
		tr := newCabinetTracker(clock.now)
		for i := 0; i < MaxCabinets; i++ {
			tr.RequestHandled("D39:J:A:A", testPCBID(i), services_manager.Origin{Client: fmt.Sprint("client", i/(MaxSourceCabinets/2))}, "x", true)
		}
		if n := len(tr.snapshot()); n != MaxCabinets {
			t.Fatalf("%d cabinets", n)
		}
		clock.t = clock.t.Add(time.Second)
		tr.RequestHandled("D39:J:A:A", testPCBID(9999), services_manager.Origin{Client: "late"}, "x", true)
		if n := len(tr.snapshot()); n != MaxCabinets || !tr.has("late", "D39:J:A:A", testPCBID(9999)) {
			t.Fatalf("%d cabinets after one more", n)
		}
		gone := ""
		for i := 0; i < MaxCabinets; i++ {
			if !tr.has(fmt.Sprint("client", i/(MaxSourceCabinets/2)), "D39:J:A:A", testPCBID(i)) {
				gone += testPCBID(i)
			}
		}
		if first == "" {
			first = gone
		}
		if gone != testPCBID(0) || gone != first {
			t.Fatalf("forgot %q", gone)
		}
	}
}

func TestCabinetTrackerConcurrency(t *testing.T) {
	tr := newCabinetTracker(time.Now)
	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for i := 0; i < 2000; i++ {
				tr.RequestHandled("D39:J:A:A", testPCBID(i%100), services_manager.Origin{Client: fmt.Sprint(w)}, "x", i%2 == 0)
			}
		}()
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				list := tr.snapshot()
				markActive(list, true, time.Time{}, time.Now(), time.Minute)
				if len(list) > MaxCabinets {
					t.Errorf("%d cabinets", len(list))
				}
			}
		}()
	}
	wg.Wait()
	if tr.requests.Load() != 16000 || tr.failures.Load() != 8000 {
		t.Errorf("%d requests, %d failures", tr.requests.Load(), tr.failures.Load())
	}
}

// Cabinets are not kept over an e-AmuseLink restart, and the configured time is used.
func TestCabinetsAreForgottenOnRestart(t *testing.T) {
	dir, _ := dataDirWithPort(t, "  # cabinet_inactive_after: 420", "  cabinet_inactive_after: 600")
	a := open(t, dir, true)
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	post(t, a.Status().Address, servicesGet).Body.Close()
	if st := a.Status(); len(st.Cabinets) != 1 || !st.Cabinets[0].Active || st.CabinetTimeout != 10*time.Minute {
		t.Fatalf("%+v %v", st.Cabinets, st.CabinetTimeout)
	}
	if err := a.Close(ctx); err != nil {
		t.Fatal(err)
	}
	a = open(t, dir, false)
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(a.Status().Cabinets); n != 0 {
		t.Fatalf("%d cabinets after a restart", n)
	}
}
