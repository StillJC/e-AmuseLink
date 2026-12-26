package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// The game service on the local network. These tests bind only loopback addresses, so that they run anywhere and make
// no firewall ask: testLAN's listener stands for the LAN address, and says so of the connections it accepts. The test
// in internal/manage that uses a real address of this computer runs on Linux.

const (
	lanHost    = "192.168.77.20"
	emulatorIP = "http://192.168.50.1/"
)

type testLAN struct {
	a    *App
	port int
	real string // where the listener for lanHost really is

	mu   sync.Mutex
	peer string // whom the next connection is from
}

type addrOf string

func (a addrOf) Network() string { return "tcp" }
func (a addrOf) String() string  { return string(a) }

type lanConn struct {
	net.Conn
	local, remote addrOf
}

func (c lanConn) LocalAddr() net.Addr  { return c.local }
func (c lanConn) RemoteAddr() net.Addr { return c.remote }

type lanListener struct {
	net.Listener
	l *testLAN
}

func (ln lanListener) Addr() net.Addr { return addrOf(fmt.Sprintf("%s:%d", lanHost, ln.l.port)) }

func (ln lanListener) Accept() (net.Conn, error) {
	c, err := ln.Listener.Accept()
	if err != nil {
		return nil, err
	}
	ln.l.mu.Lock()
	defer ln.l.mu.Unlock()
	return lanConn{c, addrOf(ln.Addr().String()), addrOf(ln.l.peer + ":1025")}, nil
}

func newTestLAN(t *testing.T, edits ...string) *testLAN {
	t.Helper()
	dir, port := dataDirWithPort(t, append([]string{`host: "127.0.0.1"`, `host: "` + lanHost + `"`}, edits...)...)
	return useTestLAN(open(t, dir, true), port)
}

func useTestLAN(a *App, port int) *testLAN {
	l := &testLAN{a: a, port: port}
	a.lanAddresses = func() []LANAddress { return []LANAddress{{"10.9.8.7", "other"}, {lanHost, "test"}} }
	a.listen = func(network, address string) (net.Listener, error) {
		if !strings.HasPrefix(address, lanHost+":") {
			return net.Listen(network, address)
		}
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		l.real = ln.Addr().String()
		return lanListener{ln, l}, nil
	}
	return l
}

// call sends services.get for model and srcid over the LAN from the address given, or with none from this computer,
// and returns the answer. The Host header is one a request could use to pose as an emulator's.
func (l *testLAN) call(t *testing.T, from, model, srcid string) string {
	t.Helper()
	to := fmt.Sprintf("127.0.0.1:%d", l.port)
	if from != "" {
		to = l.real
		l.mu.Lock()
		l.peer = from
		defer l.mu.Unlock()
	}
	body := `<call model="` + model + `" srcid="` + srcid + `"><services method="get"/></call>`
	req, _ := http.NewRequest("POST", "http://"+to+"/services", strings.NewReader(body))
	req.Host = "192.168.50.1"
	req.Close = true
	if from != "" {
		// Accept needs the mutex, which this function holds until the connection was given its peer.
		l.mu.Unlock()
		defer l.mu.Lock()
	}
	resp, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%s from %q: %d", model, from, resp.StatusCode)
	}
	return string(b)
}

var itemURL = regexp.MustCompile(`url="([^"]*)"`)

// urls returns the distinct addresses in a services.get answer, other than the keepalive's, and the keepalive.
func urls(t *testing.T, answer string) (services []string, keepalive string) {
	t.Helper()
	seen := map[string]bool{}
	for _, m := range itemURL.FindAllStringSubmatch(answer, -1) {
		u := strings.ReplaceAll(m[1], "&amp;", "&")
		if strings.HasPrefix(u, "pa=") {
			keepalive = u
		} else if !seen[u] {
			seen[u] = true
			services = append(services, u)
		}
	}
	if len(services) == 0 || keepalive == "" {
		t.Fatalf("no services in %s", answer)
	}
	return services, keepalive
}

var lanModels = []string{"C08:J:A:A", "C07:J:B:A", "C39:J:A:A", "C38:J:A:A", "D10:J:A:B", "D09:J:A:A", "D39:J:A:A", "D40:J:A:A"}

// Every generation is told the LAN address over the LAN and the emulator's on this computer, at the same time.
func TestLANCabinetsAreToldTheLANAddress(t *testing.T) {
	l := newTestLAN(t)
	if err := l.a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	address := fmt.Sprintf("%s:%d", lanHost, l.port)
	if s := l.a.Status(); s.Address != address || s.LocalAddress != fmt.Sprintf("127.0.0.1:%d", l.port) ||
		s.LANServicesHost != address || s.ServicesHost != "192.168.50.1" {
		t.Fatalf("status %+v", s)
	}
	for i, model := range lanModels {
		services, keepalive := urls(t, l.call(t, "192.168.77.50", model, testPCBID(i)))
		if len(services) != 1 || services[0] != "http://"+address+"/" || keepalive != "pa=127.0.0.1&ga=127.0.0.1&ping=ping://127.0.0.1" {
			t.Errorf("%s over the LAN: %q %q", model, services, keepalive)
		}
		services, keepalive = urls(t, l.call(t, "", model, testPCBID(i)))
		if len(services) != 1 || services[0] != emulatorIP || keepalive != "pa=192.168.0.1&ga=133.221.3.1&ping=ping://10.2.1.10" {
			t.Errorf("%s on this computer: %q %q", model, services, keepalive)
		}
	}
	// ee'mall's shop server too.
	shop := `<call model="D39:J:A:A" srcid="0140010203040506070B"><shopinf method="getsservip" srcip="1"/></call>`
	for to, want := range map[string]string{l.real: lanHost, fmt.Sprintf("127.0.0.1:%d", l.port): "192.168.50.1"} {
		resp, err := http.Post("http://"+to+"/", "text/xml", strings.NewReader(shop))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if !bytes.Contains(b, []byte(`ipaddr="`+want+`"`)) {
			t.Errorf("shop server, want %s: %s", want, b)
		}
	}

	if err := l.a.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	for _, addr := range []string{l.real, fmt.Sprintf("127.0.0.1:%d", l.port)} {
		if c, err := net.DialTimeout("tcp4", addr, time.Second); err == nil {
			c.Close()
			t.Errorf("still listening on %s", addr)
		}
	}
}

// Cabinets on the LAN are told apart by address, from those on this computer, and share no limit with them.
func TestLANCabinetsAreObserved(t *testing.T) {
	l := newTestLAN(t)
	if err := l.a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			post(t, l.real, fmt.Sprintf(`<call model="%s" srcid="%s"><services method="get"/></call>`, lanModels[i%len(lanModels)], testPCBID(100+i)))
		}(i)
	}
	wg.Wait()
	if n := len(l.a.Status().Cabinets); n != 24 {
		t.Fatalf("%d cabinets after 24 at the same time", n)
	}

	l.call(t, "192.168.77.50", "D39:J:A:A", testPCBID(1))
	l.call(t, "192.168.77.51", "D39:J:A:A", testPCBID(1))
	l.call(t, "192.168.77.51", "D39:J:A:A", testPCBID(1))
	l.call(t, "", "D39:J:A:A", testPCBID(1))
	got := map[string]uint64{}
	for _, c := range l.a.Status().Cabinets {
		if c.SourceID == testPCBID(1) {
			if !c.Active || c.Client != "" {
				t.Errorf("%+v", c)
			}
			got[c.LAN] = c.Requests
		}
	}
	if len(got) != 3 || got["192.168.77.50"] != 1 || got["192.168.77.51"] != 2 || got[""] != 1 {
		t.Fatalf("seen from %v", got)
	}

	// One address sending made-up identities pushes out its own only.
	for i := 0; i < MaxSourceCabinets+10; i++ {
		l.call(t, "192.168.77.66", "D40:J:A:A", testPCBID(1000+i))
	}
	n := map[string]int{}
	for _, c := range l.a.Status().Cabinets {
		n[c.LAN]++
	}
	if n["192.168.77.66"] != MaxSourceCabinets || n["192.168.77.50"] != 1 || n["192.168.77.51"] != 1 || n[""] != 1 {
		t.Fatalf("after a flood: %v", n)
	}
	// Addresses are for the page: the log does not get them.
	if log := strings.Join(l.a.RecentLogs(), "\n"); strings.Contains(log, "192.168.77.5") || strings.Contains(log, "192.168.77.66") {
		t.Error("a cabinet's address is in the log")
	}
}

// The configured services host is kept for the LAN when it was customized, and by the override.
func TestLANKeepsCustomAddresses(t *testing.T) {
	for _, x := range [][3]string{
		{`services_host: "192.168.50.1"`, `services_host: "10.0.0.5:90"`, "http://10.0.0.5:90/"},
		{`services_host: "192.168.50.1"`, "services_host: \"192.168.50.1\"\n  lan_services_host: \"192.168.50.1\"", emulatorIP},
		{`services_host: "192.168.50.1"`, "services_host: \"10.0.0.5:90\"\n  lan_services_host: \"192.168.50.1\"", emulatorIP},
	} {
		l := newTestLAN(t, x[0], x[1])
		if err := l.a.Start(ctx); err != nil {
			t.Fatal(err)
		}
		if services, _ := urls(t, l.call(t, "192.168.77.50", "D39:J:A:A", testPCBID(1))); len(services) != 1 || services[0] != x[2] {
			t.Errorf("%s: %q", x[1], services)
		}
		l.a.Stop(ctx)
	}
}

func TestLANAddressProblemsAreReported(t *testing.T) {
	start := func(l *testLAN, want ...string) {
		t.Helper()
		err := l.a.Start(ctx)
		if err == nil {
			t.Fatal("started")
		}
		for _, w := range want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%v: lacks %q", err, w)
			}
		}
		if s := l.a.Status(); s.State != Stopped || s.LastError == "" || !portFree(t, l.port) && !strings.Contains(err.Error(), "127.0.0.1:") {
			t.Errorf("after %v: %+v", err, s)
		}
	}
	// The address is not, or no longer, this computer's.
	l := newTestLAN(t)
	l.a.lanAddresses = func() []LANAddress { return []LANAddress{{"10.9.8.7", "Ethernet"}} }
	start(l, lanHost+" is not an address of this computer", "10.9.8.7 (Ethernet)")
	l.a.lanAddresses = func() []LANAddress { return nil }
	start(l, "no local network address now")
	// Once it is, the service starts.
	useTestLAN(l.a, l.port)
	if err := l.a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	l.a.Stop(ctx)

	// The port is taken on 127.0.0.1: nothing stays bound on the LAN.
	ln, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", l.port))
	if err != nil {
		t.Fatal(err)
	}
	start(l, fmt.Sprintf("127.0.0.1:%d", l.port), "emulators on this computer")
	ln.Close()
	if c, err := net.DialTimeout("tcp4", l.real, time.Second); err == nil {
		c.Close()
		t.Error("the LAN listener was left open")
	}

	l.a.listen = func(string, string) (net.Listener, error) {
		return nil, &net.OpError{Op: "listen", Err: os.NewSyscallError("bind", syscall.EACCES)}
	}
	start(l, "may not use the port", "docs/LAN.md")
}

// brokenListener fails, or stays open, as its test says.
type brokenListener struct {
	net.Listener
	fail chan struct{} // closed to make Accept fail with err, without closing the listener
	err  error
}

func (l brokenListener) Accept() (net.Conn, error) {
	type accepted struct {
		c   net.Conn
		err error
	}
	got := make(chan accepted, 1)
	go func() { c, err := l.Listener.Accept(); got <- accepted{c, err} }()
	select {
	case a := <-got:
		return a.c, a.err
	case <-l.fail:
		return nil, l.err
	}
}

// Either listener failing, in whatever way, ends both: the service says it failed and why, Ended reports it, neither
// address answers, and Stop releases the database.
func TestListenerFailureEndsTheService(t *testing.T) {
	const closed, fails = "closed by something else", "accepting fails"
	for _, x := range []struct {
		lan   bool
		which int
		how   string
	}{
		{false, 0, closed}, {false, 0, fails}, {true, 0, closed}, {true, 0, fails}, {true, 1, closed}, {true, 1, fails},
	} {
		t.Run(fmt.Sprintf("LAN %v, listener %d, %s", x.lan, x.which, x.how), func(t *testing.T) {
			var l *testLAN
			if x.lan {
				l = newTestLAN(t)
			} else {
				dir, port := dataDirWithPort(t)
				l = &testLAN{a: open(t, dir, true), port: port, real: fmt.Sprintf("127.0.0.1:%d", port)}
			}
			var lns []brokenListener
			l.a.wrapListener = func(ln net.Listener) net.Listener {
				b := brokenListener{ln, make(chan struct{}), errors.New("listener broke")}
				lns = append(lns, b)
				return b
			}
			if err := l.a.Start(ctx); err != nil {
				t.Fatal(err)
			}
			for _, addr := range []string{l.real, fmt.Sprintf("127.0.0.1:%d", l.port)} {
				post(t, addr, servicesGet)
			}
			select {
			case <-l.a.Ended():
				t.Fatal("ended while serving")
			default:
			}

			want := "listener broke"
			if x.how == closed {
				want = net.ErrClosed.Error()
				lns[x.which].Listener.Close()
			} else {
				close(lns[x.which].fail)
			}
			select {
			case <-l.a.Ended():
			case <-time.After(5 * time.Second):
				t.Fatal("Ended not closed")
			}
			// Failed by the time Ended says so, with the first listener's error and not the other's.
			if s := l.a.Status(); s.State != Failed || !strings.Contains(s.LastError, want) {
				t.Errorf("state %s, error %q", s.State, s.LastError)
			}
			for _, addr := range []string{l.real, fmt.Sprintf("127.0.0.1:%d", l.port)} {
				if c, err := net.DialTimeout("tcp4", addr, time.Second); err == nil {
					c.Close()
					t.Errorf("%s still answers", addr)
				}
			}
			if n := strings.Count(strings.Join(l.a.RecentLogs(), "\n"), "game service stopped serving"); n != 1 {
				t.Errorf("%d failures logged", n)
			}
			if err := l.a.Stop(ctx); err != nil {
				t.Fatal(err)
			}
			if s := l.a.Status(); s.State != Stopped || !strings.Contains(s.LastError, want) || l.a.db != nil {
				t.Errorf("after stop: %s, %q", s.State, s.LastError)
			}
			// It starts again, and a normal stop is not a failure.
			l.a.wrapListener = nil
			if err := l.a.Start(ctx); err != nil {
				t.Fatal(err)
			}
			post(t, l.real, servicesGet)
			if err := l.a.Stop(ctx); err != nil {
				t.Fatal(err)
			}
			if s := l.a.Status(); s.State != Stopped || s.LastError != "" {
				t.Errorf("after a normal stop: %s, %q", s.State, s.LastError)
			}
			select {
			case <-l.a.Ended():
			default:
				t.Error("Ended not closed by a normal stop")
			}
			if n := strings.Count(strings.Join(l.a.RecentLogs(), "\n"), "game service stopped serving"); n != 1 {
				t.Errorf("%d failures logged after a normal stop", n)
			}
		})
	}
}

// A request in progress when a listener closes finishes with the database open, and Stop waits for it.
func TestListenerFailureKeepsRequestsInProgress(t *testing.T) {
	l := newTestLAN(t)
	var lns []net.Listener
	l.a.wrapListener = func(ln net.Listener) net.Listener { lns = append(lns, ln); return ln }
	entered, release := make(chan struct{}), make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseOnce)
	l.a.wrapHandler = func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(entered)
			<-release
			next.ServeHTTP(w, r)
		})
	}
	if err := l.a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	result := make(chan int, 1)
	go func() {
		resp, err := http.Post("http://"+l.real+"/", "text/xml", strings.NewReader(servicesGet))
		if err != nil {
			result <- -1
			return
		}
		resp.Body.Close()
		result <- resp.StatusCode
	}()
	<-entered
	lns[1].Close() // the other listener than the request's
	<-l.a.Ended()
	if s := l.a.Status(); s.State != Failed {
		t.Errorf("state %s", s.State)
	}

	short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	if err := l.a.Stop(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("stop with a request in progress: %v", err)
	}
	if l.a.db == nil || l.a.db.DB.PingContext(ctx) != nil {
		t.Fatal("database closed while a request may still use it")
	}
	releaseOnce()
	if err := l.a.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if code := <-result; code != http.StatusOK || l.a.db != nil {
		t.Errorf("request in progress got %d", code)
	}
}

// slowListener reports a closed listener to the server only once gate is closed.
type slowListener struct {
	net.Listener
	gate chan struct{}
}

func (l slowListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		<-l.gate
	}
	return c, err
}

// A listener that closed just before Stop does not make Stop report requests that are not there.
func TestStopAfterAListenerClosed(t *testing.T) {
	l := newTestLAN(t)
	gate := make(chan struct{})
	var lns []net.Listener
	l.a.wrapListener = func(ln net.Listener) net.Listener { lns = append(lns, ln); return slowListener{ln, gate} }
	if err := l.a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	post(t, l.real, servicesGet) // it is accepting
	lns[0].Close()
	time.AfterFunc(100*time.Millisecond, func() { close(gate) })
	if err := l.a.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if s := l.a.Status(); s.State != Stopped || l.a.db != nil {
		t.Errorf("state %s", s.State)
	}
}

// Update files a list names are for everyone; a folder exposed whole is for this computer only, by the listener a
// request came in on and nothing it says; e-AmuseLink's own files are for no one. Checked by what is answered.
func TestStaticFilesByConnection(t *testing.T) {
	dir, remotePort := staticSetup(t)
	text, err := os.ReadFile(filepath.Join(dir, "config.yml"))
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "config.yml"), bytes.Replace(text, []byte(`host: "127.0.0.1"`), []byte(`host: "`+lanHost+`"`), 1), 0o600)
	a := open(t, dir, false)
	cfg, err := a.Config()
	if err != nil {
		t.Fatal(err)
	}
	l := useTestLAN(a, cfg.Settings.Port)
	l.peer = "192.168.77.50"
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Stop(ctx) })
	_, cred, err := a.AuthorizeRemote("client", 30)
	if err != nil {
		t.Fatal(err)
	}
	plain := &http.Client{Timeout: 10 * time.Second}
	get := map[string]fetcher{
		"this computer": fetchWith(t, plain, fmt.Sprintf("http://127.0.0.1:%d", l.port)),
		"LAN":           fetchWith(t, plain, "http://"+l.real),
		"LAN, posing as this computer": func(method, path string) (int, string) {
			req, _ := http.NewRequest(method, "http://"+l.real+path, nil)
			req.Host = fmt.Sprintf("127.0.0.1:%d", l.port)
			for _, h := range []string{"X-Forwarded-For", "X-Real-IP", "Forwarded", "X-Forwarded-Host", "Client-IP"} {
				req.Header.Set(h, "127.0.0.1")
			}
			resp, err := plain.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			b, _ := io.ReadAll(resp.Body)
			return resp.StatusCode, string(b)
		},
		"remote client": fetchWith(t, httpsClient(tlsConfig(t, cred, "localhost")), fmt.Sprintf("https://127.0.0.1:%d", remotePort)),
	}
	for from, get := range get {
		served := map[string]string{"/updates/data.bin": "update data", "/updates/same.bin": "file b", "/updates/jd/x.bin": "x before"}
		folders := map[string]string{"/upd/data.bin": "update data", "/upd/a.bin": "file a", "/dir/updates/b.bin": "file b"}
		for path, want := range served {
			if s, b := get("GET", path); s != http.StatusOK || b != want {
				t.Errorf("%s, listed file %s: %d %q", from, path, s, b)
			}
		}
		for path, content := range folders {
			s, b := get("GET", path)
			if from == "this computer" && (s != http.StatusOK || b != content) {
				t.Errorf("%s, folder file %s: %d %q", from, path, s, b)
			}
			if from != "this computer" && (s != http.StatusNotFound || strings.Contains(b, content)) {
				t.Errorf("%s, folder file %s: %d %q", from, path, s, b)
			}
		}
		for _, path := range []string{"/all/config.yml", "/all/store/records.dat", "/updates/hard.bin", "/updates/j/authority.key",
			"/updates/cred.pem", "/upd/hard.bin", "/upd/cred.pem", "/upd/j/authority.key", "/dir/config.yml",
			"/dir/store/records.dat", "/dir/remote/server.key", "/dir/backups/old.db", "/upd/%2e%2e/config.yml"} {
			if s, b := get("GET", path); s != http.StatusNotFound || strings.Contains(b, "PRIVATE KEY") || strings.Contains(b, "SQLite") ||
				strings.Contains(b, "server:") {
				t.Errorf("%s, private file %s: %d", from, path, s)
			}
		}
	}
	// A link led elsewhere after start is refused to everyone.
	jd := filepath.Join(dir, "updates", "jd")
	if err := os.Remove(jd); err != nil {
		t.Fatal(err)
	}
	link(t, jd, filepath.Join(dir, "updates", "other"))
	for from, get := range get {
		if s, b := get("GET", "/updates/jd/x.bin"); s != http.StatusNotFound || strings.Contains(b, "x after") {
			t.Errorf("%s, retargeted link: %d %q", from, s, b)
		}
	}
}

// Remote clients reach the server through an emulator's network, whatever address the game service has, and are
// authorized as before.
func TestRemoteClientsBesideTheLAN(t *testing.T) {
	dir, port, _ := remoteDataDir(t, 1)
	path := dir + "/config.yml"
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(path, bytes.Replace(text, []byte(`host: "127.0.0.1"`), []byte(`host: "`+lanHost+`"`), 1), 0o600)
	l := useTestLAN(open(t, dir, true), port)
	if err := l.a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	client, cred, err := l.a.AuthorizeRemote("den", 30)
	if err != nil {
		t.Fatal(err)
	}
	h := httpsClient(tlsConfig(t, cred, "localhost"))
	url := "https://" + l.a.Status().Remote.Address + "/"
	status, _, body, err := send(h, url, []byte(servicesGet), nil)
	if err != nil || status != http.StatusOK {
		t.Fatalf("%d %v", status, err)
	}
	if services, _ := urls(t, string(body)); len(services) != 1 || services[0] != emulatorIP {
		t.Errorf("a remote client was told %q", services)
	}
	l.call(t, "192.168.77.50", "C39:J:A:A", "0140010203040506070B")
	if _, err := l.a.RevokeRemote(client.ID); err != nil {
		t.Fatal(err)
	}
	active := map[string]bool{}
	for _, c := range l.a.Status().Cabinets {
		active[c.Client+c.LAN] = c.Active
	}
	if len(active) != 2 || active[client.ID] || !active["192.168.77.50"] {
		t.Fatalf("after revoking: %v", active)
	}
}
