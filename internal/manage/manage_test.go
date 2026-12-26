package manage

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/StillJC/e-AmuseLink/internal/app"
	"github.com/StillJC/e-AmuseLink/internal/config"
	"github.com/StillJC/e-AmuseLink/internal/database"
)

var ctx = context.Background()

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// env is an e-AmuseLink instance with a new data folder and database, and its management server.
type env struct {
	t         *testing.T
	dir       string
	a         *app.App
	s         *Server
	base      string // http://127.0.0.1:port
	gamePort  int
	console   *syncBuffer
	clock     *clock
	shutdowns atomic.Int32
}

func newEnv(t *testing.T, start bool) *env {
	t.Helper()
	return newEnvWith(t, start, "")
}

const withSignIn = "with sign-in"

// newSignInEnv is newEnv with management.sign_in set.
func newSignInEnv(t *testing.T, start bool) *env {
	t.Helper()
	return newEnvWith(t, start, withSignIn)
}

// newEnvWith adds text to the end of the configuration.
func newEnvWith(t *testing.T, start bool, more string) *env {
	t.Helper()
	e := &env{t: t, dir: t.TempDir(), gamePort: freePort(t), console: &syncBuffer{}, clock: &clock{t: time.Now()}}
	manPort := freePort(t)
	text := strings.Replace(config.Default, "port: 8080", fmt.Sprintf("port: %d", e.gamePort), 1)
	text = strings.Replace(text, "port: 8081", fmt.Sprintf("port: %d", manPort), 1)
	if more == withSignIn {
		text, more = strings.Replace(text, "management:\n", "management:\n  sign_in: true\n", 1), ""
	}
	if err := os.WriteFile(filepath.Join(e.dir, "config.yml"), []byte(text+more), 0o600); err != nil {
		t.Fatal(err)
	}
	e.open()
	if start {
		if err := e.a.Start(ctx); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

// restart ends the application and starts it anew on the same data folder, without starting the game service.
func (e *env) restart() {
	e.t.Helper()
	if err := e.s.Shutdown(5 * time.Second); err != nil {
		e.t.Fatal(err)
	}
	if err := e.a.Close(ctx); err != nil {
		e.t.Fatal(err)
	}
	e.open()
}

// open opens the data folder and serves its management page.
func (e *env) open() {
	t := e.t
	t.Helper()
	schemas, err := database.LoadSchemas(os.DirFS(filepath.Join("..", "..")))
	if err != nil {
		t.Fatal(err)
	}
	e.a, err = app.Open(app.Options{DataDir: e.dir, Schemas: schemas, CreateDatabase: true, Now: e.clock.now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.a.Close(ctx) })

	e.s, err = New(Options{App: e.a, Console: e.console, Now: e.clock.now,
		Assets:   Assets{Logo: []byte("\x89PNG logo"), Icon: []byte("icon"), Notices: "notices text", License: "license text"},
		Shutdown: func() { e.shutdowns.Add(1) }})
	if err != nil {
		t.Fatal(err)
	}
	address, err := e.a.ManagementAddress()
	if err != nil {
		t.Fatal(err)
	}
	if err := e.s.Listen(address); err != nil {
		t.Fatal(err)
	}
	go e.s.Serve()
	t.Cleanup(func() { e.s.Shutdown(5 * time.Second) })
	e.base = "http://" + e.s.Address()
}

var noRedirects = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// do sends a request as a browser on the management page would, with the given headers on top.
func (e *env) do(method, path string, form url.Values, headers map[string]string) (*http.Response, string) {
	e.t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, e.base+path, body)
	if err != nil {
		e.t.Fatal(err)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if method == http.MethodPost {
		req.Header.Set("Origin", e.base)
	}
	for k, v := range headers {
		if k == "Host" {
			req.Host = v
			continue
		}
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	resp, err := noRedirects.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// client is a browser that has the page open, signed in when that is needed.
type client struct {
	e      *env
	cookie string
	csrf   string
}

func (e *env) code() string {
	link := e.s.AccessLink()
	return link[strings.Index(link, "#")+1:]
}

func (e *env) signIn() *client {
	e.t.Helper()
	if !e.s.signIn {
		c := &client{e: e}
		c.readToken()
		return c
	}
	resp, _ := e.do("POST", "/login", url.Values{"code": {e.code()}}, nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
		e.t.Fatalf("sign-in answered %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	var cookie string
	for _, c := range resp.Cookies() {
		if strings.HasPrefix(c.Name, "eamuselink_session_") {
			cookie = c.Name + "=" + c.Value
		}
	}
	c := &client{e: e, cookie: cookie}
	c.readToken()
	return c
}

func (c *client) readToken() {
	c.e.t.Helper()
	_, page := c.get("/")
	m := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(page)
	if m == nil {
		c.e.t.Fatalf("no CSRF token on the overview:\n%s", page)
	}
	c.csrf = m[1]
}

func (c *client) get(path string) (*http.Response, string) {
	c.e.t.Helper()
	return c.e.do("GET", path, nil, map[string]string{"Cookie": c.cookie})
}

// post sends a form with the session's CSRF token, unless the form has its own.
func (c *client) post(path string, form url.Values, headers ...string) (*http.Response, string) {
	c.e.t.Helper()
	if form == nil {
		form = url.Values{}
	}
	if _, ok := form["csrf"]; !ok {
		form.Set("csrf", c.csrf)
	}
	h := map[string]string{"Cookie": c.cookie}
	for i := 0; i+1 < len(headers); i += 2 {
		h[headers[i]] = headers[i+1]
	}
	return c.e.do("POST", path, form, h)
}

// postAndFollow posts and returns the page the browser is sent back to, with its messages.
func (c *client) postAndFollow(path string, form url.Values) string {
	c.e.t.Helper()
	resp, body := c.post(path, form)
	if resp.StatusCode != http.StatusSeeOther {
		return body
	}
	_, page := c.get(resp.Header.Get("Location"))
	return page
}

func (e *env) state() app.State { return e.a.Status().State }

func TestListenerAcceptsLoopbackOnly(t *testing.T) {
	e := newEnv(t, false)
	for _, address := range []string{"0.0.0.0:0", "192.168.1.10:0", "[::1]:0", "localhost:0", ":0", "127.0.0.2:0"} {
		s, _ := New(Options{App: e.a, Console: io.Discard, Shutdown: func() {}})
		if err := s.Listen(address); err == nil {
			s.ln.Close()
			t.Errorf("listened on %s", address)
		}
	}
	if !strings.HasPrefix(e.s.Address(), "127.0.0.1:") {
		t.Errorf("bound %s", e.s.Address())
	}
}

func TestPortInUseIsAnError(t *testing.T) {
	e := newEnv(t, false)
	s, _ := New(Options{App: e.a, Console: io.Discard, Shutdown: func() {}})
	err := s.Listen(e.s.Address())
	if err == nil || !strings.Contains(err.Error(), "management.port") {
		t.Fatalf("second listener on the same port: %v", err)
	}
}

// The game service does not serve the management pages, and the management listener does not serve the games.
func TestListenersAreSeparate(t *testing.T) {
	e := newEnv(t, true)
	c := e.signIn()
	game := fmt.Sprintf("http://127.0.0.1:%d", e.gamePort)
	for _, path := range []string{"/login", "/", "/api/status", "/static/app.js"} {
		resp, err := http.Get(game + path)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK || bytes.Contains(b, []byte("e-AmuseLink</title>")) {
			t.Errorf("game service answered GET %s with %d", path, resp.StatusCode)
		}
	}
	req, _ := http.NewRequest("POST", game+"/service/stop", strings.NewReader("csrf="+c.csrf))
	req.Header.Set("Cookie", c.cookie)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if resp, err := http.DefaultClient.Do(req); err == nil {
		resp.Body.Close()
	}
	if e.state() != app.Running {
		t.Fatal("a management action sent to the game service stopped it")
	}

	gameCall := `<?xml version="1.0"?><call model="C39:J:A:A:2004000000" srcid="0140010203040506070B"><services method="get"/></call>`
	for _, path := range []string{"/", "/services"} {
		resp, body := c.post(path, url.Values{"x": {gameCall}})
		if resp.StatusCode == http.StatusOK && strings.Contains(body, "<response") {
			t.Errorf("management listener answered a game call at %s", path)
		}
	}
	if n := e.a.Status().Requests; n != 0 {
		t.Errorf("game service counted %d requests", n)
	}
}

func TestAccessCodeIsSingleUseAndShortLived(t *testing.T) {
	e := newSignInEnv(t, false)
	code := e.code()
	if resp, _ := e.do("POST", "/login", url.Values{"code": {code}}, nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("first use: %d", resp.StatusCode)
	}
	if resp, _ := e.do("POST", "/login", url.Values{"code": {code}}, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("second use: %d", resp.StatusCode)
	}

	code = e.code()
	e.clock.advance(codeLifetime)
	if resp, _ := e.do("POST", "/login", url.Values{"code": {code}}, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expired code: %d", resp.StatusCode)
	}

	old := e.code()
	newer := e.code()
	if resp, _ := e.do("POST", "/login", url.Values{"code": {old}}, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("replaced code: %d", resp.StatusCode)
	}
	if resp, _ := e.do("POST", "/login", url.Values{"code": {newer}}, nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("newest code: %d", resp.StatusCode)
	}
	for _, wrong := range []string{"", "x", strings.Repeat("A", 43)} {
		e.code()
		if resp, _ := e.do("POST", "/login", url.Values{"code": {wrong}}, nil); resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("code %q: %d", wrong, resp.StatusCode)
		}
	}
}

func TestNewAccessLinkIsPrintedOnTheConsoleOnly(t *testing.T) {
	e := newSignInEnv(t, false)
	resp, _ := e.do("POST", "/login/link", url.Values{}, nil)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("%d", resp.StatusCode)
	}
	m := regexp.MustCompile(`/login#([A-Za-z0-9_-]{43})`).FindStringSubmatch(e.console.String())
	if m == nil {
		t.Fatalf("console: %q", e.console.String())
	}
	// At most one every 10 seconds.
	e.do("POST", "/login/link", url.Values{}, nil)
	if n := strings.Count(e.console.String(), "/login#"); n != 1 {
		t.Fatalf("%d links printed", n)
	}
	if resp, _ := e.do("POST", "/login", url.Values{"code": {m[1]}}, nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("printed code: %d", resp.StatusCode)
	}
	// Not from another site.
	resp, _ = e.do("POST", "/login/link", url.Values{}, map[string]string{"Origin": "http://evil.example"})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-site request: %d", resp.StatusCode)
	}
}

func TestSignInIsRequired(t *testing.T) {
	e := newSignInEnv(t, true)
	for _, path := range []string{"/", "/config", "/database", "/database/restore?name=x.db", "/cabinets", "/logs",
		"/about", "/about/license", "/shutdown"} {
		resp, _ := e.do("GET", path, nil, nil)
		if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login" {
			t.Errorf("GET %s: %d %s", path, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
	for _, path := range []string{"/api/status", "/api/logs", "/api/cabinets", "/api/gameplay"} {
		if resp, _ := e.do("GET", path, nil, nil); resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("GET %s: %d", path, resp.StatusCode)
		}
	}
	for _, cookie := range []string{"", "eamuselink_session_1=x", "eamuselink_session_" + strings.TrimPrefix(e.s.port, ":") + "=forged"} {
		for _, path := range []string{"/service/stop", "/shutdown", "/database/backup", "/config"} {
			resp, _ := e.do("POST", path, url.Values{"csrf": {"x"}, "confirm": {"shutdown"}}, map[string]string{"Cookie": cookie})
			if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login" {
				t.Errorf("POST %s with %q: %d", path, cookie, resp.StatusCode)
			}
		}
	}
	if e.state() != app.Running || e.shutdowns.Load() != 0 {
		t.Fatal("an action ran without a session")
	}
	if b, _ := e.a.Backups(); len(b) != 0 {
		t.Fatal("a backup was written without a session")
	}
}

func TestSessionEnds(t *testing.T) {
	e := newSignInEnv(t, false)

	c := e.signIn()
	if resp, _ := c.post("/logout", nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("sign out: %d", resp.StatusCode)
	}
	if resp, _ := c.get("/"); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("after sign-out: %d", resp.StatusCode)
	}

	c = e.signIn()
	e.clock.advance(sessionIdle - time.Second)
	if resp, _ := c.get("/"); resp.StatusCode != http.StatusOK {
		t.Fatalf("used within the idle time: %d", resp.StatusCode)
	}
	e.clock.advance(sessionIdle)
	if resp, _ := c.get("/"); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("idle too long: %d", resp.StatusCode)
	}

	c = e.signIn()
	for used := time.Duration(0); used < sessionLimit-time.Hour; used += time.Hour {
		e.clock.advance(time.Hour)
		if resp, _ := c.get("/api/status"); resp.StatusCode != http.StatusOK {
			t.Fatalf("in use after %v: %d", used, resp.StatusCode)
		}
	}
	e.clock.advance(time.Hour)
	if resp, _ := c.get("/api/status"); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("after %v: %d", sessionLimit, resp.StatusCode)
	}

	// Sessions beyond the limit end the least recently used.
	first := e.signIn()
	for range maxSessions {
		e.clock.advance(time.Second)
		e.signIn()
	}
	if resp, _ := first.get("/"); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("oldest of %d sessions: %d", maxSessions+1, resp.StatusCode)
	}
}

func TestActionsNeedTheCSRFToken(t *testing.T) {
	e := newSignInEnv(t, true)
	c := e.signIn()
	other := e.signIn()
	for _, token := range []string{"", "wrong", other.csrf} {
		resp, _ := c.post("/service/stop", url.Values{"csrf": {token}})
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("token %q: %d", token, resp.StatusCode)
		}
	}
	if e.state() != app.Running {
		t.Fatal("stopped without a valid token")
	}
	if resp, _ := c.post("/service/stop", nil); resp.StatusCode != http.StatusSeeOther || e.state() != app.Stopped {
		t.Fatalf("with the token: %d, %s", resp.StatusCode, e.state())
	}
}

func TestHostAndOriginChecks(t *testing.T) {
	e := newSignInEnv(t, true)
	c := e.signIn()
	port := e.s.port
	for _, host := range []string{"evil.example:" + port, "evil.example", "127.0.0.1", "127.0.0.1:1", "localhost",
		"192.168.1.10:" + port, "[::1]:" + port} {
		for _, path := range []string{"/login", "/static/app.js", "/api/status", "/api/cabinets"} {
			resp, _ := e.do("GET", path, nil, map[string]string{"Host": host, "Cookie": c.cookie})
			if resp.StatusCode != http.StatusMisdirectedRequest {
				t.Errorf("Host %q, %s: %d", host, path, resp.StatusCode)
			}
		}
		resp, _ := c.post("/service/stop", nil, "Host", host, "Origin", "http://"+host)
		if resp.StatusCode != http.StatusMisdirectedRequest {
			t.Errorf("POST with Host %q: %d", host, resp.StatusCode)
		}
	}
	// One origin: a page asked for by localhost is sent to 127.0.0.1; nothing else is done for localhost.
	resp, _ := e.do("GET", "/login?x=1", nil, map[string]string{"Host": "localhost:" + port})
	if resp.StatusCode != http.StatusTemporaryRedirect || resp.Header.Get("Location") != e.base+"/login?x=1" {
		t.Errorf("localhost: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp, _ := c.post("/service/stop", nil, "Host", "localhost:"+port, "Origin", "http://localhost:"+port); resp.StatusCode != http.StatusMisdirectedRequest || e.state() != app.Running {
		t.Errorf("POST for localhost: %d", resp.StatusCode)
	}

	for _, origin := range []string{"", "null", "http://evil.example", "http://evil.example:" + port, "https://127.0.0.1:" + port,
		"http://localhost:" + port, "http://127.0.0.1:" + port + "/x"} {
		resp, _ := c.post("/service/stop", nil, "Origin", origin)
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("Origin %q: %d", origin, resp.StatusCode)
		}
		resp, _ = e.do("POST", "/login", url.Values{"code": {e.code()}}, map[string]string{"Origin": origin})
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("sign-in with Origin %q: %d", origin, resp.StatusCode)
		}
	}
	if e.state() != app.Running {
		t.Fatal("stopped by a request from another origin")
	}
}

func TestSecurityHeaders(t *testing.T) {
	e := newSignInEnv(t, false)
	c := e.signIn()
	for _, path := range []string{"/", "/login", "/api/status", "/static/app.css", "/nowhere"} {
		resp, _ := c.e.do("GET", path, nil, map[string]string{"Cookie": c.cookie, "Origin": "http://evil.example"})
		h := resp.Header
		if !strings.Contains(h.Get("Content-Security-Policy"), "frame-ancestors 'none'") ||
			!strings.Contains(h.Get("Content-Security-Policy"), "script-src 'self'") ||
			h.Get("X-Frame-Options") != "DENY" || h.Get("X-Content-Type-Options") != "nosniff" ||
			h.Get("Referrer-Policy") != "same-origin" {
			t.Errorf("%s: headers %v", path, h)
		}
		for k := range h {
			if strings.HasPrefix(k, "Access-Control-") {
				t.Errorf("%s: %s", path, k)
			}
		}
	}
	resp, _ := e.do("POST", "/login", url.Values{"code": {e.code()}}, nil)
	set := resp.Header.Get("Set-Cookie")
	if !strings.Contains(set, "HttpOnly") || !strings.Contains(set, "SameSite=Strict") || !strings.Contains(set, "Path=/") {
		t.Fatalf("cookie %q", set)
	}
}

func TestNoGETChangesAnything(t *testing.T) {
	e := newSignInEnv(t, true)
	c := e.signIn()
	for _, path := range []string{"/service/stop", "/service/restart", "/database/backup", "/database/check", "/logout"} {
		if resp, _ := c.get(path); resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("GET %s: %d", path, resp.StatusCode)
		}
	}
	// These show a confirmation page.
	c.get("/shutdown")
	path, _ := e.a.Backup(ctx)
	c.get("/database/restore?name=" + url.QueryEscape(filepath.Base(path)))
	if e.state() != app.Running || e.shutdowns.Load() != 0 {
		t.Fatal("a GET changed something")
	}
	if b, _ := e.a.Backups(); len(b) != 1 {
		t.Fatal("a GET wrote a backup")
	}
	if resp, _ := c.get("/"); resp.StatusCode != http.StatusOK {
		t.Fatal("signed out by a GET")
	}
}

func TestStartAndStopKeepManagementRunning(t *testing.T) {
	e := newEnv(t, true)
	c := e.signIn()
	page := c.postAndFollow("/service/stop", nil)
	if e.state() != app.Stopped || !strings.Contains(page, "The game service is stopped") {
		t.Fatalf("stop: %s\n%s", e.state(), page)
	}
	if resp, body := c.get("/api/status"); resp.StatusCode != http.StatusOK || !strings.Contains(body, `"state":"stopped"`) {
		t.Fatalf("status while stopped: %d %s", resp.StatusCode, body)
	}
	page = c.postAndFollow("/service/start", nil)
	if e.state() != app.Running || !strings.Contains(page, "The game service is running") {
		t.Fatalf("start: %s\n%s", e.state(), page)
	}
	page = c.postAndFollow("/service/start", nil)
	if !strings.Contains(page, "did not start: already running") {
		t.Fatalf("second start:\n%s", page)
	}
	page = c.postAndFollow("/service/restart", nil)
	if e.state() != app.Running || !strings.Contains(page, "The game service is running") {
		t.Fatalf("restart: %s\n%s", e.state(), page)
	}
}

func TestOneOperationAtATime(t *testing.T) {
	e := newEnv(t, true)
	c := e.signIn()

	// An operation in progress, held: every other action is refused, not queued.
	held := make(chan struct{})
	release := make(chan struct{})
	go e.s.run("writing a backup", func() { close(held); <-release })
	<-held
	for _, path := range []string{"/service/stop", "/service/restart", "/database/backup", "/database/check", "/config"} {
		page := c.postAndFollow(path, url.Values{"port": {"1"}, "management_port": {"2"}})
		if !strings.Contains(page, "Another operation (writing a backup) is in progress") {
			t.Errorf("%s while busy:\n%s", path, page)
		}
	}
	if _, body := c.get("/api/status"); !strings.Contains(body, `"busy":"writing a backup"`) ||
		!strings.Contains(body, `"canStop":false`) {
		t.Errorf("status while busy: %s", body)
	}
	close(release)
	if e.state() != app.Running {
		t.Fatal("an action ran while another was in progress")
	}

	// Many at once: each either runs or is refused, and the service ends in a consistent state.
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.post([]string{"/service/stop", "/service/start", "/database/backup", "/service/restart"}[i%4], nil)
		}()
	}
	wg.Wait()
	if st := e.state(); st != app.Running && st != app.Stopped {
		t.Fatalf("state %s", st)
	}
	if resp, _ := c.get("/"); resp.StatusCode != http.StatusOK {
		t.Fatal("management page not answering")
	}
}

func TestConfigurationPage(t *testing.T) {
	e := newEnv(t, true)
	c := e.signIn()
	path := filepath.Join(e.dir, "config.yml")
	before, _ := os.ReadFile(path)

	_, page := c.get("/config")
	digest := regexp.MustCompile(`name="digest" value="([0-9a-f]{64})"`).FindStringSubmatch(page)
	if digest == nil {
		t.Fatalf("no digest:\n%s", page)
	}
	form := func(edits ...string) url.Values {
		v := url.Values{"digest": {digest[1]}, "host": {"127.0.0.1"}, "port": {fmt.Sprint(e.gamePort)}, "services_host": {"192.168.50.1"},
			"keepalive": {"pa=192.168.0.1&ga=133.221.3.1&ping=ping://10.2.1.10"}, "shop_server": {"192.168.50.1"},
			"management_port": {e.s.port}}
		for i := 0; i+1 < len(edits); i += 2 {
			v.Set(edits[i], edits[i+1])
		}
		return v
	}

	// Invalid values: shown again with the reason, nothing written.
	for _, bad := range [][]string{
		{"port", "70000"}, {"port", "x"}, {"management_port", fmt.Sprint(e.gamePort)}, {"services_host", ""},
		{"services_host", "http://example/"}, {"keepalive", "a\x01b"}, {"host", ""}, {"host", "0.0.0.0"},
		{"host", "203.0.113.5"}, {"host", "::1"}, {"host_other", "0.0.0.0"},
		{"lan_services_host", "http://x/"}, {"host", "::ffff:127.0.0.1"}, {"host", "127.0.0.0"}, {"host", "localhost"},
	} {
		resp, body := c.post("/config", form(bad...))
		if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "Nothing was saved") {
			t.Errorf("%v: %d\n%s", bad, resp.StatusCode, body)
		}
		if after, _ := os.ReadFile(path); !bytes.Equal(after, before) {
			t.Fatalf("%v changed config.yml", bad)
		}
	}

	// A valid change: only that value is rewritten.
	newPort := freePort(t)
	page = c.postAndFollow("/config", form("port", fmt.Sprint(newPort)))
	if !strings.Contains(page, "Saved server.port.") || !strings.Contains(page, "Restart the game service") {
		t.Fatalf("save:\n%s", page)
	}
	after, _ := os.ReadFile(path)
	want := bytes.Replace(before, []byte(fmt.Sprintf("port: %d #", e.gamePort)), []byte(fmt.Sprintf("port: %d #", newPort)), 1)
	if !bytes.Equal(after, want) {
		t.Fatalf("config.yml:\n%s", after)
	}
	if _, body := c.get("/api/status"); !strings.Contains(body, "config.yml has changed since the game service started") {
		t.Errorf("no restart warning: %s", body)
	}
	c.post("/service/restart", nil)
	if a := e.a.Status().Address; a != fmt.Sprintf("127.0.0.1:%d", newPort) {
		t.Fatalf("restarted on %s", a)
	}

	// Another loopback address, where the system answers on it (Windows and Linux; not macOS without an lo0 alias).
	if ln, err := net.Listen("tcp4", "127.0.0.2:0"); err == nil {
		ln.Close()
		_, page := c.get("/config")
		digest = regexp.MustCompile(`name="digest" value="([0-9a-f]{64})"`).FindStringSubmatch(page)
		page = c.postAndFollow("/config", form("host", "127.0.0.2", "port", fmt.Sprint(newPort)))
		if !strings.Contains(page, "Saved server.host.") {
			t.Fatalf("save host:\n%s", page)
		}
		if now, _ := os.ReadFile(path); !bytes.Equal(now, bytes.Replace(after, []byte(`host: "127.0.0.1"`), []byte(`host: "127.0.0.2"`), 1)) {
			t.Fatalf("config.yml:\n%s", now)
		}
		c.post("/service/restart", nil)
		if a := e.a.Status().Address; a != fmt.Sprintf("127.0.0.2:%d", newPort) {
			t.Fatalf("restarted on %s", a)
		}
		after, _ = os.ReadFile(path)
	} else {
		t.Logf("127.0.0.2 not available here: %v", err)
	}

	// The page was loaded before the file changed: nothing is saved over the change.
	os.WriteFile(path, append(after, []byte("# edited by hand\n")...), 0o600)
	resp, body := c.post("/config", form("port", fmt.Sprint(e.gamePort)))
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "changed outside the management page") {
		t.Fatalf("stale form: %d\n%s", resp.StatusCode, body)
	}
	if now, _ := os.ReadFile(path); !bytes.HasSuffix(now, []byte("# edited by hand\n")) {
		t.Fatal("a change made by hand was overwritten")
	}
}

func TestBackupAndCheck(t *testing.T) {
	e := newEnv(t, true)
	c := e.signIn()
	page := c.postAndFollow("/database/backup", nil)
	if !strings.Contains(page, "Backup written and verified: server-") {
		t.Fatalf("backup:\n%s", page)
	}
	if b, _ := e.a.Backups(); len(b) != 1 || !strings.Contains(page, b[0].Name) {
		t.Fatalf("backups %v", b)
	}
	page = c.postAndFollow("/database/check", nil)
	if !strings.Contains(page, "The check did not run: stop the game service first") {
		t.Fatalf("check while running:\n%s", page)
	}
	c.post("/service/stop", nil)
	page = c.postAndFollow("/database/check", nil)
	if !strings.Contains(page, "Integrity ok. Schema: current, version 4.") {
		t.Fatalf("check:\n%s", page)
	}
	// Backups can be made while stopped too.
	if page := c.postAndFollow("/database/backup", nil); !strings.Contains(page, "Backup written and verified") {
		t.Fatalf("backup while stopped:\n%s", page)
	}
}

func TestRestore(t *testing.T) {
	e := newEnv(t, true)
	c := e.signIn()
	backup, err := e.a.Backup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Base(backup)
	// As the confirmation page does: with the fingerprint of the file it showed, if it showed one.
	restore := func(n, confirm string) string {
		return c.postAndFollow("/database/restore", url.Values{"name": {n}, "confirm": {confirm},
			"fingerprint": {c.fingerprint(n)}})
	}

	if page := restore(name, "replace"); !strings.Contains(page, "Nothing was restored: stop the game service first") {
		t.Fatalf("while running:\n%s", page)
	}
	_, page := c.get("/database/restore?name=" + url.QueryEscape(name))
	if !strings.Contains(page, "The game service is running. Stop it first") || strings.Contains(page, `value="replace"`) {
		t.Fatalf("restore page while running:\n%s", page)
	}
	c.post("/service/stop", nil)

	if page := restore(name, ""); !strings.Contains(page, "tick the box to confirm") {
		t.Fatalf("unconfirmed:\n%s", page)
	}

	// Only files Backups lists: no paths, no other files, no links.
	backups := filepath.Join(e.dir, "backups")
	os.WriteFile(filepath.Join(backups, "notes.db"), []byte("not a database"), 0o600)
	os.WriteFile(filepath.Join(e.dir, "outside.db"), mustRead(t, backup), 0o600)
	os.Mkdir(filepath.Join(backups, "dir.db"), 0o700)
	links := os.Symlink(backup, filepath.Join(backups, "link.db")) == nil
	for _, bad := range []string{"../outside.db", `..\outside.db`, filepath.Join(e.dir, "outside.db"), "../config.yml",
		"notes.db", "dir.db", "link.db", "missing.db", "", "server.db", "/etc/passwd", name + "/", " " + name} {
		if page := restore(bad, "replace"); !strings.Contains(page, "Nothing was restored: that backup is not in the backups folder") {
			t.Errorf("%q:\n%s", bad, page)
		}
		if resp, _ := c.get("/database/restore?name=" + url.QueryEscape(bad)); resp.Header.Get("Location") != "/database" {
			t.Errorf("restore page for %q: %d", bad, resp.StatusCode)
		}
	}
	if !links {
		t.Log("symbolic links cannot be made here; not tested")
	}
	_, page = c.get("/database")
	for _, hidden := range []string{"notes.db", "dir.db", "link.db"} {
		if strings.Contains(page, hidden) {
			t.Errorf("listed %s", hidden)
		}
	}
	if e.a.InterruptedRestores() != nil {
		t.Fatal("a refused restore left a marker")
	}

	page = restore(name, "replace")
	if !strings.Contains(page, "Restored "+name+". The database it replaced is kept in") {
		t.Fatalf("restore:\n%s", page)
	}
	kept, _ := filepath.Glob(filepath.Join(backups, "replaced-*", "server.db"))
	if len(kept) != 1 {
		t.Fatalf("replaced database kept: %v", kept)
	}
	if page := c.postAndFollow("/service/start", nil); !strings.Contains(page, "The game service is running") {
		t.Fatalf("start after restore:\n%s", page)
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestCabinetsAreShownMasked(t *testing.T) {
	e := newEnv(t, true)
	c := e.signIn()
	const pcbid = "0140010203040506070B"
	call := `<?xml version="1.0"?><call model="C39:J:A:A:2004000000" srcid="` + pcbid + `"><services method="get"/></call>`
	resp, err := http.Post(fmt.Sprintf("http://127.0.0.1:%d/", e.gamePort), "text/xml", strings.NewReader(call))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	_, page := c.get("/cabinets")
	for _, want := range []string{"GuitarFreaks 9th Mix", "C39:J:A:A", "0140…070B", "services.get", "Local", "It is not a connection"} {
		if !strings.Contains(page, want) {
			t.Errorf("lacks %q", want)
		}
	}
	if strings.Contains(page, pcbid) {
		t.Error("shows the whole PCBID")
	}
	if _, body := c.get("/api/status"); !strings.Contains(body, `"cabinets":"1"`) || strings.Contains(body, pcbid) {
		t.Errorf("status: %s", body)
	}
	for model, want := range map[string]string{"C08:J:B:A": "GuitarFreaks 8th Mix Power-Up Version",
		"C07:J:A:A": "DrumMania 7th Mix", "D40:J:A:A": "DrumMania 10th Mix"} {
		if got := gameOfModel(model); got == nil || got.Title != want {
			t.Errorf("%s: %+v", model, got)
		}
	}
	for _, model := range []string{"Z99:J:A:A", "C08:J:C:A", "unrecognized model", "", "D39", "D39:J:A:A:x"} {
		if got := gameOfModel(model); got != nil {
			t.Errorf("%q: %s", model, got.Title)
		}
	}
}

// Access codes, session IDs and CSRF tokens never reach the log, the log page or the log file.
func TestLogsHoldNoCredentials(t *testing.T) {
	e := newSignInEnv(t, true)
	printed := e.s.PrintAccessLink()
	code := printed[strings.Index(printed, "#")+1:]
	resp, _ := e.do("POST", "/login", url.Values{"code": {code}}, nil)
	var session string
	for _, ck := range resp.Cookies() {
		session = ck.Value
	}
	c := &client{e: e, cookie: e.s.cookieName() + "=" + session}
	_, page := c.get("/")
	c.csrf = regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(page)[1]
	c.post("/database/backup", nil)
	c.post("/service/restart", nil)
	e.do("POST", "/login", url.Values{"code": {code}}, nil) // refused, logged
	c.post("/service/stop", url.Values{"csrf": {"wrong-token"}})

	_, logPage := c.get("/logs")
	// The page's own forms carry the session's CSRF token; what it shows of the log must not.
	logPage = logPage[strings.Index(logPage, `<pre class="log`):]
	_, logJSON := c.get("/api/logs")
	e.a.Close(ctx)
	logFile, err := os.ReadFile(filepath.Join(e.dir, "logs", "e-AmuseLink.log"))
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"log page": logPage, "log JSON": logJSON, "log file": string(logFile),
		"recent lines": strings.Join(e.a.RecentLogs(), "\n")} {
		for _, secret := range []string{code, session, c.csrf, "wrong-token"} {
			if strings.Contains(text, secret) {
				t.Errorf("%s contains a credential", name)
			}
		}
		for _, want := range []string{"management page: signed in", "sign-in refused", "backup requested"} {
			if !strings.Contains(text, want) && name != "log page" && name != "log JSON" {
				t.Errorf("%s lacks %q", name, want)
			}
		}
	}
	if !strings.Contains(e.console.String(), code) {
		t.Error("the access link was not printed on the console")
	}
}

func TestLogPageFilters(t *testing.T) {
	e := newEnv(t, true)
	t.Cleanup(e.a.RedirectProcessLogs()) // as main does: the services log through the process-wide loggers
	c := e.signIn()
	http.Post(fmt.Sprintf("http://127.0.0.1:%d/", e.gamePort), "text/xml", strings.NewReader("not xml"))
	_, body := c.get("/api/logs?level=problems")
	if !strings.Contains(body, "WARN rejected request") || strings.Contains(body, "game service listening") {
		t.Fatalf("problems: %s", body)
	}
	_, body = c.get("/api/logs?q=LISTENING")
	if !strings.Contains(body, "game service listening") || strings.Contains(body, "rejected") {
		t.Fatalf("search: %s", body)
	}
	_, page := c.get("/logs?q=" + url.QueryEscape("<script>"))
	if strings.Contains(page, "<script>") && !strings.Contains(page, "&lt;script&gt;") {
		t.Fatal("query not escaped")
	}
	// The services' JSON lines are shown as plain lines.
	if got := readable(`{"time":"2026-12-17T16:38:34.0692611-05:00","level":"INFO","prefix":"-","file":"manager.go","line":"333","message":"services.get from C08:J:B:A"}`); got != "2026/12/17 16:38:34 INFO services.get from C08:J:B:A" {
		t.Fatalf("readable: %q", got)
	}
}

func TestEmbeddedAssets(t *testing.T) {
	e := newEnv(t, false)
	for path, typ := range map[string]string{
		"/static/app.css":  "text/css; charset=utf-8",
		"/static/app.js":   "text/javascript; charset=utf-8",
		"/static/logo.png": "image/png",
		"/static/icon.ico": "image/x-icon",
		"/favicon.ico":     "image/x-icon",
	} {
		resp, body := e.do("GET", path, nil, nil)
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != typ || body == "" {
			t.Errorf("%s: %d %q", path, resp.StatusCode, resp.Header.Get("Content-Type"))
		}
	}
	for _, path := range []string{"/static/", "/static/../manage.go", "/static/x.css", "/static/layout.html", "/static/%2e%2e/layout.html"} {
		if resp, _ := e.do("GET", path, nil, nil); resp.StatusCode == http.StatusOK {
			t.Errorf("%s served", path)
		}
	}
	c := e.signIn()
	for _, path := range []string{"/", "/config", "/database", "/cabinets", "/logs", "/about", "/about/notices",
		"/about/license", "/shutdown"} {
		resp, page := c.get(path)
		if resp.StatusCode != http.StatusOK || !strings.Contains(page, `href="/static/app.css"`) {
			t.Errorf("%s: %d", path, resp.StatusCode)
		}
		if strings.Contains(page, "<script>") || strings.Contains(page, " style=") || strings.Contains(page, "http://") &&
			strings.Contains(page, "<script src=\"http") {
			t.Errorf("%s has inline or remote script or style", path)
		}
	}
	_, about := c.get("/about")
	for _, want := range []string{"<dt>Version</dt>", "<dt>License</dt>", "AGPL-3.0-only", "/about/license", "<dt>Source</dt>",
		">" + repositoryURL + "<", "<dt>Based on</dt>", "eamold", "987123879113", "<dt>Third-party software</dt>", "/about/notices",
		"<dt>Community</dt>", discordURL, "not affiliated with or endorsed by Konami"} {
		if !strings.Contains(about, want) {
			t.Errorf("About lacks %q", want)
		}
	}
	for _, gone := range []string{"Corresponding Source", "If you run a modified", "<dt>Project</dt>"} {
		if strings.Contains(about, gone) {
			t.Errorf("About still has %q", gone)
		}
	}
	if _, notices := c.get("/about/notices"); !strings.Contains(notices, "notices text") {
		t.Error("notices not shown")
	}
}

func TestShutdownFromThePage(t *testing.T) {
	e := newSignInEnv(t, true)
	c := e.signIn()
	if resp, _ := c.post("/shutdown", nil); resp.Header.Get("Location") != "/shutdown" || e.shutdowns.Load() != 0 {
		t.Fatal("shut down without confirmation")
	}
	resp, body := c.post("/shutdown", url.Values{"confirm": {"shutdown"}})
	// The page says what is done (the game service is stopped) and what is not yet (the data folder).
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "The game service is stopped, and e-AmuseLink is closing") ||
		e.shutdowns.Load() != 1 || e.state() != app.Stopped {
		t.Fatalf("%d %d %s\n%s", resp.StatusCode, e.shutdowns.Load(), e.state(), body)
	}
	if resp, _ := c.get("/"); resp.StatusCode != http.StatusSeeOther {
		t.Fatal("session still valid after shutdown")
	}
	// Nothing starts once shutdown has begun, even from a new session.
	c = e.signIn()
	if page := c.postAndFollow("/service/start", nil); !strings.Contains(page, closingMessage) || e.state() != app.Stopped {
		t.Fatalf("start after shutdown began: %s\n%s", e.state(), page)
	}
	if _, body := c.get("/api/status"); !strings.Contains(body, `"canStart":false`) || !strings.Contains(body, "shutting down") {
		t.Errorf("status after shutdown began: %s", body)
	}
}

// heldRequest is a game request in progress: its body is sent only in part until finish is called.
type heldRequest struct {
	conn net.Conn
	body string
}

const servicesGet = `<?xml version="1.0"?><call model="C39:J:A:A:2004000000" srcid="0140010203040506070B"><services method="get"/></call>`

func (e *env) holdRequest() *heldRequest {
	e.t.Helper()
	conn, err := net.Dial("tcp4", fmt.Sprintf("127.0.0.1:%d", e.gamePort))
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { conn.Close() })
	fmt.Fprintf(conn, "POST / HTTP/1.1\r\nHost: 127.0.0.1\r\nContent-Type: text/xml\r\nContent-Length: %d\r\n"+
		"Connection: close\r\n\r\n%s", len(servicesGet), servicesGet[:10])
	time.Sleep(200 * time.Millisecond) // for the server to read the header: the connection is then in use
	return &heldRequest{conn: conn, body: servicesGet[10:]}
}

func (h *heldRequest) finish(t *testing.T) int {
	t.Helper()
	io.WriteString(h.conn, h.body)
	resp, err := http.ReadResponse(bufio.NewReader(h.conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func shortStop(t *testing.T, d time.Duration) {
	old := stopTime
	stopTime = d
	t.Cleanup(func() { stopTime = old })
}

// S1's Stop leaves the database open for requests still in progress when its wait ends, and can be called again;
// the page offers that, and says why.
func TestStopCanBeRetried(t *testing.T) {
	shortStop(t, 300*time.Millisecond)
	e := newEnv(t, true)
	c := e.signIn()
	held := e.holdRequest()

	page := c.postAndFollow("/service/stop", nil)
	if !strings.Contains(page, "Requests were still in progress after 300ms") || e.state() != app.Stopping {
		t.Fatalf("stop with a request in progress: %s\n%s", e.state(), page)
	}
	_, status := c.get("/api/status")
	for _, want := range []string{`"state":"stopping"`, `"canStop":true`, `"canStart":false`, `"canRestart":false`,
		"Use Stop again to wait for them once more"} {
		if !strings.Contains(status, want) {
			t.Errorf("status lacks %s: %s", want, status)
		}
	}
	if _, page := c.get("/"); !regexp.MustCompile(`data-enable="canStop" >Stop`).MatchString(page) {
		t.Error("Stop button disabled while stopping")
	}

	if code := held.finish(t); code != http.StatusOK {
		t.Fatalf("held request: %d", code)
	}
	if page := c.postAndFollow("/service/stop", nil); !strings.Contains(page, "The game service is stopped.") ||
		e.state() != app.Stopped {
		t.Fatalf("second stop: %s\n%s", e.state(), page)
	}
}

// postInBackground posts as c.post does, from another goroutine, and sends the status code when answered.
func (c *client) postInBackground(path string, form url.Values) <-chan int {
	form.Set("csrf", c.csrf)
	req, _ := http.NewRequest("POST", c.e.base+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", c.e.base)
	req.Header.Set("Cookie", c.cookie)
	code := make(chan int, 1)
	go func() {
		resp, err := noRedirects.Do(req)
		if err != nil {
			code <- -1
			return
		}
		resp.Body.Close()
		code <- resp.StatusCode
	}()
	return code
}

func (e *env) waitForOperation(name string) {
	e.t.Helper()
	for i := 0; i < 200; i++ {
		if op, _ := e.s.operation.Load().(string); op == name {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	e.t.Fatalf("operation %q did not start", name)
}

// Shutdown while an operation runs: the page's shutdown is refused; the application's (Ctrl+C, or after the page's)
// refuses new operations and waits for the one running, which finishes normally, before the listener closes.
func TestShutdownDuringAnOperation(t *testing.T) {
	shortStop(t, 5*time.Second)
	e := newEnv(t, true)
	c := e.signIn()
	held := e.holdRequest()
	stopped := c.postInBackground("/service/stop", url.Values{})
	e.waitForOperation("stopping the game service")

	page := c.postAndFollow("/shutdown", url.Values{"confirm": {"shutdown"}})
	if !strings.Contains(page, "Nothing was shut down. Another operation (stopping the game service) is in progress") ||
		e.shutdowns.Load() != 0 {
		t.Fatalf("page shutdown during an operation:\n%s", page)
	}

	done := make(chan error, 1)
	// A limit shorter than the operation: it applies to what is left after it.
	go func() { done <- e.s.Shutdown(100 * time.Millisecond) }()
	for !e.s.closing.Load() {
		time.Sleep(10 * time.Millisecond)
	}
	if e.s.run("writing a backup", func() { t.Error("an operation started during shutdown") }) {
		t.Error("run accepted an operation during shutdown")
	}
	select {
	case err := <-done:
		t.Fatalf("Shutdown did not wait for the operation: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if !strings.Contains(e.console.String(), "waiting for the management page's operation (stopping the game service)") {
		t.Errorf("console: %s", e.console.String())
	}

	if code := held.finish(t); code != http.StatusOK {
		t.Fatalf("held request: %d", code)
	}
	if err := <-done; err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if code := <-stopped; code != http.StatusSeeOther || e.state() != app.Stopped {
		t.Fatalf("the stop in progress: %d, %s", code, e.state())
	}
	// The application still has its data folder: releasing it is main's, after this.
	if _, err := e.a.Config(); err != nil {
		t.Fatalf("data folder released by the management page: %v", err)
	}
}

// A stop that times out during the page's shutdown leaves everything running, and says so.
func TestShutdownWhenTheGameServiceDoesNotStop(t *testing.T) {
	shortStop(t, 300*time.Millisecond)
	e := newEnv(t, true)
	c := e.signIn()
	held := e.holdRequest()
	page := c.postAndFollow("/shutdown", url.Values{"confirm": {"shutdown"}})
	if !strings.Contains(page, "Nothing was shut down. Requests were still in progress") || e.shutdowns.Load() != 0 ||
		e.s.closing.Load() {
		t.Fatalf("%d\n%s", e.shutdowns.Load(), page)
	}
	held.finish(t)
	if resp, body := c.post("/shutdown", url.Values{"confirm": {"shutdown"}}); resp.StatusCode != http.StatusOK ||
		e.shutdowns.Load() != 1 {
		t.Fatalf("second shutdown: %d\n%s", resp.StatusCode, body)
	}
}

// An invalid form shown again keeps the digest of the file it was made from, not the file's current one: otherwise
// resubmitting it would overwrite a change made in between without noticing.
func TestInvalidFormKeepsItsDigest(t *testing.T) {
	e := newEnv(t, false)
	c := e.signIn()
	digestOf := func(page string) string {
		m := regexp.MustCompile(`name="digest" value="([0-9a-f]+)"`).FindStringSubmatch(page)
		if m == nil {
			t.Fatalf("no digest:\n%s", page)
		}
		return m[1]
	}
	_, page := c.get("/config")
	loaded := digestOf(page)
	cfg, _ := e.a.Config()
	form := url.Values{"digest": {loaded}, "host": {cfg.Settings.Host}, "port": {"not a number"}, "services_host": {cfg.Settings.ServicesHost},
		"keepalive": {cfg.Settings.Keepalive}, "shop_server": {cfg.Settings.ShopServer},
		"management_port": {fmt.Sprint(cfg.Settings.ManagementPort)}}

	path := filepath.Join(e.dir, "config.yml")
	edited := append(mustRead(t, path), "# edited by hand after the page was loaded\n"...)
	os.WriteFile(path, edited, 0o600)

	resp, page := c.post("/config", form)
	if resp.StatusCode != http.StatusUnprocessableEntity || digestOf(page) != loaded {
		t.Fatalf("invalid form: %d, digest %s (loaded %s)", resp.StatusCode, digestOf(page), loaded)
	}
	form.Set("port", fmt.Sprint(e.gamePort+1))
	form.Set("digest", digestOf(page))
	if resp, page := c.post("/config", form); resp.StatusCode != http.StatusUnprocessableEntity ||
		!strings.Contains(page, "changed outside the management page") {
		t.Fatalf("resubmitted: %d\n%s", resp.StatusCode, page)
	}
	if now := mustRead(t, path); !bytes.Equal(now, edited) {
		t.Fatalf("overwritten:\n%s", now)
	}
}

func (c *client) fingerprint(name string) string {
	_, page := c.get("/database/restore?name=" + url.QueryEscape(name))
	if m := regexp.MustCompile(`name="fingerprint" value="([0-9a-f]*)"`).FindStringSubmatch(page); m != nil {
		return m[1]
	}
	return ""
}

// The confirmation is for the file shown: a backup replaced since is not restored without a new confirmation.
func TestRestoreNeedsTheConfirmedFile(t *testing.T) {
	e := newEnv(t, true)
	c := e.signIn()
	backup, err := e.a.Backup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.a.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	name := filepath.Base(backup)
	confirmed := c.fingerprint(name)
	if len(confirmed) != 64 {
		t.Fatalf("fingerprint %q", confirmed)
	}

	// Another valid database put in its place: the same backup with a different application_id in its header.
	other := mustRead(t, backup)
	other[68+3] ^= 7
	replacement := filepath.Join(e.dir, "backups", "incoming.tmp")
	os.WriteFile(replacement, other, 0o600)
	if err := os.Rename(replacement, backup); err != nil {
		t.Fatal(err)
	}
	form := url.Values{"name": {name}, "confirm": {"replace"}, "fingerprint": {confirmed}}
	resp, _ := c.post("/database/restore", form)
	if loc := resp.Header.Get("Location"); loc != "/database/restore?name="+url.QueryEscape(name) {
		t.Fatalf("sent to %q", loc)
	}
	if _, page := c.get(resp.Header.Get("Location")); !strings.Contains(page, "the backup file has changed since this page was shown") {
		t.Fatalf("changed backup:\n%s", page)
	}
	if kept, _ := filepath.Glob(filepath.Join(e.dir, "backups", "replaced-*")); len(kept) != 0 {
		t.Fatal("restored a backup that was not the one confirmed")
	}
	for _, fp := range []string{"", strings.Repeat("0", 64)} {
		form.Set("fingerprint", fp)
		if page := c.postAndFollow("/database/restore", form); !strings.Contains(page, "has changed since") {
			t.Errorf("fingerprint %q:\n%s", fp, page)
		}
	}

	// Confirmed again, for the file as it now is.
	now := c.fingerprint(name)
	if now == confirmed || now == "" {
		t.Fatalf("fingerprint not renewed: %q", now)
	}
	form.Set("fingerprint", now)
	if page := c.postAndFollow("/database/restore", form); !strings.Contains(page, "Restored "+name) {
		t.Fatalf("restore after confirming again:\n%s", page)
	}
}

// The backups folder itself must be a folder of the data folder, not a link or junction to somewhere else, even
// somewhere else in the data folder.
func TestBackupsFolderMustNotBeALink(t *testing.T) {
	e := newEnv(t, true)
	c := e.signIn()
	backup, err := e.a.Backup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.a.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	name := filepath.Base(backup)
	backups := filepath.Join(e.dir, "backups")
	elsewhere := filepath.Join(e.dir, "elsewhere")
	if err := os.Rename(backups, elsewhere); err != nil {
		t.Fatal(err)
	}

	aliases := map[string]func() error{
		"symbolic link": func() error { return os.Symlink(elsewhere, backups) },
	}
	if runtime.GOOS == "windows" {
		aliases["junction"] = func() error { return exec.Command("cmd", "/c", "mklink", "/J", backups, elsewhere).Run() }
	}
	tested := 0
	for kind, link := range aliases {
		if err := link(); err != nil {
			t.Logf("%s cannot be made here; not tested: %v", kind, err)
			continue
		}
		tested++
		if list, err := e.a.Backups(); err == nil || len(list) != 0 {
			t.Errorf("%s: listed %v, %v", kind, list, err)
		}
		if _, page := c.get("/database"); !strings.Contains(page, "not a plain folder") || strings.Contains(page, name) {
			t.Errorf("%s: database page:\n%s", kind, page)
		}
		if resp, _ := c.get("/database/restore?name=" + url.QueryEscape(name)); resp.Header.Get("Location") != "/database" {
			t.Errorf("%s: confirmation page offered: %d", kind, resp.StatusCode)
		}
		fp := sha256.Sum256(mustRead(t, filepath.Join(elsewhere, name)))
		page := c.postAndFollow("/database/restore", url.Values{"name": {name}, "confirm": {"replace"},
			"fingerprint": {hex.EncodeToString(fp[:])}})
		if !strings.Contains(page, "Nothing was restored") {
			t.Errorf("%s: restore:\n%s", kind, page)
		}
		if err := os.Remove(backups); err != nil {
			t.Fatal(err)
		}
	}
	if kept, _ := filepath.Glob(filepath.Join(elsewhere, "replaced-*")); len(kept) != 0 {
		t.Fatal("restored through an aliased backups folder")
	}
	if tested == 0 {
		t.Skip("no kind of link can be made here")
	}
}

// A handler's panic is answered with a plain error and logged without its value: here, a session ID.
func TestPanicsAreNotLoggedWithTheirValue(t *testing.T) {
	e := newEnv(t, false)
	const secret = "session-id-that-must-not-be-logged"
	h := e.s.recoverPanics("GET /players/{id}", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(secret) }))
	w := httptest.NewRecorder()
	// Neither the path nor the query is logged: only the route's fixed pattern.
	const pathSecret = "path-text-that-must-not-be-logged"
	h.ServeHTTP(w, httptest.NewRequest("GET", "/players/"+pathSecret+"?name="+secret, nil))
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), secret) {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	logs := strings.Join(e.a.RecentLogs(), "\n")
	if !strings.Contains(logs, "management page: internal error in GET /players/{id}") ||
		strings.Contains(logs, secret) || strings.Contains(logs, pathSecret) {
		t.Fatalf("log:\n%s", logs)
	}
}

// Without random numbers no credential is made: the request fails, and no session is started.
func TestNoCredentialWithoutRandomNumbers(t *testing.T) {
	e := newSignInEnv(t, false)
	code := e.code()
	old := randRead
	randRead = func([]byte) (int, error) { return 0, errors.New("no entropy") }
	defer func() { randRead = old }()

	resp, _ := e.do("POST", "/login", url.Values{"code": {code}}, nil)
	if resp.StatusCode != http.StatusInternalServerError || len(resp.Cookies()) != 0 {
		t.Fatalf("sign-in without random numbers: %d %v", resp.StatusCode, resp.Cookies())
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("an access code was made without random numbers")
			}
		}()
		e.s.AccessLink()
	}()
	if logs := strings.Join(e.a.RecentLogs(), "\n"); strings.Contains(logs, code) {
		t.Fatal("access code logged")
	}
}

// The About page links the exact source revision of a build from a clean tree, and none for a modified tree.
func TestLinkedRevision(t *testing.T) {
	full := "cf7db0d55152ec2fcdd709036100766f2c91d69e"
	for _, c := range []struct {
		revision string
		modified bool
		want     string
	}{
		{full, false, full},
		{full, true, ""},
		{"5d923eae763c", false, "5d923eae763c"},
		{"", false, ""},
		{"e38a", false, ""},
		{"not a revision", false, ""},
		{full + "0", false, ""},
		{"CF7DB0D55152", false, ""},
	} {
		if got := linkedRevision(c.revision, c.modified); got != c.want {
			t.Errorf("%q %v: %q, want %q", c.revision, c.modified, got, c.want)
		}
	}
}

func TestRemotePage(t *testing.T) {
	e := newSignInEnv(t, false)
	if resp, _ := e.do("GET", "/remote", nil, nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("remote page without signing in: %d", resp.StatusCode)
	}
	if resp, _ := e.do("POST", "/remote/authorize", url.Values{"name": {"x"}, "days": {"30"}}, nil); resp.StatusCode == http.StatusOK {
		t.Fatal("a credential was issued without signing in")
	}
	c := e.signIn()
	_, page := c.get("/remote")
	if !strings.Contains(page, "off (config.yml has no enabled remote section)") || !strings.Contains(page, "No credential") {
		t.Fatalf("remote page:\n%s", page)
	}
	if resp, _ := c.post("/remote/authorize", url.Values{"name": {"x"}, "days": {"30"}, "csrf": {"wrong"}}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("authorize without the CSRF token: %d", resp.StatusCode)
	}

	resp, cred := c.post("/remote/authorize", url.Values{"name": {"living room"}, "days": {"30"}})
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Cache-Control") != "no-store" ||
		!strings.HasPrefix(resp.Header.Get("Content-Disposition"), `attachment; filename="living-room-`) ||
		!strings.Contains(cred, "PRIVATE KEY") {
		t.Fatalf("authorize answered %d %q", resp.StatusCode, resp.Header.Get("Content-Disposition"))
	}
	id := regexp.MustCompile(`Credential: ([0-9a-f]{16})`).FindStringSubmatch(cred)
	if id == nil {
		t.Fatal("no credential ID in the file")
	}
	// The key is nowhere on the server: not in the data folder, not on the page, not in the log.
	err := filepath.WalkDir(e.dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if b, _ := os.ReadFile(p); strings.Contains(string(b), "BEGIN PRIVATE KEY") && !strings.HasSuffix(p, ".key") {
				t.Errorf("a private key is in %s", p)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	_, page = c.get("/remote")
	if !strings.Contains(page, id[1]) || !strings.Contains(page, "living room") || strings.Contains(page, "BEGIN") ||
		!strings.Contains(page, "downloaded as living-room-"+id[1]+".pem") {
		t.Fatalf("remote page after authorizing:\n%s", page)
	}
	for _, l := range e.a.RecentLogs() {
		if strings.Contains(l, "BEGIN") || strings.Contains(l, "living room") {
			t.Fatalf("log line %q", l)
		}
	}

	if page := c.postAndFollow("/remote/revoke", url.Values{"id": {id[1]}}); !strings.Contains(page, "tick confirm first") {
		t.Fatal("revoked without confirmation")
	}
	if page := c.postAndFollow("/remote/revoke", url.Values{"id": {id[1]}, "confirm": {"revoke"}}); !strings.Contains(page, "is revoked") {
		t.Fatalf("revoke:\n%s", page)
	}
	clients, err := e.a.RemoteClients()
	if err != nil || len(clients) != 1 || clients[0].State != "revoked" {
		t.Fatalf("after revoking: %+v %v", clients, err)
	}
}

// A revocation that cannot be saved is reported on every page until it is saved, and Save again saves it.
func TestRemoteUnsavedRevocationIsShown(t *testing.T) {
	e := newSignInEnv(t, false)
	c := e.signIn()
	_, cred := c.post("/remote/authorize", url.Values{"name": {"den"}, "days": {"30"}})
	id := regexp.MustCompile(`Credential: ([0-9a-f]{16})`).FindStringSubmatch(cred)
	if id == nil {
		t.Fatal("no credential issued")
	}
	block := filepath.Join(e.dir, "remote", "clients.json.new")
	if err := os.MkdirAll(filepath.Join(block, "held"), 0o700); err != nil {
		t.Fatal(err)
	}
	page := c.postAndFollow("/remote/revoke", url.Values{"id": {id[1]}, "confirm": {"revoke"}})
	if !strings.Contains(page, "Revoked, but NOT SAVED") || !strings.Contains(page, "(not saved)") ||
		!strings.Contains(page, "Save again") {
		t.Fatalf("remote page after an unsaved revocation:\n%s", page)
	}
	if _, home := c.get("/"); !strings.Contains(home, "Security change not saved") || !strings.Contains(home, id[1]) {
		t.Fatalf("status page does not show the unsaved revocation:\n%s", home)
	}
	if page := c.postAndFollow("/remote/save", nil); !strings.Contains(page, "Still not saved") {
		t.Fatalf("save while blocked:\n%s", page)
	}
	if err := os.RemoveAll(block); err != nil {
		t.Fatal(err)
	}
	page = c.postAndFollow("/remote/save", nil)
	if !strings.Contains(page, "every revocation is permanent") || strings.Contains(page, "Security change not saved") {
		t.Fatalf("save after the cause is gone:\n%s", page)
	}
	if resp, _ := c.post("/remote/save", url.Values{"csrf": {"wrong"}}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("save without the CSRF token: %d", resp.StatusCode)
	}
}

// failingWriter is a browser that went away before the credential file reached it.
type failingWriter struct{ h http.Header }

func (w *failingWriter) Header() http.Header       { return w.h }
func (w *failingWriter) Write([]byte) (int, error) { return 0, errors.New("connection reset") }
func (w *failingWriter) WriteHeader(int)           {}
func (w *failingWriter) Flush()                    {}
func (w *failingWriter) FlushError() error         { return errors.New("connection reset") }

// A credential whose download visibly fails is revoked, since its key exists nowhere else.
func TestRemoteFailedDownloadRevokesTheCredential(t *testing.T) {
	e := newEnv(t, false)
	r := httptest.NewRequest("POST", "/remote/authorize", nil)
	r.PostForm = url.Values{"name": {"lost"}, "days": {"30"}}
	id, _ := e.s.auth.redeem(e.s.auth.newCode())
	e.s.authorizeRemote(&failingWriter{h: http.Header{}}, r, request{session: id})
	clients, err := e.a.RemoteClients()
	if err != nil || len(clients) != 1 || clients[0].State != "revoked" {
		t.Fatalf("after a failed download: %+v %v", clients, err)
	}
}
