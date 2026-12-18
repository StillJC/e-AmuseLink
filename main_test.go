package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/StillJC/e-AmuseLink/internal/app"
	"github.com/StillJC/e-AmuseLink/internal/config"
	"github.com/StillJC/e-AmuseLink/internal/database"
	"github.com/StillJC/e-AmuseLink/internal/manage"
)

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

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func openApp(t *testing.T, gamePort, manPort int) *app.App {
	t.Helper()
	dir := t.TempDir()
	text := strings.Replace(config.Default, "port: 8080", fmt.Sprintf("port: %d", gamePort), 1)
	text = strings.Replace(text, "port: 8081", fmt.Sprintf("port: %d", manPort), 1)
	if err := os.WriteFile(filepath.Join(dir, "config.yml"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	schemas, err := database.LoadSchemas(schemaFiles)
	if err != nil {
		t.Fatal(err)
	}
	a, err := app.Open(app.Options{DataDir: dir, Schemas: schemas, CreateDatabase: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close(context.Background()) })
	return a
}

func waitFor(t *testing.T, what string, f func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if f() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// The normal start: the management page and the game service run; a browser that cannot be opened is reported with
// the address, and the application keeps running until it is shut down from the page.
func TestManagedRunWithoutABrowser(t *testing.T) {
	saved := manage.OpenBrowser
	manage.OpenBrowser = func(string) error { return errors.New("no browser here") }
	defer func() { manage.OpenBrowser = saved }()

	gamePort, manPort := freePort(t), freePort(t)
	a := openApp(t, gamePort, manPort)
	out := &syncBuffer{}
	done := make(chan int, 1)
	go func() { done <- serveManaged(context.Background(), a, true, out) }()

	waitFor(t, "the browser failure message", func() bool { return strings.Contains(out.String(), "could not open a browser") })
	if !strings.Contains(out.String(), fmt.Sprintf("http://127.0.0.1:%d", manPort)) {
		t.Fatalf("output: %s", out)
	}
	if a.Status().State != app.Running {
		t.Fatalf("game service %s", a.Status().State)
	}

	// Sign in with the printed link and shut down from the page.
	m := regexp.MustCompile(`/login#([A-Za-z0-9_-]+)`).FindStringSubmatch(out.String())
	if m == nil {
		t.Fatalf("no access link: %s", out)
	}
	base := fmt.Sprintf("http://127.0.0.1:%d", manPort)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	post := func(path string, form url.Values, cookie string) *http.Response {
		req, _ := http.NewRequest("POST", base+path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", base)
		req.Header.Set("Cookie", cookie)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp
	}
	resp := post("/login", url.Values{"code": {m[1]}}, "")
	cookie := resp.Cookies()[0]
	req, _ := http.NewRequest("GET", base+"/", nil)
	req.AddCookie(cookie)
	page, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(page.Body)
	page.Body.Close()
	csrf := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindSubmatch(body)
	if csrf == nil {
		t.Fatalf("overview: %s", body)
	}

	post("/shutdown", url.Values{"csrf": {string(csrf[1])}, "confirm": {"shutdown"}}, cookie.Name+"="+cookie.Value)
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("exit status %d; output %s", code, out)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("did not shut down")
	}
	if a.Status().State != app.Stopped {
		t.Fatalf("game service %s after shutdown", a.Status().State)
	}
	if _, err := net.DialTimeout("tcp4", fmt.Sprintf("127.0.0.1:%d", manPort), time.Second); err == nil {
		t.Fatal("management listener still open")
	}
}

// A management port in use ends the run before anything else starts.
func TestManagementPortInUse(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	gamePort := freePort(t)
	a := openApp(t, gamePort, ln.Addr().(*net.TCPAddr).Port)
	out := &syncBuffer{}
	opened := false
	saved := manage.OpenBrowser
	manage.OpenBrowser = func(string) error { opened = true; return nil }
	defer func() { manage.OpenBrowser = saved }()

	if code := serveManaged(context.Background(), a, true, out); code != 1 {
		t.Fatalf("exit status %d", code)
	}
	if !strings.Contains(out.String(), "management.port") || a.Status().State != app.Stopped || opened {
		t.Fatalf("state %s, browser %v, output %s", a.Status().State, opened, out)
	}
	if c, err := net.DialTimeout("tcp4", fmt.Sprintf("127.0.0.1:%d", gamePort), time.Second); err == nil {
		c.Close()
		t.Fatal("game service listening")
	}
}

// The command line keeps its commands and refuses the new options where they do not apply.
func TestCommandLine(t *testing.T) {
	for _, args := range [][]string{
		{"backup", "--headless"}, {"check", "--no-browser"}, {"--headless", "--no-browser"}, {"restore"}, {"bogus"},
	} {
		if code := run(args); code != 2 {
			t.Errorf("%v: exit status %d", args, code)
		}
	}
	if code := run([]string{"version"}); code != 0 {
		t.Errorf("version: %d", code)
	}
}
