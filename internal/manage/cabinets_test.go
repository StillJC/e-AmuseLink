package manage

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/StillJC/e-AmuseLink/internal/config"
)

// Synthetic cabinets: requests in the games' form with made-up PCBIDs, not a game or a cabinet.

const inactiveAfter = config.CabinetInactiveAfter * time.Second

func syntheticPCBID(n int) string { return fmt.Sprintf("0140%012X%04X", 0xABCDEF, n) }

func cabinetCall(model, srcid string) string {
	return `<?xml version="1.0"?><call model="` + model + `" srcid="` + srcid + `"><services method="get"/></call>`
}

func (e *env) callFrom(model, srcid string) {
	e.t.Helper()
	resp, err := http.Post(fmt.Sprintf("http://127.0.0.1:%d/", e.gamePort), "text/xml", strings.NewReader(cabinetCall(model, srcid)))
	if err != nil {
		e.t.Fatal(err)
	}
	resp.Body.Close()
}

var tiles = regexp.MustCompile(`<b>(\d+)</b><span>(?:active cabinets?|inactive, seen earlier|active game generations?)</span>`)

// counts reads the section the page's script loads: active and inactive cabinets, and active generations.
func (c *client) counts() (active, inactive, generations, part string) {
	c.e.t.Helper()
	resp, part := c.get("/api/cabinets")
	m := tiles.FindAllStringSubmatch(part, -1)
	if resp.StatusCode != http.StatusOK || len(m) != 3 {
		c.e.t.Fatalf("/api/cabinets: %d\n%s", resp.StatusCode, part)
	}
	return m[0][1], m[1][1], m[2][1], part
}

func (c *client) expect(when, active, inactive, generations string) string {
	c.e.t.Helper()
	a, i, g, part := c.counts()
	if a != active || i != inactive || g != generations {
		c.e.t.Fatalf("%s: %s active, %s inactive, %s generations; want %s, %s, %s\n%s", when, a, i, g, active, inactive, generations, part)
	}
	if _, body := c.get("/api/status"); !strings.Contains(body, `"cabinets":"`+active+`"`) {
		c.e.t.Fatalf("%s: the Overview's count is not %s: %s", when, active, body)
	}
	return part
}

func TestCabinetsBecomeInactiveAndActiveAgain(t *testing.T) {
	e := newEnv(t, true)
	c := e.signIn()
	c.expect("before any request", "0", "0", "0")

	gf11, dm10, gf10, dm9 := syntheticPCBID(1), syntheticPCBID(2), syntheticPCBID(3), syntheticPCBID(4)
	e.callFrom("D39:J:A:A:2004082500", gf11)
	e.callFrom("D40:J:A:A:2004082500", dm10)
	e.callFrom("D10:J:A:A:2004000000", gf10)
	e.callFrom("D09:J:A:A:2004000000", dm9)
	e.callFrom("D39:J:A:A:2004082500", syntheticPCBID(5)) // a second GF11 cabinet
	part := c.expect("two generations", "5", "0", "2")
	gen10 := strings.Index(part, "GuitarFreaks 10th Mix / DrumMania 9th Mix")
	gen11 := strings.Index(part, "GuitarFreaks 11th Mix / DrumMania 10th Mix")
	if gen10 < 0 || gen11 < gen10 || strings.Count(part, "D39:J:A:A") != 2 {
		t.Fatalf("grouping:\n%s", part)
	}

	// One second before the time, still active; at it, inactive. GF10 alone sends another request.
	e.clock.advance(inactiveAfter - time.Second)
	c.expect("just before the time", "5", "0", "2")
	e.callFrom("D10:J:A:A:2004000000", gf10)
	e.clock.advance(time.Second)
	part = c.expect("at the time", "1", "4", "1")
	if strings.Count(part, "seen-inactive") != 4 || strings.Count(part, "seen-active") != 1 {
		t.Fatalf("status column:\n%s", part)
	}

	e.callFrom("D39:J:A:A:2004082500", gf11)
	c.expect("after GF11's next request", "2", "3", "2")
}

func TestCabinetsAreNotActiveWhileTheServiceIsStopped(t *testing.T) {
	e := newEnv(t, true)
	c := e.signIn()
	e.callFrom("D39:J:A:A", syntheticPCBID(1))
	c.expect("running", "1", "0", "1")

	c.post("/service/stop", nil)
	if part := c.expect("stopped", "0", "1", "0"); !strings.Contains(part, "The game service is stopped, so no cabinet is active") {
		t.Fatalf("stopped:\n%s", part)
	}
	// Started again, a cabinet is active once it sends a request to the service that runs now, not before.
	e.clock.advance(time.Second)
	c.post("/service/start", nil)
	c.expect("started again", "0", "1", "0")
	e.callFrom("D39:J:A:A", syntheticPCBID(1))
	c.expect("seen again", "1", "0", "1")
}

func TestOnlyCabinetsOfServedGamesAreCounted(t *testing.T) {
	e := newEnv(t, true)
	c := e.signIn()
	e.callFrom("D39:J:A:A", "PLAYERNAME-0123")
	e.callFrom("Z99:J:A:A", syntheticPCBID(1))
	e.callFrom("D39:evil&lt;script&gt;:A:A", syntheticPCBID(2))
	part := c.expect("requests that are not cabinets'", "0", "0", "0")
	for _, bad := range []string{"PLAYERNAME", "script", "evil"} {
		if strings.Contains(part, bad) {
			t.Errorf("shows %q", bad)
		}
	}
	for _, want := range []string{"Other requests", "not a PCBID", "Not a game e-AmuseLink serves", "unrecognized model"} {
		if !strings.Contains(part, want) {
			t.Errorf("lacks %q", want)
		}
	}
}

func remoteTLS(t *testing.T, cred []byte) *http.Client {
	t.Helper()
	cert, err := tls.X509KeyPair(cred, cred)
	if err != nil {
		t.Fatal(err)
	}
	pool, n := x509.NewCertPool(), 0
	for b, rest := pem.Decode(cred); b != nil; b, rest = pem.Decode(rest) {
		if b.Type != "CERTIFICATE" {
			continue
		}
		if n++; n == 2 { // the authority's
			ca, err := x509.ParseCertificate(b.Bytes)
			if err != nil {
				t.Fatal(err)
			}
			pool.AddCert(ca)
		}
	}
	return &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{
		Certificates: []tls.Certificate{cert}, RootCAs: pool, ServerName: "127.0.0.1", MinVersion: tls.VersionTLS12}}}
}

// The same reported PCBID from this computer and through two remote clients is three cabinets; two cabinets behind
// one client are two. A client is shown by its registered name.
func TestRemoteCabinetsAreShownByClient(t *testing.T) {
	port := freePort(t)
	e := newEnvWith(t, true, fmt.Sprintf("\nremote:\n  enabled: true\n  host: \"127.0.0.1\"\n  port: %d\n  names: [\"127.0.0.1\"]\n", port))
	c := e.signIn()
	send := func(h *http.Client, model, srcid string) {
		t.Helper()
		resp, err := h.Post(fmt.Sprintf("https://127.0.0.1:%d/", port), "text/xml", strings.NewReader(cabinetCall(model, srcid)))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("remote request: %d", resp.StatusCode)
		}
	}
	first, cred1, err := e.a.AuthorizeRemote("harbour arcade", 30)
	if err != nil {
		t.Fatal(err)
	}
	second, cred2, err := e.a.AuthorizeRemote("den", 30)
	if err != nil {
		t.Fatal(err)
	}
	h1, h2 := remoteTLS(t, cred1), remoteTLS(t, cred2)
	same := syntheticPCBID(1)
	e.callFrom("D39:J:A:A", same)
	send(h1, "D39:J:A:A", same)
	send(h2, "D39:J:A:A", same)
	send(h1, "D39:J:A:A", syntheticPCBID(2))
	send(h1, "D09:J:A:A", syntheticPCBID(3))

	part := c.expect("local and remote", "5", "0", "2")
	if strings.Count(part, "Remote: harbour arcade") != 3 || strings.Count(part, "Remote: den") != 1 ||
		strings.Count(part, "<td>Local</td>") != 1 || strings.Contains(part, "(revoked)") {
		t.Fatalf("connections:\n%s", part)
	}
	for _, secret := range []string{same, syntheticPCBID(2), syntheticPCBID(3), first.Fingerprint, "BEGIN", c.csrf} {
		if strings.Contains(part, secret) {
			t.Error("shows a whole PCBID, a fingerprint, key material or a token")
		}
	}

	// Refreshing with remote cabinets present reads the credentials list and writes nothing.
	unchanged := func(when string, before string) {
		t.Helper()
		for i := 0; i < 20; i++ {
			c.counts()
			c.get("/cabinets")
			c.get("/api/status")
		}
		if after := files(t, e.dir); after != before {
			t.Fatalf("%s: the data folder changed from\n%s\nto\n%s", when, before, after)
		}
	}
	unchanged("authorized", files(t, e.dir))

	// Revoked: inactive at once, on the page, in its totals and on the Overview; the generation that only that
	// client's cabinet played is no longer active. What was seen of them stays.
	if _, err := e.a.RevokeRemote(first.ID); err != nil {
		t.Fatal(err)
	}
	part = c.expect("after revoking", "2", "3", "1")
	if strings.Count(part, "(revoked)") != 3 || strings.Count(part, "Remote: harbour arcade") != 3 ||
		!strings.Contains(part, "2 active, 2 inactive") || !strings.Contains(part, "0 active, 1 inactive") {
		t.Fatalf("after revoking:\n%s", part)
	}
	if _, home := c.get("/"); !strings.Contains(home, `data-field="cabinets">2</a>`) {
		t.Fatal("the Overview's count differs")
	}
	unchanged("revoked", files(t, e.dir))

	// A revocation that could not be saved is not saved, or recovered, by looking at the page.
	block := filepath.Join(e.dir, "remote", "clients.json.new")
	if err := os.MkdirAll(filepath.Join(block, "held"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := e.a.RevokeRemote(second.ID); err == nil {
		t.Fatal("the revocation was saved")
	}
	c.expect("after an unsaved revocation", "1", "4", "1")
	if err := os.RemoveAll(block); err != nil {
		t.Fatal(err)
	}
	unchanged("unsaved", files(t, e.dir))
	if ids, err := e.a.RemoteUnsaved(); err == nil || len(ids) != 1 {
		t.Fatalf("refreshing saved the revocation: %v %v", ids, err)
	}
}

// files returns every file under dir with its contents' hash. Not sizes and times from the folder: Windows brings those
// of an open file, such as the log, up to date only later.
func files(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		b.WriteString(p)
		if !d.IsDir() {
			if data, err := os.ReadFile(p); err == nil { // the lock file cannot be read on Windows
				fmt.Fprintf(&b, " %x", sha256.Sum256(data))
			}
		}
		b.WriteByte('\n')
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestRefreshingCabinetsWritesNothing(t *testing.T) {
	e := newEnv(t, true)
	c := e.signIn()
	e.callFrom("D39:J:A:A", syntheticPCBID(1))
	before, requests := files(t, e.dir), e.a.Status().Requests
	for i := 0; i < 50; i++ {
		c.counts()
		c.get("/cabinets")
	}
	if after := files(t, e.dir); after != before {
		t.Fatalf("the data folder changed from\n%s\nto\n%s", before, after)
	}
	if n := e.a.Status().Requests; n != requests {
		t.Fatalf("%d requests counted, %d before", n, requests)
	}
	for _, method := range []string{"POST", "PUT", "DELETE"} {
		if resp, _ := e.do(method, "/api/cabinets", url.Values{}, map[string]string{"Cookie": c.cookie, "Origin": e.base}); resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s: %d", method, resp.StatusCode)
		}
	}
}

// The page and the section it reloads are the same template, whole on their own, and safe while cabinets send.
func TestCabinetsPageWhileCabinetsSend(t *testing.T) {
	e := newEnv(t, true)
	c := e.signIn()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				body := strings.NewReader(cabinetCall("D40:J:A:A", syntheticPCBID(i)))
				if resp, err := http.Post(fmt.Sprintf("http://127.0.0.1:%d/", e.gamePort), "text/xml", body); err == nil {
					resp.Body.Close()
				} else {
					t.Error(err)
				}
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				if resp, _ := c.get("/api/cabinets"); resp.StatusCode != http.StatusOK {
					t.Errorf("status %d", resp.StatusCode)
				}
			}
		}()
	}
	wg.Wait()
	part := c.expect("after", "8", "0", "1")
	_, page := c.get("/cabinets")
	if !strings.Contains(page, strings.TrimSpace(part)) || !strings.Contains(page, `data-fragment="/api/cabinets"`) {
		t.Fatal("the page does not hold the section as its script would load it")
	}
	if bytes.Contains([]byte(part), []byte("<script")) || strings.Contains(part, "<html") {
		t.Fatal("the section is not a fragment")
	}
}
