package manage

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/StillJC/e-AmuseLink/internal/app"
	"github.com/StillJC/e-AmuseLink/internal/config"
)

// An ordinary installation: the page opens without signing in.

func TestPageOpensWithoutSigningIn(t *testing.T) {
	e := newEnv(t, true)
	if link := e.s.PrintLink(); link != e.base || !strings.Contains(e.console.String(), "Management page: "+e.base+"\n") {
		t.Errorf("link %q, console %q", link, e.console)
	}
	for _, path := range []string{"/", "/config", "/database", "/cabinets", "/remote", "/logs", "/about", "/games", "/players",
		"/rankings", "/stats", "/shutdown", "/api/status", "/api/cabinets", "/api/logs", "/api/gameplay"} {
		resp, body := e.do("GET", path, nil, nil)
		if resp.StatusCode != http.StatusOK || strings.Contains(body, "Sign out") || strings.Contains(body, "Sign in") || resp.Header.Get("Set-Cookie") != "" {
			t.Errorf("GET %s: %d, cookie %q", path, resp.StatusCode, resp.Header.Get("Set-Cookie"))
		}
	}
	// An old bookmark or access link.
	if resp, _ := e.do("GET", "/login", nil, nil); resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
		t.Errorf("/login: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	// The page still works however long it was left open, and in several browsers.
	a, b := e.signIn(), e.signIn()
	e.clock.advance(48 * time.Hour)
	if page := a.postAndFollow("/service/stop", nil); !strings.Contains(page, "The game service is stopped") {
		t.Errorf("stop:\n%s", page)
	}
	if page := b.postAndFollow("/service/start", nil); !strings.Contains(page, "The game service is running") || e.state() != app.Running {
		t.Errorf("start:\n%s", page)
	}
}

// Nothing another site's page can make a browser send changes anything or shows it anything.
func TestOtherSitesCannotUseTheOpenPage(t *testing.T) {
	e := newEnv(t, true)
	c := e.signIn()
	refused := func(what string, resp *http.Response, want int) {
		t.Helper()
		if resp.StatusCode != want || e.state() != app.Running {
			t.Errorf("%s: %d, %s", what, resp.StatusCode, e.state())
		}
		for k := range resp.Header {
			if strings.HasPrefix(k, "Access-Control-") {
				t.Errorf("%s: %s", what, k)
			}
		}
	}
	for _, origin := range []string{"", "null", "http://evil.example", "http://127.0.0.1:1", "http://localhost:" + e.s.port} {
		resp, _ := c.post("/service/stop", nil, "Origin", origin)
		refused("POST from "+origin, resp, http.StatusForbidden)
	}
	resp, _ := c.post("/service/stop", nil, "Host", "evil.example:"+e.s.port, "Origin", "http://evil.example:"+e.s.port)
	refused("POST by DNS rebinding", resp, http.StatusMisdirectedRequest)
	resp, _ = e.do("GET", "/api/status", nil, map[string]string{"Host": "evil.example:" + e.s.port})
	refused("GET by DNS rebinding", resp, http.StatusMisdirectedRequest)

	for _, site := range []string{"cross-site", "same-site"} {
		for _, x := range [][2]string{{"no-cors", "image"}, {"cors", "empty"}, {"navigate", "iframe"}, {"no-cors", "script"}} {
			for _, path := range []string{"/", "/stats", "/api/status"} {
				resp, _ := e.do("GET", path, nil, map[string]string{"Sec-Fetch-Site": site, "Sec-Fetch-Mode": x[0], "Sec-Fetch-Dest": x[1]})
				refused(fmt.Sprint(site, x, path), resp, http.StatusForbidden)
			}
		}
		resp, _ := c.post("/service/stop", nil, "Sec-Fetch-Site", site, "Sec-Fetch-Mode", "navigate", "Sec-Fetch-Dest", "document")
		refused(site+" form", resp, http.StatusForbidden)
		// A link leads here.
		if resp, _ := e.do("GET", "/", nil, map[string]string{"Sec-Fetch-Site": site, "Sec-Fetch-Mode": "navigate",
			"Sec-Fetch-Dest": "document"}); resp.StatusCode != http.StatusOK {
			t.Errorf("%s link: %d", site, resp.StatusCode)
		}
	}

	// A form without the token, or with one from before e-AmuseLink was restarted: nothing is done, and the page says
	// so and works again.
	for path, back := range map[string]string{"/service/stop": "/", "/config": "/config", "/database/backup": "/database",
		"/remote/authorize": "/remote", "/shutdown": "/shutdown"} {
		for _, token := range []string{"", "old"} {
			resp, _ := c.post(path, url.Values{"csrf": {token}, "confirm": {"shutdown"}, "name": {"x"}, "days": {"1"}})
			refused(path, resp, http.StatusSeeOther)
			if resp.Header.Get("Location") != back {
				t.Errorf("%s: sent to %s", path, resp.Header.Get("Location"))
			}
			if _, page := c.get(back); !strings.Contains(page, "Nothing was done") {
				t.Errorf("%s: not told", path)
			}
		}
	}
	if b, _ := e.a.Backups(); len(b) != 0 || e.shutdowns.Load() != 0 {
		t.Error("an action ran without the token")
	}
	if clients, _ := e.a.RemoteClients(); len(clients) != 0 {
		t.Error("a credential was issued without the token")
	}
}

// With remote connections enabled the page keeps its sign-in, unless the configuration says otherwise.
func TestRemoteConnectionsKeepSignIn(t *testing.T) {
	remote := fmt.Sprintf("\nremote:\n  enabled: true\n  host: \"127.0.0.1\"\n  port: %d\n  names: [\"localhost\"]\n", freePort(t))
	e := newEnvWith(t, false, remote)
	if resp, _ := e.do("GET", "/", nil, nil); resp.Header.Get("Location") != "/login" {
		t.Errorf("opened without signing in: %d", resp.StatusCode)
	}
	if link := e.s.PrintLink(); !strings.Contains(link, "/login#") {
		t.Error("no access link")
	}
	if _, page := e.signIn().get("/"); !strings.Contains(page, "Sign out") {
		t.Error("no sign-out")
	}
}

// Whether the page asks for signing in is decided when e-AmuseLink starts. A configuration that needs it otherwise is
// not used until then: the running game service keeps what it has, and nothing starts with the other's page.
func TestSignInChangeNeedsAFullRestart(t *testing.T) {
	remotePort := freePort(t)
	remote := fmt.Sprintf("\nremote:\n  enabled: true\n  host: \"127.0.0.1\"\n  port: %d\n  names: [\"localhost\"]\n", remotePort)
	with := func(line string) func(string) string {
		return func(s string) string { return strings.Replace(s, "management:\n", "management:\n  "+line+"\n", 1) }
	}
	for _, x := range []struct {
		name          string
		before, after func(string) string
		signIn        bool // before
	}{
		{"remote enabled", func(s string) string { return s }, func(s string) string { return s + remote }, false},
		{"remote disabled", func(s string) string { return s + remote }, func(s string) string { return s }, true},
		{"sign_in added", func(s string) string { return s }, with("sign_in: true"), false},
		{"sign_in turned off beside remote", func(s string) string { return s + remote },
			func(s string) string { return with("sign_in: false")(s + remote) }, true},
	} {
		t.Run(x.name, func(t *testing.T) {
			e := newEnv(t, false)
			path := filepath.Join(e.dir, "config.yml")
			stock := string(mustRead(t, path))
			write := func(s string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			mode := func(want bool) {
				t.Helper()
				resp, _ := e.do("GET", "/", nil, nil)
				if asks := resp.Header.Get("Location") == "/login"; asks != want {
					t.Fatalf("asks for signing in: %v", asks)
				}
			}
			write(x.before(stock))
			e.restart()
			mode(x.signIn)
			c := e.signIn()
			c.post("/service/start", nil)
			if e.state() != app.Running {
				t.Fatal("not running")
			}
			before := e.a.Status()

			write(x.after(stock))
			if _, body := c.get("/api/status"); !strings.Contains(body, "Shut e-AmuseLink down and start it again") ||
				strings.Contains(body, "Restart the game service to use the new settings") {
				t.Errorf("status: %s", body)
			}
			// Restart is refused before anything is stopped.
			page := c.postAndFollow("/service/restart", nil)
			if now := e.a.Status(); !strings.Contains(page, "Nothing was restarted") || now.State != app.Running ||
				!now.StartedAt.Equal(before.StartedAt) || now.Remote.Address != before.Remote.Address {
				t.Fatalf("restarted: %s, remote %q", now.State, now.Remote.Address)
			}
			mode(x.signIn)
			// Stopping works; starting, from the page or not, does not.
			c.post("/service/stop", nil)
			page = c.postAndFollow("/service/start", nil)
			if !strings.Contains(page, "did not start") || !strings.Contains(page, "Shut e-AmuseLink down and start it again") || e.state() != app.Stopped {
				t.Fatalf("started: %s", e.state())
			}
			if err := e.a.Start(ctx); err == nil {
				t.Fatal("started")
			}
			if conn, err := net.DialTimeout("tcp4", fmt.Sprintf("127.0.0.1:%d", remotePort), time.Second); err == nil {
				conn.Close()
				t.Fatal("remote connections accepted")
			}
			mode(x.signIn)
			// Put back, it starts again as it was.
			write(x.before(stock))
			if c.post("/service/start", nil); e.state() != app.Running {
				t.Fatal("does not start with the old configuration")
			}

			// The full restart uses it.
			write(x.after(stock))
			e.restart()
			mode(!x.signIn)
			c = e.signIn()
			c.post("/service/start", nil)
			if s := e.a.Status(); s.State != app.Running || (s.Remote.Address != "") != strings.Contains(x.after(stock), "\nremote:") {
				t.Fatalf("after the full restart: %s, remote %q", s.State, s.Remote.Address)
			}
			if _, body := c.get("/api/status"); strings.Contains(body, "start it again") {
				t.Errorf("still warns: %s", body)
			}
		})
	}
}

// Other changes, remote connections included when the page's sign-in stays as it is, need only the game service.
func TestOtherChangesNeedNoFullRestart(t *testing.T) {
	e := newEnv(t, false)
	path := filepath.Join(e.dir, "config.yml")
	text := strings.Replace(string(mustRead(t, path)), "management:\n", "management:\n  sign_in: false\n", 1)
	os.WriteFile(path, []byte(text), 0o600)
	c := e.signIn()
	c.post("/service/start", nil)
	os.WriteFile(path, []byte(text+fmt.Sprintf("\nremote:\n  enabled: true\n  host: \"127.0.0.1\"\n  port: %d\n  names: [\"localhost\"]\n", freePort(t))), 0o600)
	if c.post("/service/restart", nil); e.state() != app.Running || e.a.Status().Remote.Address == "" {
		t.Fatalf("%s, remote %q", e.state(), e.a.Status().Remote.Address)
	}
}

// The Configuration page offers this computer's addresses, saves one, and says what to know about it.
func TestConfigurationPageOffersLANAddresses(t *testing.T) {
	e := newEnv(t, false)
	c := e.signIn()
	form := func(host, other string) url.Values {
		_, page := c.get("/config")
		digest := regexp.MustCompile(`name="digest" value="([0-9a-f]{64})"`).FindStringSubmatch(page)
		return url.Values{"digest": {digest[1]}, "host": {host}, "host_other": {other}, "port": {fmt.Sprint(e.gamePort)},
			"services_host": {config.EmulatorServicesHost}, "keepalive": {config.EmulatorKeepalive},
			"shop_server": {config.EmulatorServicesHost}, "management_port": {e.s.port}}
	}
	_, page := c.get("/config")
	if !strings.Contains(page, `<option value="127.0.0.1" selected>`) {
		t.Fatalf("no address chosen:\n%s", page)
	}
	for _, a := range app.LANAddresses() {
		if !strings.Contains(page, `<option value="`+a.Address+`" >`) {
			t.Errorf("%s not offered", a.Address)
		}
	}

	path := filepath.Join(e.dir, "config.yml")
	before := mustRead(t, path)
	page = c.postAndFollow("/config", form("127.0.0.1", "192.168.253.254"))
	for _, want := range []string{"Saved server.host.", "192.168.253.254 is not an address of this computer now", "port 80",
		`<option value="192.168.253.254" selected>`, fmt.Sprintf("Now <code>192.168.253.254:%d</code>", e.gamePort)} {
		if !strings.Contains(page, want) {
			t.Errorf("lacks %q", want)
		}
	}
	// The emulator's addresses stay in the file: they are used again on 127.0.0.1.
	if after := mustRead(t, path); !bytes.Equal(after, bytes.Replace(before, []byte(`host: "127.0.0.1"`), []byte(`host: "192.168.253.254"`), 1)) {
		t.Fatalf("config.yml:\n%s", after)
	}
	_, status := c.get("/api/status")
	if want := fmt.Sprintf("192.168.253.254:%d (local network), 127.0.0.1:%d (this computer) (when started)", e.gamePort, e.gamePort); !strings.Contains(status, want) {
		t.Errorf("status %s", status)
	}
	if page := c.postAndFollow("/service/start", nil); !strings.Contains(page, "192.168.253.254 is not an address of this computer.") {
		t.Errorf("start:\n%s", page)
	}
	c.postAndFollow("/config", form("127.0.0.1", ""))
	if !bytes.Equal(mustRead(t, path), before) {
		t.Error("choosing 127.0.0.1 again did not give the original file")
	}
	if c.postAndFollow("/service/start", nil); e.state() != app.Running {
		t.Error("not running")
	}
}

func TestLANCabinetIsShownAsSuch(t *testing.T) {
	e := newEnv(t, false)
	var b bytes.Buffer
	v := cabinetView{Cabinet: app.Cabinet{Model: "D39:J:A:A", LAN: "192.168.1.50"}, Masked: "x"}
	if err := e.s.fragments.ExecuteTemplate(&b, "cabinet", v); err != nil {
		t.Fatal(err)
	}
	if s := b.String(); !strings.Contains(s, "LAN <span") || !strings.Contains(s, "192.168.1.50") || strings.Contains(s, "Local") || strings.Contains(s, "Remote") {
		t.Fatal(s)
	}
}

// The whole program on a real address of this computer: the games answer there and the management page does not. Only
// on Linux: elsewhere a program listening on the network can make the system's firewall ask the person at the computer.
func TestRealLANAddress(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux only")
	}
	lan := app.LANAddresses()
	if len(lan) == 0 {
		t.Skip("no private address here")
	}
	e := newEnv(t, false)
	path := filepath.Join(e.dir, "config.yml")
	os.WriteFile(path, bytes.Replace(mustRead(t, path), []byte(`host: "127.0.0.1"`), []byte(`host: "`+lan[0].Address+`"`), 1), 0o600)
	if err := e.a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	c := e.signIn()

	game := net.JoinHostPort(lan[0].Address, fmt.Sprint(e.gamePort))
	resp, err := http.Post("http://"+game+"/", "text/xml", strings.NewReader(cabinetCall("D39:J:A:A", syntheticPCBID(1))))
	if err != nil {
		t.Fatal(err)
	}
	answer, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(answer), `url="http://`+game+`/"`) || strings.Contains(string(answer), "192.168.50.1") {
		t.Fatalf("%d %s", resp.StatusCode, answer)
	}
	e.callFrom("D39:J:A:A", syntheticPCBID(1))
	part := c.expect("LAN and local", "2", "0", "1")
	if strings.Count(part, "LAN <span") != 1 || strings.Count(part, "<td>Local</td>") != 1 || !strings.Contains(part, "<code>"+lan[0].Address+"</code>") {
		t.Fatalf("cabinets:\n%s", part)
	}

	// The management page is not there, on its own port or on the game service's.
	if conn, err := net.DialTimeout("tcp4", net.JoinHostPort(lan[0].Address, e.s.port), 2*time.Second); err == nil {
		conn.Close()
		t.Error("the management port answers on the LAN address")
	}
	for _, p := range []string{"/", "/config", "/api/status"} {
		resp, err := http.Get("http://" + game + p)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK || bytes.Contains(b, []byte("e-AmuseLink")) {
			t.Errorf("GET %s on the LAN: %d", p, resp.StatusCode)
		}
	}
}
