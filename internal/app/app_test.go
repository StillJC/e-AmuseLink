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
	"testing"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/StillJC/e-AmuseLink/internal/config"
	"github.com/StillJC/e-AmuseLink/internal/database"
)

var ctx = context.Background()

func schemas(t *testing.T) *database.Schemas {
	t.Helper()
	s, err := database.LoadSchemas(os.DirFS(filepath.Join("..", "..")))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	return port
}

// dataDirWithPort writes a configuration that uses a free port into a new data folder, as an existing installation.
func dataDirWithPort(t *testing.T, edits ...string) (string, int) {
	t.Helper()
	dir := t.TempDir()
	port := freePort(t)
	text := strings.Replace(config.Default, "port: 8080", fmt.Sprintf("port: %d", port), 1)
	for i := 0; i+1 < len(edits); i += 2 {
		text = strings.Replace(text, edits[i], edits[i+1], 1)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.yml"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, port
}

func open(t *testing.T, dir string, create bool) *App {
	t.Helper()
	a, err := Open(Options{DataDir: dir, Schemas: schemas(t), CreateDatabase: create})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close(ctx) })
	return a
}

const servicesGet = `<?xml version="1.0"?><call model="C39:J:A:A:2004000000" srcid="0140010203040506070B"><services method="get"/></call>`

func post(t *testing.T, address, body string) *http.Response {
	t.Helper()
	resp, err := http.Post("http://"+address+"/", "text/xml", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp
}

func portFree(t *testing.T, port int) bool {
	ln, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return false
	}
	ln.Close()
	return true
}

func TestFirstRunWritesConfigAndCreatesDatabase(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	a := open(t, dir, false)
	for _, name := range []string{"config.yml", "backups", "logs"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	// The default port may be in use on a developer's machine; the database is prepared before the listener.
	a.Start(ctx)
	a.Stop(ctx)
	if _, err := os.Stat(filepath.Join(dir, "server.db")); err != nil {
		t.Fatalf("database not created on first run: %v", err)
	}
}

func TestRepeatedStartStop(t *testing.T) {
	dir, port := dataDirWithPort(t)
	a := open(t, dir, true)

	for i := 0; i < 3; i++ {
		if err := a.Start(ctx); err != nil {
			t.Fatalf("start %d: %v", i, err)
		}
		s := a.Status()
		if s.State != Running || s.Address != fmt.Sprintf("127.0.0.1:%d", port) || s.SchemaVersion != database.CurrentVersion {
			t.Fatalf("status %+v", s)
		}
		if err := a.Start(ctx); err == nil {
			t.Fatal("second start while running succeeded")
		}
		if resp := post(t, s.Address, servicesGet); resp.StatusCode != http.StatusOK {
			t.Fatalf("services.get: %d", resp.StatusCode)
		}
		if err := a.Stop(ctx); err != nil {
			t.Fatalf("stop %d: %v", i, err)
		}
		if s := a.Status(); s.State != Stopped || s.Address != "" {
			t.Fatalf("after stop %+v", s)
		}
		if !portFree(t, port) {
			t.Fatal("port still held after stop")
		}
	}
	if err := a.Stop(ctx); err != nil {
		t.Fatalf("stop when stopped: %v", err)
	}

	s := a.Status()
	if s.Requests != 3 || s.Failures != 0 || len(s.Cabinets) != 1 {
		t.Fatalf("status %+v", s)
	}
	c := s.Cabinets[0]
	if c.Model != "C39:J:A:A" || c.SourceID != "0140010203040506070B" || c.Requests != 3 || c.LastCall != "services.get" {
		t.Fatalf("cabinet %+v", c)
	}
}

func TestPortConflictCleansUp(t *testing.T) {
	dir, port := dataDirWithPort(t)
	a := open(t, dir, true)

	ln, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	err = a.Start(ctx)
	ln.Close()
	if err == nil || !strings.Contains(err.Error(), "cannot listen") {
		t.Fatalf("start with the port taken: %v", err)
	}
	if s := a.Status(); s.State != Stopped || s.LastError == "" {
		t.Fatalf("status %+v", s)
	}
	if a.db != nil || a.srv != nil {
		t.Fatal("resources left after a failed start")
	}
	// The database was closed: restore, which needs it closed, is allowed, and a later start works.
	if err := a.requireStopped(); err != nil {
		t.Fatal(err)
	}
	if err := a.Start(ctx); err != nil {
		t.Fatalf("start after the port was freed: %v", err)
	}
	a.Stop(ctx)
}

func TestStopWaitsForRequestsInProgress(t *testing.T) {
	dir, _ := dataDirWithPort(t)
	a := open(t, dir, true)

	entered := make(chan struct{})
	release := make(chan struct{})
	a.wrapHandler = func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(entered)
			<-release
			next.ServeHTTP(w, r)
		})
	}
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	address := a.Status().Address

	result := make(chan int, 1)
	go func() {
		resp, err := http.Post("http://"+address+"/", "text/xml", strings.NewReader(servicesGet))
		if err != nil {
			result <- -1
			return
		}
		resp.Body.Close()
		result <- resp.StatusCode
	}()
	<-entered

	short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	err := a.Stop(short)
	cancel()
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("stop with a request in progress: %v", err)
	}
	if a.Status().State != Stopping {
		t.Fatalf("state %s", a.Status().State)
	}
	if a.db == nil || a.db.DB.PingContext(ctx) != nil {
		t.Fatal("database closed while a request may still use it")
	}

	close(release)
	if err := a.Stop(ctx); err != nil {
		t.Fatalf("second stop: %v", err)
	}
	if code := <-result; code != http.StatusOK {
		t.Fatalf("request in progress got %d", code)
	}
	if a.db != nil || a.Status().State != Stopped {
		t.Fatal("not stopped")
	}
}

// Start and Stop from many goroutines leave a consistent instance. Without the race detector (not available with
// this toolchain) this shows serialization works, not that there are no data races.
func TestConcurrentStartStop(t *testing.T) {
	dir, port := dataDirWithPort(t)
	a := open(t, dir, true)

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 5; j++ {
				if (i+j)%2 == 0 {
					a.Start(ctx)
				} else {
					a.Stop(ctx)
				}
				a.Status()
			}
		}(i)
	}
	wg.Wait()

	if err := a.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if s := a.Status(); s.State != Stopped || a.db != nil || a.srv != nil || !portFree(t, port) {
		t.Fatalf("inconsistent after concurrent use: %+v", s)
	}
}

func TestSecondInstanceIsRefused(t *testing.T) {
	dir, _ := dataDirWithPort(t)
	open(t, dir, true)
	if _, err := Open(Options{DataDir: dir, Schemas: schemas(t)}); err == nil {
		t.Fatal("second instance opened the same data folder")
	}
}

func TestCloseReleasesDataFolder(t *testing.T) {
	dir, _ := dataDirWithPort(t)
	a, err := Open(Options{DataDir: dir, Schemas: schemas(t), CreateDatabase: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.Start(ctx); err == nil {
		t.Fatal("start after close")
	}
	b := open(t, dir, false)
	if err := b.Start(ctx); err != nil {
		t.Fatalf("reopened instance: %v", err)
	}
}

func TestMissingDatabaseIsNotRecreated(t *testing.T) {
	dir, _ := dataDirWithPort(t)

	a := open(t, dir, false)
	if err := a.Start(ctx); !errors.Is(err, database.ErrMissing) {
		t.Fatalf("existing installation without a database: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "server.db")); !os.IsNotExist(err) {
		t.Fatal("a blank database was created")
	}
	a.Close(ctx)

	b := open(t, dir, true)
	if err := b.Start(ctx); err != nil {
		t.Fatal(err)
	}
	b.Stop(ctx)
	os.Remove(filepath.Join(dir, "server.db"))
	if err := b.Start(ctx); !errors.Is(err, database.ErrMissing) {
		t.Fatalf("database deleted while stopped: %v", err)
	}
}

func TestInvalidConfigurationIsRefusedAtOpen(t *testing.T) {
	dir, _ := dataDirWithPort(t, `host: "127.0.0.1"`, `host: "0.0.0.0"`)
	if _, err := Open(Options{DataDir: dir, Schemas: schemas(t)}); err == nil || !strings.Contains(err.Error(), "server.host \"0.0.0.0\"") {
		t.Fatalf("got %v", err)
	}
	// The failed open released the folder: once the configuration is fixed, it opens.
	path := filepath.Join(dir, "config.yml")
	text, _ := os.ReadFile(path)
	os.WriteFile(path, bytes.Replace(text, []byte(`host: "0.0.0.0"`), []byte(`host: "127.0.0.1"`), 1), 0o600)
	open(t, dir, false)
}

func TestMaintenanceNeedsStoppedService(t *testing.T) {
	dir, _ := dataDirWithPort(t)
	a := open(t, dir, true)
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	address := a.Status().Address
	post(t, address, servicesGet)

	backup, err := a.Backup(ctx)
	if err != nil {
		t.Fatalf("backup while running: %v", err)
	}
	if _, err := a.Restore(ctx, backup); err == nil {
		t.Fatal("restore while running")
	}
	if _, err := a.Check(ctx); err == nil {
		t.Fatal("check while running")
	}

	a.Stop(ctx)
	r, err := a.Check(ctx)
	if err != nil || r.Integrity != nil || r.Classification.Kind != database.KindCurrent {
		t.Fatalf("check: %+v %v", r, err)
	}
	if _, err := a.Restore(ctx, backup); err != nil {
		t.Fatalf("restore while stopped: %v", err)
	}
	if err := a.Start(ctx); err != nil {
		t.Fatalf("start after restore: %v", err)
	}
	a.Stop(ctx)
}

// Secrets sent in every part of a request an attacker or a faulty cabinet controls. None may reach the log file or
// the console, whatever the services do with them.
const (
	secretName = "TAROYAMADA"
	secretPIN  = "86420"
	secretCard = "E0040100CAFE0042"
	secretID   = "CARD-ZZQX-7731" // a non-hexadecimal identifier
)

func rawPost(t *testing.T, url, body string, headers map[string]string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
}

// withoutNoise removes what a log line carries apart from messages, timestamps, durations, line numbers, ports and
// the data folder's path, whose digits could match a secret by chance.
var noise = regexp.MustCompile(`"time":"[^"]*"|"line":"\d+"|\d{4}/\d\d/\d\d \d\d:\d\d:\d\d|\d+(\.\d+)?(ns|µs|ms|s)\b|127\.0\.0\.1:\d+`)

func withoutNoise(b []byte, dataDir string) string {
	text := strings.ReplaceAll(string(b), dataDir, "<data>")
	return noise.ReplaceAllString(text, "")
}

// Logs carry no payloads, no source IDs and nothing a request quotes, in the log file and on the console; the old
// payload capture setting writes nothing.
func TestLogsAreSanitized(t *testing.T) {
	dir, _ := dataDirWithPort(t, "logging: false", "logging: true")
	var console bytes.Buffer
	var consoleMu sync.Mutex
	a, err := Open(Options{DataDir: dir, Schemas: schemas(t), CreateDatabase: true,
		Console: writerFunc(func(p []byte) (int, error) { consoleMu.Lock(); defer consoleMu.Unlock(); return console.Write(p) })})
	if err != nil {
		t.Fatal(err)
	}
	defer a.RedirectProcessLogs()()
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	address := a.Status().Address
	base := "http://" + address

	// A handler that panics with request data, as eamold's handlers do when a request element does not unserialize.
	a.srv.Handler.(*echo.Echo).POST("/panic", func(echo.Context) error {
		panic(fmt.Sprintf("bad element: name=%s pass=%s card=%s", secretName, secretPIN, secretCard))
	})

	pcbid := "0140010203040506070B"
	call := func(model, srcid, inner string) string {
		return fmt.Sprintf(`<call model="%s" srcid="%s">%s</call>`, model, srcid, inner)
	}
	bodies := []string{
		servicesGet,
		// A result, sent as games send it under the gamedata tag, which the "local" module takes.
		call("C08:J:B:A:2004000000", pcbid, `<gamedata method="gameend"><player no="0" cardid="5e5e5e5e5e5e5e5e" name="%41" color="0">`+
			`<condition styles="0" hidden="0" recovery="0"/><puzzle no="1" flags="0" out="0"/><play time="100" nr="1" mode="1">`+
			`<stage musicid="750" musicnum="113" seq="1" flags="0" score="1000" clear="0"/></play></player></gamedata>`),
		// numbering.assign quotes its whole request in its error.
		call("C39:J:A:A:2004000000", pcbid, fmt.Sprintf(`<numbering method="assign" label="%s" format="%s"/>`, secretName, secretPIN)),
		// A card check eamold does not know, with a card number and PIN.
		call("C39:J:A:A:2004000000", pcbid, fmt.Sprintf(`<cardutil method="check"><card id="%s" pass="%s"/></cardutil>`, secretCard, secretPIN)),
		// Module and method names made of player data.
		call("C39:J:A:A:2004000000", pcbid, fmt.Sprintf(`<%s method="%s"/>`, secretName, secretPIN)),
		call("C39:J:A:A:2004000000", pcbid, fmt.Sprintf(`<userid method="ctou_%s"/>`, strings.ToLower(secretName))),
		// A model string carrying a name and PIN in its fields, and a non-PCBID source ID.
		call(secretName+":"+secretPIN+":X:Y", secretID, `<services method="get"/>`),
		call("C39:J:A:A:"+secretName, secretID+secretCard, `<services method="get"/>`),
		// Malformed requests.
		"not xml " + secretName + " " + secretPIN,
		call("C39:J:A:A:2004000000", "", `<services method="get"/>`) + secretName,
		`<call srcid="` + pcbid + `" model="` + secretName + `"/>`,
	}
	for _, b := range bodies {
		rawPost(t, base+"/", b, nil)
	}
	// Query parameters and headers.
	rawPost(t, base+"/?name="+secretName+"&pin="+secretPIN+"&card="+secretCard, servicesGet, nil)
	rawPost(t, base+"/services?pass="+secretPIN, servicesGet, nil)
	rawPost(t, base+"/nowhere/"+secretName+"?pin="+secretPIN, "x", nil)
	rawPost(t, base+"/", servicesGet, map[string]string{"X-Eamuse-Info": "1-" + secretName + "-" + secretPIN})
	rawPost(t, base+"/", secretName+secretPIN, map[string]string{"X-Compress": "lz77"})
	rawPost(t, base+"/", servicesGet, map[string]string{"X-Compress": secretName})
	rawPost(t, base+"/panic?pin="+secretPIN, secretName, nil)
	if resp, err := http.Get(base + "/?card=" + secretCard); err == nil {
		resp.Body.Close()
	}
	if err := a.Close(ctx); err != nil {
		t.Fatal(err)
	}

	logText, err := os.ReadFile(filepath.Join(dir, "logs", "e-AmuseLink.log"))
	if err != nil {
		t.Fatal(err)
	}
	consoleMu.Lock()
	consoleText := console.Bytes()
	consoleMu.Unlock()
	for name, text := range map[string]string{"log file": withoutNoise(logText, dir), "console": withoutNoise(consoleText, dir)} {
		for _, secret := range []string{secretName, strings.ToLower(secretName), secretPIN, secretCard, secretID, pcbid, "<call", "pass="} {
			if strings.Contains(text, secret) {
				t.Errorf("%s contains %q:\n%s", name, secret, text)
			}
		}
		// The requests were handled and logged, in controlled terms.
		for _, want := range []string{
			"services.get from C39:J:A:A",
			"local.gameend from C08:J:B:A\"",
			"numbering.assign from C39:J:A:A failed: error",
			"unrecognized module.unrecognized method from C39:J:A:A failed: unknown call",
			"userid.unrecognized method from C39:J:A:A failed",
			"from unrecognized model failed",
			"rejected request: body is not XML",
			"rejected request: no srcid",
			"rejected request: malformed X-Eamuse-Info",
			"rejected request: unknown compression",
			"request handler panicked",
			"POST / 200",
			"POST /services 200",
			"POST /panic 500",
			"GET / 405",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("%s lacks %q", name, want)
			}
		}
	}
	if !bytes.Contains(logText, []byte("server.logging is set but has no effect")) {
		t.Error("no warning about server.logging")
	}
	for _, d := range []string{filepath.Join(dir, "output"), "output"} {
		if _, err := os.Stat(d); err == nil {
			t.Errorf("payload folder %s exists", d)
		}
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// A listener that fails as soon as the service starts serving: Status must say Failed, not Running, and Ended must
// tell the command line, which would otherwise wait for Ctrl+C with no service.
func TestImmediateListenerFailureIsReported(t *testing.T) {
	dir, _ := dataDirWithPort(t)
	a := open(t, dir, true)
	a.wrapListener = func(ln net.Listener) net.Listener { return failingListener{ln} }

	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-a.Ended():
	case <-time.After(5 * time.Second):
		t.Fatal("Ended not closed after the listener failed")
	}
	if s := a.Status(); s.State != Failed || !strings.Contains(s.LastError, "listener broke") {
		t.Fatalf("status %+v", s)
	}
	if err := a.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if s := a.Status(); s.State != Stopped || a.db != nil {
		t.Fatalf("after stop %+v", s)
	}
	// The database was released: a backup can lock it.
	if _, err := a.Backup(ctx); err != nil {
		t.Fatal(err)
	}
}

type failingListener struct{ net.Listener }

func (l failingListener) Accept() (net.Conn, error) {
	l.Listener.Close()
	return nil, errors.New("listener broke")
}

// Two data folders that lead to one database file, one nested in the other or through a hard link, cannot both use
// it: the database file itself is locked, not only the data folder.
func TestDatabaseOwnershipAcrossDataFolders(t *testing.T) {
	t.Run("nested data folder", func(t *testing.T) {
		outer, _ := dataDirWithPort(t, `datasource: "server.db"`, `datasource: "inner/server.db"`)
		if err := os.Mkdir(filepath.Join(outer, "inner"), 0o700); err != nil {
			t.Fatal(err)
		}
		a := open(t, outer, true)
		if err := a.Start(ctx); err != nil {
			t.Fatal(err)
		}
		defer a.Stop(ctx)

		innerCfg := strings.Replace(config.Default, "port: 8080", fmt.Sprintf("port: %d", freePort(t)), 1)
		if err := os.WriteFile(filepath.Join(outer, "inner", "config.yml"), []byte(innerCfg), 0o600); err != nil {
			t.Fatal(err)
		}
		b := open(t, filepath.Join(outer, "inner"), false)
		err := b.Start(ctx)
		if !errors.Is(err, database.ErrInUse) {
			t.Fatalf("second instance on the same database: %v", err)
		}
		for name, op := range map[string]func() error{
			"backup":  func() error { _, err := b.Backup(ctx); return err },
			"check":   func() error { _, err := b.Check(ctx); return err },
			"restore": func() error { _, err := b.Restore(ctx, filepath.Join(outer, "nothing.db")); return err },
		} {
			if err := op(); !errors.Is(err, database.ErrInUse) {
				t.Errorf("%s while the other instance runs: %v", name, err)
			}
		}
		a.Stop(ctx)
		if err := b.Start(ctx); err != nil {
			t.Fatalf("after the first stopped: %v", err)
		}
		b.Stop(ctx)
	})

	t.Run("hard link", func(t *testing.T) {
		first, _ := dataDirWithPort(t)
		a := open(t, first, true)
		if err := a.Start(ctx); err != nil {
			t.Fatal(err)
		}
		defer a.Stop(ctx)

		second, _ := dataDirWithPort(t)
		if err := os.Link(filepath.Join(first, "server.db"), filepath.Join(second, "server.db")); err != nil {
			t.Skipf("no hard links here: %v", err)
		}
		b := open(t, second, false)
		if err := b.Start(ctx); !errors.Is(err, database.ErrInUse) {
			t.Fatalf("second instance through a hard link: %v", err)
		}
	})
}

// S1.5: a GF8 PUV result whose database write fails is answered with the protocol's failure response, never a
// success, and leaves nothing behind; the same result sent again once writes work is saved once. Runs against the
// real server and database file, with a trigger standing in for the failure.
func TestFailedResultIsNotAnsweredAsSuccess(t *testing.T) {
	dir, _ := dataDirWithPort(t)
	a := open(t, dir, true)
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer a.Stop(ctx)
	const gameEnd = `<?xml version="1.0"?><call model="C08:J:B:A:2004000000" srcid="0140010203040506070B">` +
		`<gamedata method="gameend"><shoprank point="3" shopname="TEST" pref="13"/>` +
		`<player no="0" cardid="0123456789abcdef" name="%41" color="0"><condition styles="0" hidden="0" recovery="0"/>` +
		`<puzzle no="1" flags="0" out="0"/><play time="100" nr="1" mode="1">` +
		`<stage musicid="750" musicnum="113" seq="1" flags="0" score="1000" clear="0"/></play></player></gamedata></call>`
	rows := func() (scores, profiles, shops int) {
		a.db.DB.QueryRow(`SELECT (SELECT COUNT(*) FROM gf8dm7puv_scores), (SELECT COUNT(*) FROM gf8dm7puv_card_profile),
			(SELECT COUNT(*) FROM gf8dm7puv_shops)`).Scan(&scores, &profiles, &shops)
		return
	}
	send := func() (int, string) {
		resp, err := http.Post("http://"+a.Status().Address+"/", "text/xml", strings.NewReader(gameEnd))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}

	if _, err := a.db.DB.Exec(`CREATE TRIGGER fail_scores BEFORE INSERT ON gf8dm7puv_scores
		BEGIN SELECT RAISE(ABORT, 'injected failure'); END`); err != nil {
		t.Fatal(err)
	}
	status, body := send()
	if status != http.StatusInternalServerError || !strings.Contains(body, `fault="-1"`) || strings.Contains(body, "gameend") {
		t.Errorf("failed result answered %d %s", status, body)
	}
	if s, p, sh := rows(); s+p+sh != 0 {
		t.Errorf("after the failure: %d scores, %d profiles, %d shops; want none", s, p, sh)
	}

	a.db.DB.Exec(`DROP TRIGGER fail_scores`)
	if status, body := send(); status != http.StatusOK || !strings.Contains(body, "gameend") {
		t.Errorf("retry answered %d %s", status, body)
	}
	if s, p, sh := rows(); s != 1 || p != 1 || sh != 1 {
		t.Errorf("after the retry: %d scores, %d profiles, %d shops; want one each", s, p, sh)
	}
}

// S1.5: result transactions begin with BEGIN IMMEDIATE, so simultaneous results from several cabinets wait their
// turn for the write lock instead of failing with SQLITE_BUSY; each is saved once. GF10's gameend reads before it
// writes, the case where two deferred transactions would each hold the other off.
func TestSimultaneousResultsAreAllSaved(t *testing.T) {
	dir, _ := dataDirWithPort(t)
	a := open(t, dir, true)
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer a.Stop(ctx)
	const n = 12
	var wg sync.WaitGroup
	codes := make([]int, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			body := fmt.Sprintf(`<?xml version="1.0"?><call model="D10:J:A:A:2004000000" srcid="0140010203040506070B">`+
				`<gamedata method="gameend"><id sid="SID%09d" pcbid="0140010203040506070B"/>`+
				`<shoprank point="1" shopname="TEST" pref="13"/><stagedata mode="1" nr="1"><stage no="1" netid="10"/></stagedata>`+
				`<player no="0" cardid="" name=""><play nr="1" clear="1"><stage netid="10" seqmode="1" score="1000" clear="1" skill="100"/>`+
				`</play></player></gamedata></call>`, i)
			resp, err := http.Post("http://"+a.Status().Address+"/", "text/xml", strings.NewReader(body))
			if err == nil {
				codes[i] = resp.StatusCode
				resp.Body.Close()
			}
		}()
	}
	wg.Wait()
	for i, c := range codes {
		if c != http.StatusOK {
			t.Errorf("result %d answered %d", i, c)
		}
	}
	var scores, shops int
	a.db.DB.QueryRow(`SELECT (SELECT COUNT(*) FROM gf10dm9_scores), (SELECT COUNT(*) FROM gf10dm9_shops)`).Scan(&scores, &shops)
	if scores != n || shops != n {
		t.Errorf("%d scores, %d shops; want %d each", scores, shops, n)
	}
}

// A configuration change is written beside config.yml and renamed over it; a failure before the rename leaves the
// file as it was and nothing beside it.
func TestFailedConfigWriteKeepsTheFile(t *testing.T) {
	dir, _ := dataDirWithPort(t)
	a := open(t, dir, true)
	path := filepath.Join(dir, "config.yml")
	before, _ := os.ReadFile(path)
	c, err := a.Config()
	if err != nil {
		t.Fatal(err)
	}
	s := c.Settings
	s.Port++

	configFault = func() error { return errors.New("injected failure") }
	defer func() { configFault = nil }()
	if _, err := a.UpdateSettings(c.Digest, s); err == nil || !strings.Contains(err.Error(), "injected failure") {
		t.Fatalf("update: %v", err)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(after, before) {
		t.Fatal("config.yml changed")
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".config.yml.new-*")); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}

	configFault = nil
	changed, err := a.UpdateSettings(c.Digest, s)
	if err != nil || len(changed) != 1 || changed[0] != "server.port" {
		t.Fatalf("%v %v", changed, err)
	}
	if _, err := a.UpdateSettings(c.Digest, s); !errors.Is(err, ErrConfigChanged) {
		t.Fatalf("with the old digest: %v", err)
	}
}

// A change made by something else while the new file is being prepared is kept: the file is read again just before
// it is replaced.
func TestConfigChangedDuringSaveIsKept(t *testing.T) {
	dir, _ := dataDirWithPort(t)
	a := open(t, dir, true)
	path := filepath.Join(dir, "config.yml")
	c, err := a.Config()
	if err != nil {
		t.Fatal(err)
	}
	s := c.Settings
	s.Port++

	var external []byte
	configFault = func() error {
		before, _ := os.ReadFile(path)
		external = append(before, "# changed in an editor meanwhile\r\n"...)
		return os.WriteFile(path, external, 0o600)
	}
	defer func() { configFault = nil }()
	if _, err := a.UpdateSettings(c.Digest, s); !errors.Is(err, ErrConfigChanged) {
		t.Fatalf("update: %v", err)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(after, external) {
		t.Fatalf("the change made meanwhile was overwritten:\n%s", after)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".config.yml.new-*")); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

// The game service listens on the configured loopback address, which need not be 127.0.0.1, and nowhere else.
func TestGameServiceListensOnAnotherLoopbackAddress(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.2:0")
	if err != nil {
		t.Skipf("127.0.0.2 not available here: %v", err)
	}
	ln.Close()
	dir, port := dataDirWithPort(t, `host: "127.0.0.1"`, `host: "127.0.0.2"`)
	a := open(t, dir, true)
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer a.Stop(ctx)
	if s := a.Status(); s.Address != fmt.Sprintf("127.0.0.2:%d", port) {
		t.Fatalf("address %s", s.Address)
	}
	if resp := post(t, fmt.Sprintf("127.0.0.2:%d", port), servicesGet); resp.StatusCode != http.StatusOK {
		t.Fatalf("services.get: %d", resp.StatusCode)
	}
	if c, err := net.DialTimeout("tcp4", fmt.Sprintf("127.0.0.1:%d", port), time.Second); err == nil {
		c.Close()
		t.Fatal("also answering on 127.0.0.1")
	}
}
