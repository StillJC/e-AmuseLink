package app

import (
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/StillJC/e-AmuseLink/internal/models"
	"github.com/StillJC/e-AmuseLink/internal/remote"
	"github.com/StillJC/e-AmuseLink/internal/services_manager"
)

// Cabinets of remote clients whose credential ends. Synthetic credentials and cabinets, over the real listener.

type lockedClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *lockedClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *lockedClock) set(t time.Time) {
	c.mu.Lock()
	c.t = t
	c.mu.Unlock()
}

type monitored struct {
	a       *App
	dir     string
	url     string
	held    chan struct{} // a request with X-Test-Hold is in progress
	release func()        // lets such requests go on
}

// startMonitored starts a game service with remote connections. clock, unless nil, is what cabinets are observed by.
func startMonitored(t *testing.T, clock *lockedClock) *monitored {
	t.Helper()
	dir, _, _ := remoteDataDir(t, 1)
	released := make(chan struct{})
	m := &monitored{a: open(t, dir, true), dir: dir, held: make(chan struct{}, 1),
		release: sync.OnceFunc(func() { close(released) })}
	if clock != nil {
		m.a.now, m.a.cabinets.now = clock.now, clock.now
	}
	m.a.wrapHandler = func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Test-Hold") != "" {
				m.held <- struct{}{}
				<-released
			}
			h.ServeHTTP(w, r)
		})
	}
	if err := m.a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		m.release() // or a test that failed first would wait here for its request
		m.a.Stop(ctx)
	})
	m.url = "https://" + m.a.Status().Remote.Address + "/"
	return m
}

func (m *monitored) client(t *testing.T, name string, days int) (remote.Client, *http.Client) {
	t.Helper()
	c, cred, err := m.a.AuthorizeRemote(name, days)
	if err != nil {
		t.Fatal(err)
	}
	return c, httpsClient(tlsConfig(t, cred, "localhost"))
}

func (m *monitored) call(t *testing.T, h *http.Client, headers map[string]string) {
	t.Helper()
	if s, _, _, err := send(h, m.url, []byte(servicesGet), headers); err != nil || s != http.StatusOK {
		t.Errorf("request: %d %v", s, err)
	}
}

// cabinet returns the only cabinet that came through the client with the ID given, "" for this computer.
func (m *monitored) cabinet(t *testing.T, client string) Cabinet {
	t.Helper()
	var found []Cabinet
	for _, c := range m.a.Status().Cabinets {
		if c.Client == client {
			found = append(found, c)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d cabinets through %q", len(found), client)
	}
	return found[0]
}

// A revocation makes the client's cabinets inactive at once, keeps what was observed, leaves other cabinets alone,
// and is not undone by a request that was in progress.
func TestRevokedClientsCabinetsAreInactiveAtOnce(t *testing.T) {
	m := startMonitored(t, nil)
	gone, goneHTTP := m.client(t, "gone", 30)
	kept, keptHTTP := m.client(t, "kept", 30)
	post(t, m.a.Status().Address, servicesGet).Body.Close()
	m.call(t, goneHTTP, nil)
	m.call(t, keptHTTP, nil)
	before := m.cabinet(t, gone.ID)
	if !before.Active || before.ClientName != "gone" || before.ClientState != "authorized" {
		t.Fatalf("before: %+v", before)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		m.call(t, goneHTTP, map[string]string{"X-Test-Hold": "1"})
	}()
	<-m.held
	if _, err := m.a.RevokeRemote(gone.ID); err != nil {
		t.Fatal(err)
	}
	after := m.cabinet(t, gone.ID)
	if after.Active || after.ClientState != "revoked" || after.ClientName != "gone" || after.Requests != before.Requests ||
		!after.LastSeen.Equal(before.LastSeen) || !after.FirstSeen.Equal(before.FirstSeen) {
		t.Fatalf("after revoking: %+v, before: %+v", after, before)
	}

	m.release()
	<-done // answered 200: a request in progress completes, and is observed
	late := m.cabinet(t, gone.ID)
	if late.Active || late.Requests != before.Requests+1 || !late.LastSeen.After(before.LastSeen) {
		t.Fatalf("after the request in progress: %+v", late)
	}
	for _, id := range []string{"", kept.ID} {
		if c := m.cabinet(t, id); !c.Active {
			t.Errorf("unaffected cabinet: %+v", c)
		}
	}

	// Still so after the game service restarts.
	if err := m.a.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if c := m.cabinet(t, gone.ID); c.Active || c.ClientState != "revoked" || c.Requests != late.Requests {
		t.Fatalf("service stopped: %+v", c)
	}
	if err := m.a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if c := m.cabinet(t, gone.ID); c.Active || c.Requests != late.Requests {
		t.Fatalf("service started again: %+v", c)
	}
}

// A revocation that cannot be saved holds, and so it does here.
func TestUnsavedRevocationMakesCabinetsInactive(t *testing.T) {
	m := startMonitored(t, nil)
	c, h := m.client(t, "gone", 30)
	m.call(t, h, nil)
	unblock := blockSaving(t, m.dir)
	defer unblock()
	if _, err := m.a.RevokeRemote(c.ID); err == nil {
		t.Fatal("the revocation was saved")
	}
	if got := m.cabinet(t, c.ID); got.Active || got.ClientState != "revoked" {
		t.Fatalf("%+v", got)
	}
}

// An expired credential's cabinets are inactive from the moment it expires, however recent their last request.
func TestExpiredClientsCabinetsAreInactiveAtOnce(t *testing.T) {
	clock := &lockedClock{t: time.Now()}
	m := startMonitored(t, clock)
	short, shortHTTP := m.client(t, "short", 1)
	long, longHTTP := m.client(t, "long", 30)
	clock.set(short.Expires.Add(-time.Second))
	m.call(t, shortHTTP, nil)
	m.call(t, longHTTP, nil)

	clock.set(short.Expires.Add(-1))
	if c := m.cabinet(t, short.ID); !c.Active || c.ClientState != "authorized" {
		t.Fatalf("just before it expires: %+v", c)
	}
	clock.set(short.Expires)
	c := m.cabinet(t, short.ID)
	if c.Active || c.ClientState != "expired" || c.ClientName != "short" || c.Requests != 1 || c.LastSeen.IsZero() {
		t.Fatalf("as it expires: %+v", c)
	}
	// A request that was in progress completes later.
	m.a.cabinets.RequestHandled(models.ModelString(c.Model), c.SourceID, services_manager.Origin{Client: short.ID}, "services.get", true)
	if c := m.cabinet(t, short.ID); c.Active || c.Requests != 2 {
		t.Fatalf("after a late request: %+v", c)
	}
	if c := m.cabinet(t, long.ID); !c.Active {
		t.Fatalf("unaffected cabinet: %+v", c)
	}
}

// Once Revoke has returned, no status shows the client's cabinets as active, while requests keep being observed.
func TestRevocationDuringConcurrentObservations(t *testing.T) {
	m := startMonitored(t, nil)
	gone, _ := m.client(t, "gone", 30)
	kept, _ := m.client(t, "kept", 30)
	observe := func(client string) {
		m.a.cabinets.RequestHandled("D39:J:A:A", testPCBID(1), services_manager.Origin{Client: client}, "services.get", true)
	}
	observe(gone.ID)
	observe(kept.ID)
	if !m.cabinet(t, gone.ID).Active {
		t.Fatal("not active before")
	}

	var revoked atomic.Bool
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					observe(gone.ID)
					observe(kept.ID)
				}
			}
		}()
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				was := revoked.Load()
				for _, c := range m.a.Status().Cabinets {
					if c.Client == gone.ID && c.Active && (was || c.ClientState != "authorized") || c.Client == kept.ID && !c.Active {
						t.Errorf("revoked %v: %+v", was, c)
						return
					}
				}
			}
		}()
	}
	time.Sleep(20 * time.Millisecond)
	if _, err := m.a.RevokeRemote(gone.ID); err != nil {
		t.Error(err)
	}
	revoked.Store(true)
	time.Sleep(100 * time.Millisecond)
	close(stop)
	wg.Wait()
}

// Status does not wait for the lock that starting and issuing credentials hold.
func TestStatusDoesNotWaitForRemoteWork(t *testing.T) {
	m := startMonitored(t, nil)
	c, h := m.client(t, "a", 30)
	m.call(t, h, nil)
	m.a.remoteMu.Lock()
	defer m.a.remoteMu.Unlock()
	got := make(chan Status, 1)
	go func() { got <- m.a.Status() }()
	select {
	case st := <-got:
		if len(st.Cabinets) != 1 || st.Cabinets[0].Client != c.ID || !st.Cabinets[0].Active {
			t.Fatalf("%+v", st.Cabinets)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Status waited")
	}
}
