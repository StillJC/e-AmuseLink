package remote

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/StillJC/e-AmuseLink/internal/services_manager"
)

var now = time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

func newAuthority(t *testing.T) (*Authority, string) {
	t.Helper()
	dir := t.TempDir()
	a, created, err := OpenAuthority(dir, true, now)
	if err != nil || !created {
		t.Fatalf("authority: %v, created %v", err, created)
	}
	return a, dir
}

// clientConfig reads a credential file as a client would: its first certificate and its key are the client's
// identity, its second certificate the one authority it trusts for the server.
func clientConfig(t *testing.T, cred []byte, serverName string) *tls.Config {
	t.Helper()
	cert, err := tls.X509KeyPair(cred, cred)
	if err != nil {
		t.Fatal(err)
	}
	var certs []*x509.Certificate
	for rest := cred; ; {
		var b *pem.Block
		if b, rest = pem.Decode(rest); b == nil {
			break
		}
		if b.Type == "CERTIFICATE" {
			c, err := x509.ParseCertificate(b.Bytes)
			if err != nil {
				t.Fatal(err)
			}
			certs = append(certs, c)
		}
	}
	if len(certs) != 2 || !certs[1].IsCA || certs[0].IsCA {
		t.Fatalf("credential holds %d certificates in the wrong order", len(certs))
	}
	pool := x509.NewCertPool()
	pool.AddCert(certs[1])
	return &tls.Config{Certificates: []tls.Certificate{cert}, RootCAs: pool, ServerName: serverName,
		MinVersion: tls.VersionTLS12}
}

func TestAuthorityIsKeptAndNeverHalfReplaced(t *testing.T) {
	a, dir := newAuthority(t)
	again, created, err := OpenAuthority(dir, true, now)
	if err != nil || created || again.Fingerprint() != a.Fingerprint() {
		t.Fatalf("reopened: %v, created %v", err, created)
	}
	if _, _, err := OpenAuthority(t.TempDir(), false, now); err == nil {
		t.Fatal("a missing authority was not reported")
	}
	if err := os.Remove(filepath.Join(dir, authorityKeyFile)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := OpenAuthority(dir, true, now); err == nil || !strings.Contains(err.Error(), "half") {
		t.Fatalf("an authority without its key was replaced or not reported: %v", err)
	}
}

func TestCredentialFile(t *testing.T) {
	a, _ := newAuthority(t)
	is, err := a.IssueClient("living room", 30, now)
	if err != nil {
		t.Fatal(err)
	}
	if got := is.Client.Expires.Sub(now); got < 30*24*time.Hour-time.Second || got > 30*24*time.Hour {
		t.Fatalf("lasts %v", got)
	}
	cred := a.Credential(is, Endpoint{Names: []string{"server.lan"}, Port: 8443})
	text := string(cred[:bytes.Index(cred, []byte("-----BEGIN"))])
	for _, want := range []string{"Credential: " + is.Client.ID, "Server names: server.lan", "Port: 8443", a.Fingerprint()} {
		if !strings.Contains(text, want) {
			t.Errorf("description lacks %q", want)
		}
	}
	if strings.Contains(text, "living room") {
		t.Error("the operator's name for the client is in the file")
	}
	cfg := clientConfig(t, cred, "server.lan")
	leaf, _ := x509.ParseCertificate(cfg.Certificates[0].Certificate[0])
	if Fingerprint(leaf) != is.Client.Fingerprint || strings.Contains(leaf.Subject.CommonName, "living") {
		t.Fatal("the certificate is not the one recorded, or names the client")
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: cfg.RootCAs, CurrentTime: now,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		t.Fatal(err)
	}

	for _, bad := range []string{"", " x", "a/b", strings.Repeat("a", 41), "naïve"} {
		if _, err := a.IssueClient(bad, 30, now); err == nil {
			t.Errorf("name %q accepted", bad)
		}
	}
	for _, days := range []int{0, MaxClientDays + 1} {
		if _, err := a.IssueClient("x", days, now); err == nil {
			t.Errorf("%d days accepted", days)
		}
	}
	// Never past the authority's own end.
	late := a.Cert.NotAfter.Add(-24 * time.Hour)
	is, err = a.IssueClient("x", 30, late)
	if err != nil || !is.Client.Expires.Equal(a.Cert.NotAfter.UTC().Truncate(time.Second)) {
		t.Fatalf("near the authority's end: %v, expires %v", err, is.Client.Expires)
	}
}

func TestServerCertificateIsRenewedOnlyWhenNeeded(t *testing.T) {
	a, _ := newAuthority(t)
	names := []string{"server.lan", "192.168.1.20", "::1"}
	c, renewed, err := a.ServerCertificate(names, now)
	if err != nil || !renewed {
		t.Fatalf("first: %v %v", err, renewed)
	}
	if err := c.Leaf.VerifyHostname("192.168.1.20"); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		names   []string
		at      time.Time
		renewed bool
	}{
		{[]string{"::1", "192.168.1.20", "server.lan"}, now, false},    // same names, another order
		{names, now.Add(300 * 24 * time.Hour), false},                  // over 30 days left
		{names, now.Add(380 * 24 * time.Hour), true},                   // under 30 days left
		{[]string{"server.lan"}, now.Add(380 * 24 * time.Hour), true},  // other names
		{[]string{"server.lan"}, now.Add(380 * 24 * time.Hour), false}, // kept
	} {
		_, renewed, err := a.ServerCertificate(step.names, step.at)
		if err != nil || renewed != step.renewed {
			t.Fatalf("%v at %v: renewed %v, %v", step.names, step.at, renewed, err)
		}
	}
}

func TestRegistryKeepsRevocations(t *testing.T) {
	a, dir := newAuthority(t)
	path := filepath.Join(dir, ClientsFile)
	r, err := OpenRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	one, _ := a.IssueClient("one", 30, now)
	two, _ := a.IssueClient("two", 30, now)
	for _, is := range []Issued{one, two} {
		if err := r.Add(is.Client); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.Add(one.Client); err == nil {
		t.Fatal("a credential was recorded twice")
	}
	if _, err := r.Revoke(one.Client.ID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Revoke(one.Client.ID, now); err == nil {
		t.Fatal("revoked twice")
	}
	if _, err := r.Revoke("0000000000000000", now); err == nil {
		t.Fatal("an unknown ID was revoked")
	}

	r, err = OpenRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := r.Authorized(one.Client.Fingerprint, now); ok {
		t.Fatal("a revoked credential is authorized after reopening")
	}
	if _, ok := r.Authorized(two.Client.Fingerprint, now); !ok {
		t.Fatal("a credential was lost")
	}
	if _, ok := r.Authorized(two.Client.Fingerprint, two.Client.Expires); ok {
		t.Fatal("an expired credential is authorized")
	}
	data, _ := os.ReadFile(path)
	if bytes.Contains(data, []byte("PRIVATE")) || bytes.Contains(data, []byte("BEGIN")) {
		t.Fatal("the list holds key or certificate material")
	}

	if err := os.WriteFile(path, []byte(`{"version":1,"clients":[{"id":"x","sha256":"short"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenRegistry(path); err == nil {
		t.Fatal("a damaged list was accepted")
	}
}

// testServer runs a listener with one authorized client; handler serves its requests.
type testServer struct {
	*Server
	cred  []byte
	logs  *bytes.Buffer
	clock atomic.Pointer[time.Time]
}

func startTestServer(t *testing.T, maxConns int, handler http.Handler) *testServer {
	t.Helper()
	a, dir := newAuthority(t)
	r, err := OpenRegistry(filepath.Join(dir, ClientsFile))
	if err != nil {
		t.Fatal(err)
	}
	is, _ := a.IssueClient("test", 30, time.Now())
	if err := r.Add(is.Client); err != nil {
		t.Fatal(err)
	}
	cert, _, err := a.ServerCertificate([]string{"localhost"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ts := &testServer{cred: a.Credential(is, Endpoint{}), logs: &bytes.Buffer{}}
	start := time.Now()
	ts.clock.Store(&start)
	var mu sync.Mutex
	logger := log.New(writerFunc(func(p []byte) (int, error) { mu.Lock(); defer mu.Unlock(); return ts.logs.Write(p) }), "", 0)
	s, err := Listen(Options{Address: "127.0.0.1:0", Certificate: cert, Authority: a.Cert, Registry: r, Handler: handler,
		Logger: logger, Now: func() time.Time { return *ts.clock.Load() }, maxConnections: maxConns})
	if err != nil {
		t.Fatal(err)
	}
	ts.Server = s
	go s.Serve()
	t.Cleanup(func() { s.srv.Close() })
	return ts
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func (ts *testServer) client(t *testing.T) *http.Client {
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: clientConfig(t, ts.cred, "localhost")}}
}

func get(c *http.Client, ts *testServer) (int, error) {
	resp, err := c.Get("https://" + ts.Address() + "/")
	if err != nil {
		return 0, err
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp.StatusCode, nil
}

func TestRequestsCarryTheConnectionsCredential(t *testing.T) {
	var seen atomic.Value
	ts := startTestServer(t, 0, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Store(services_manager.Client(r.Context()))
	}))
	if status, err := get(ts.client(t), ts); err != nil || status != http.StatusOK {
		t.Fatalf("%d %v", status, err)
	}
	if id, _ := seen.Load().(string); len(id) != 16 {
		t.Fatalf("the handler saw client %q", id)
	}
}

func TestClientRateLimit(t *testing.T) {
	ts := startTestServer(t, 0, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	c := ts.client(t)
	// The clock stands still, so no allowance comes back: the burst is all there is.
	for i := 0; i < clientBurst; i++ {
		if status, err := get(c, ts); err != nil || status != http.StatusOK {
			t.Fatalf("request %d: %d %v", i, status, err)
		}
	}
	if status, err := get(c, ts); err != nil || status != http.StatusTooManyRequests {
		t.Fatalf("over the burst: %d %v", status, err)
	}
	later := ts.clock.Load().Add(time.Second)
	ts.clock.Store(&later)
	if status, err := get(c, ts); err != nil || status != http.StatusOK {
		t.Fatalf("a second later: %d %v", status, err)
	}
}

func TestClientConcurrencyLimit(t *testing.T) {
	release := make(chan struct{})
	var entered sync.WaitGroup
	entered.Add(MaxClientRequests)
	var held atomic.Int32
	ts := startTestServer(t, 0, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		// Only the first MaxClientRequests are held; requests after the release are answered at once.
		if held.Add(1) <= MaxClientRequests {
			entered.Done()
			<-release
		}
	}))
	c := ts.client(t)
	var done sync.WaitGroup
	for i := 0; i < MaxClientRequests; i++ {
		done.Add(1)
		go func() { defer done.Done(); get(c, ts) }()
	}
	entered.Wait()
	if status, err := get(c, ts); err != nil || status != http.StatusServiceUnavailable {
		t.Fatalf("over the limit: %d %v", status, err)
	}
	close(release)
	done.Wait()
	// The credential is served normally again, on new and reused connections alike, as many times as the limit.
	for i := 0; i < 2*MaxClientRequests; i++ {
		if status, err := get(c, ts); err != nil || status != http.StatusOK {
			t.Fatalf("after, request %d: %d %v", i, status, err)
		}
	}
	if a := ts.Activity(); len(a) != 1 {
		t.Fatalf("activity for %d credentials", len(a))
	} else {
		for _, ca := range a {
			if ca.Refused != 1 || ca.Requests != 3*MaxClientRequests {
				t.Fatalf("activity %+v", ca)
			}
		}
	}
}

func TestConnectionLimit(t *testing.T) {
	ts := startTestServer(t, 2, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	// Two connections that never begin a handshake hold both places.
	var idle []net.Conn
	for i := 0; i < 2; i++ {
		c, err := net.Dial("tcp", ts.Address())
		if err != nil {
			t.Fatal(err)
		}
		idle = append(idle, c)
	}
	c := ts.client(t)
	c.Timeout = 500 * time.Millisecond
	if _, err := get(c, ts); err == nil {
		t.Fatal("a third connection was served")
	}
	idle[0].Close()
	c.Timeout = 5 * time.Second
	if status, err := get(c, ts); err != nil || status != http.StatusOK {
		t.Fatalf("after one closed: %d %v", status, err)
	}
	idle[1].Close()
}

func TestFailedHandshakesAreCountedWithoutAddresses(t *testing.T) {
	ts := startTestServer(t, 0, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	// The original protocol's plain HTTP.
	resp, err := http.Post("http://"+ts.Address()+"/", "text/xml", strings.NewReader("<call/>"))
	if err == nil {
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			t.Fatal("plain HTTP was served")
		}
	}
	// TLS without a client certificate.
	noCert := clientConfig(t, ts.cred, "localhost")
	noCert.Certificates = nil
	if _, err := get(&http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: noCert}}, ts); err == nil {
		t.Fatal("a client without a certificate was served")
	}
	deadline := time.Now().Add(5 * time.Second)
	for ts.Stats().HandshakeFailures < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := ts.Stats().HandshakeFailures; n < 2 {
		t.Fatalf("%d handshake failures counted", n)
	}
	if strings.Contains(ts.logs.String(), "127.0.0.1") || strings.Count(ts.logs.String(), "TLS handshake") != 1 {
		t.Fatalf("log: %q", ts.logs.String())
	}
}

func TestLimitListenerCloseWakesAccept(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l := newLimitListener(ln, 1)
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	first, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	result := make(chan error, 1)
	go func() { _, err := l.Accept(); result <- err }()
	time.Sleep(50 * time.Millisecond)
	l.Close()
	select {
	case err := <-result:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("Accept returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Accept still waits after Close")
	}
}
