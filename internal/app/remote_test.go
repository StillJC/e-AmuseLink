package app

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/StillJC/e-AmuseLink/internal/remote"
	"github.com/StillJC/e-AmuseLink/utils/arc4"
)

// The remote listener, over the real game service, with synthetic credentials made for each test. The client side is
// what any TLS client does with a credential file: no part of it is e-AmuseLink's.

const updateFile = "/updates/data.bin"

// remoteDataDir writes a configuration with the remote listener on a free loopback port, names localhost and
// 127.0.0.1, and one static update file of size bytes. It returns the folder, the remote port and the file.
func remoteDataDir(t *testing.T, size int) (string, int, []byte) {
	t.Helper()
	remotePort := freePort(t)
	dir, _ := dataDirWithPort(t, "static:\n  expose_folders: false\n", fmt.Sprintf(`static:
  expose_folders: false
  folder:
    - path: "/updates/"
      datapath: "updates"
      filelist: "updates/files.json"
remote:
  enabled: true
  host: "127.0.0.1"
  port: %d
  names: ["localhost", "127.0.0.1"]
`, remotePort))
	data := make([]byte, size)
	rand.Read(data)
	if err := os.MkdirAll(filepath.Join(dir, "updates"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "updates", "data.bin"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "updates", "files.json"), []byte(`{"files":[{"path":"data.bin"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, remotePort, data
}

type remoteFixture struct {
	a     *App
	dir   string
	addr  string // the remote listener
	cred  []byte
	id    string
	file  []byte
	start uint64 // requests counted when the fixture was ready
}

func startRemote(t *testing.T) *remoteFixture {
	t.Helper()
	dir, port, file := remoteDataDir(t, 3<<20)
	a := open(t, dir, true)
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Stop(ctx) })
	st := a.Status()
	if !st.Remote.Enabled || st.Remote.Address != fmt.Sprintf("127.0.0.1:%d", port) {
		t.Fatalf("remote status %+v", st.Remote)
	}
	c, cred, err := a.AuthorizeRemote("test client", 30)
	if err != nil {
		t.Fatal(err)
	}
	return &remoteFixture{a: a, dir: dir, addr: st.Remote.Address, cred: cred, id: c.ID, file: file, start: a.Status().Requests}
}

// tlsConfig reads a credential file as a client does: its first certificate and its key are the client's, its second
// certificate the one authority trusted for the server.
func tlsConfig(t *testing.T, cred []byte, serverName string) *tls.Config {
	t.Helper()
	cert, err := tls.X509KeyPair(cred, cred)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	n := 0
	for rest := cred; ; {
		var b *pem.Block
		if b, rest = pem.Decode(rest); b == nil {
			break
		}
		if b.Type == "CERTIFICATE" {
			if n++; n == 2 {
				c, err := x509.ParseCertificate(b.Bytes)
				if err != nil {
					t.Fatal(err)
				}
				pool.AddCert(c)
			}
		}
	}
	return &tls.Config{Certificates: []tls.Certificate{cert}, RootCAs: pool, ServerName: serverName, MinVersion: tls.VersionTLS12}
}

func httpsClient(cfg *tls.Config) *http.Client {
	return &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: cfg}}
}

// send posts a game request and returns status, headers and body, or the error.
func send(c *http.Client, url string, body []byte, headers map[string]string) (int, http.Header, []byte, error) {
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("Content-Type", "text/xml")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, b, err
}

func gameCall(model, body string) []byte {
	return []byte(`<?xml version="1.0"?><call model="` + model + `:2004000000" srcid="0140010203040506070B">` + body + `</call>`)
}

// lz77 encodes data as the games' compression does, with literals only: each flag byte announces eight literals,
// and a reference to offset 0 ends the data.
func lz77(data []byte) []byte {
	var out []byte
	for len(data) >= 8 {
		out = append(out, 0xff)
		out = append(out, data[:8]...)
		data = data[8:]
	}
	out = append(out, byte(1<<len(data)-1))
	out = append(out, data...)
	return append(out, 0, 0)
}

func TestStandaloneIsUnchangedWithRemoteOff(t *testing.T) {
	a := startService(t)
	st := a.Status()
	if st.Remote.Enabled || st.Remote.Address != "" {
		t.Fatalf("remote status %+v", st.Remote)
	}
	if resp := post(t, st.Address, servicesGet); resp.StatusCode != http.StatusOK {
		t.Fatalf("local services.get answered %d", resp.StatusCode)
	}
	if _, err := os.Stat(filepath.Join(st.DataDir, remote.Dir)); !os.IsNotExist(err) {
		t.Fatalf("the remote folder was made with remote connections off: %v", err)
	}
}

func TestRemoteGameplay(t *testing.T) {
	f := startRemote(t)
	c := httpsClient(tlsConfig(t, f.cred, "localhost"))
	local := &http.Client{Timeout: 10 * time.Second}
	remoteURL, localURL := "https://"+f.addr+"/", "http://"+f.a.Status().Address+"/"

	// Service discovery: the same answer as on this computer, with the same advertised address. The address a
	// client connects to is not what games are told.
	get := []byte(servicesGet)
	rs, _, rb, err := send(c, remoteURL, get, nil)
	if err != nil || rs != http.StatusOK {
		t.Fatalf("remote services.get: %d %v", rs, err)
	}
	ls, _, lb, _ := send(local, localURL, get, nil)
	if ls != http.StatusOK || !sameAnswer(rb, lb) || !bytes.Contains(rb, []byte("http://192.168.50.1/")) {
		t.Fatalf("remote and local services.get differ, or the advertised address changed")
	}

	// The original framing: RC4 under X-Eamuse-Info and lz77 compression, answered in kind, byte for byte as locally.
	const info = "1-0123abcd-ef01"
	framed := lz77(get)
	if err := arc4.XORKeyStream("0123abcdef01", framed); err != nil {
		t.Fatal(err)
	}
	headers := map[string]string{"X-Eamuse-Info": info, "X-Compress": "lz77"}
	rs, rh, rb, err := send(c, remoteURL, framed, headers)
	ls, lh, lb, _ := send(local, localURL, framed, headers)
	plain, lplain := append([]byte(nil), rb...), append([]byte(nil), lb...)
	arc4.XORKeyStream("0123abcdef01", plain)
	arc4.XORKeyStream("0123abcdef01", lplain)
	if err != nil || rs != http.StatusOK || ls != http.StatusOK || !sameAnswer(plain, lplain) ||
		!bytes.Contains(plain, []byte("<services")) || rh.Get("X-Eamuse-Info") != info || lh.Get("X-Eamuse-Info") != info {
		t.Fatalf("framed request: remote %d %v, local %d, same answer %v", rs, err, ls, sameAnswer(plain, lplain))
	}

	// A new card registers, returns, and sends a result, as on GF11.
	model := "D39:J:A:A"
	gamedata := func(body string) string {
		t.Helper()
		s, _, b, err := send(c, remoteURL, gameCall(model, body), nil)
		if err != nil || s != http.StatusOK || !bytes.Contains(b, []byte("<gamedata")) {
			t.Fatalf("%.40s: %d %v", body, s, err)
		}
		return string(b)
	}
	chk := `<gamedata method="cardcheck"><card id="00000000000000d1"/></gamedata>`
	if st := attr(t, statusAttr, gamedata(chk)); st != "1" {
		t.Fatalf("new card status %s", st)
	}
	gdid := attr(t, gdidAttr, gamedata(`<gamedata method="cardregist"><card id="00000000000000d1" irid="`+sharedIRID+
		`" name="A" pass="1234" type="0" update="1" pazzleno="0" recovery="0"/></gamedata>`))
	gamedata(gameEnd(gdid))
	if reply := gamedata(chk); attr(t, statusAttr, reply) != "2" || attr(t, gdidAttr, reply) != gdid {
		t.Fatal("the card does not return as the same player")
	}
	if n := f.a.count(t, "SELECT COUNT(*) FROM gf11dm10_scores WHERE game_type = 0 AND gdid = ?", gdid); n != 1 {
		t.Fatalf("%d results saved, want 1", n)
	}
	// binary.get, as the games call it.
	if s, _, _, err := send(c, remoteURL, gameCall(model, `<binary method="get"/>`), nil); err != nil || s != http.StatusOK {
		t.Fatalf("binary.get: %d %v", s, err)
	}

	// The update file, whole, over the remote listener as locally.
	for _, url := range []string{"https://" + f.addr + updateFile, "http://" + f.a.Status().Address + updateFile} {
		cl := local
		if strings.HasPrefix(url, "https") {
			cl = c
		}
		resp, err := cl.Get(url)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !bytes.Equal(b, f.file) {
			t.Fatalf("%s: %d, %d of %d bytes", url, resp.StatusCode, len(b), len(f.file))
		}
	}

	// What a client puts in its request does not change who the server thinks it is.
	spoof := map[string]string{"X-Forwarded-For": "10.0.0.9", "Forwarded": "for=10.0.0.9", "X-Real-IP": "10.0.0.9",
		"X-Client-Cert": "spoofed", "X-Eamuse-Client": "0000000000000000", "X-Ssl-Client-Verify": "SUCCESS"}
	if s, _, _, err := send(c, remoteURL, get, spoof); err != nil || s != http.StatusOK {
		t.Fatalf("with spoofed headers: %d %v", s, err)
	}
	for _, cab := range f.a.Status().Cabinets {
		if cab.Model == "C39:J:A:A" && cab.Client != f.id && cab.Client != "" || cab.Model == "D39:J:A:A" && cab.Client != f.id {
			t.Fatalf("cabinet %s recorded via %q, want %q or this computer", cab.Model, cab.Client, f.id)
		}
	}
	clients, err := f.a.RemoteClients()
	if err != nil || len(clients) != 1 || clients[0].Requests < 8 || clients[0].LastSeen.IsZero() {
		t.Fatalf("activity %+v %v", clients, err)
	}
	// The log names the credential, never key or certificate material.
	logs := strings.Join(f.a.RecentLogs(), "\n")
	if !strings.Contains(logs, "remote client "+f.id) || strings.Contains(logs, "PRIVATE") || strings.Contains(logs, "BEGIN") {
		t.Fatal("the log does not name the credential, or holds key material")
	}
}

func gameEnd(gdid string) string {
	return `<gamedata method="gameend"><id sid="SID000000001" pcbid="0140010203040506070B"/>` +
		`<stagedata mode="1" nr="1"><stage no="1" netid="10"/></stagedata>` + shopRank + `<player no="0" gdid="` + gdid +
		`" name="A"><play clear="1"><stage no="1" seqmode="1" flags="0" perc="50" score="1000" clear="1" skill="120" combo="10"/>` +
		`</play></player></gamedata>`
}

// rawExchange writes request bytes on conn and reads until the server closes it.
func rawExchange(t *testing.T, conn net.Conn, request []byte) []byte {
	t.Helper()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := conn.Write(request); err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("reading until the server closed: %v", err)
	}
	return b
}

var (
	dateHeader   = regexp.MustCompile(`(?m)^Date: .*\r\n`)
	servicesItem = regexp.MustCompile(`<item [^>]*></item>`)
)

// sameAnswer compares two answers byte for byte, except for the order of services.get's items, which eamold lists in
// Go map order: it differs from one request to the next on this computer too.
func sameAnswer(a, b []byte) bool {
	norm := func(x []byte) string {
		items := servicesItem.FindAllString(string(x), -1)
		slices.Sort(items)
		return servicesItem.ReplaceAllString(string(x), "") + strings.Join(items, "")
	}
	return len(a) == len(b) && norm(a) == norm(b)
}

// A cabinet's own HTTP/1.0 request, carried unchanged inside TLS, is answered exactly as on this computer, and the
// connection then closes, as the games expect. HTTP/1.1 keeps the connection.
func TestRemoteCarriesLegacyHTTPUnchanged(t *testing.T) {
	f := startRemote(t)
	cfg := tlsConfig(t, f.cred, "localhost")
	body := []byte(servicesGet)
	request := append([]byte(fmt.Sprintf("POST / HTTP/1.0\r\nHost: 192.168.50.1\r\nContent-Type: text/xml\r\n"+
		"Content-Length: %d\r\n\r\n", len(body))), body...)

	tc, err := tls.Dial("tcp", f.addr, cfg)
	if err != nil {
		t.Fatal(err)
	}
	remoteReply := rawExchange(t, tc, request)
	tc.Close()
	lc, err := net.Dial("tcp4", f.a.Status().Address)
	if err != nil {
		t.Fatal(err)
	}
	localReply := rawExchange(t, lc, request)
	lc.Close()
	if !bytes.HasPrefix(remoteReply, []byte("HTTP/1.")) || !bytes.Contains(remoteReply, []byte(" 200 OK\r\n")) {
		t.Fatalf("remote HTTP/1.0 reply: %.60q", remoteReply)
	}
	if !sameAnswer(dateHeader.ReplaceAll(remoteReply, nil), dateHeader.ReplaceAll(localReply, nil)) {
		t.Fatalf("remote and local HTTP/1.0 replies differ:\n%q\n%q", remoteReply, localReply)
	}

	// The update file by HTTP/1.0: complete, with its length.
	tc, err = tls.Dial("tcp", f.addr, cfg)
	if err != nil {
		t.Fatal(err)
	}
	reply := rawExchange(t, tc, []byte("GET "+updateFile+" HTTP/1.0\r\nHost: 192.168.50.1\r\n\r\n"))
	tc.Close()
	resp, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(reply)), nil)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || resp.ContentLength != int64(len(f.file)) || !bytes.Equal(got, f.file) {
		t.Fatalf("update file by HTTP/1.0: %d, length %d, %d bytes", resp.StatusCode, resp.ContentLength, len(got))
	}

	// HTTP/1.1: two requests on one connection.
	c := httpsClient(cfg)
	reused := 0
	for i := 0; i < 2; i++ {
		req, _ := http.NewRequest(http.MethodPost, "https://"+f.addr+"/", bytes.NewReader(body))
		req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
			GotConn: func(info httptrace.GotConnInfo) {
				if info.Reused {
					reused++
				}
			}}))
		resp, err := c.Do(req)
		if err != nil || resp.StatusCode != http.StatusOK || resp.ProtoMajor != 1 || resp.ProtoMinor != 1 {
			t.Fatalf("HTTP/1.1 request %d: %v %v", i, resp, err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	if reused != 1 {
		t.Fatalf("HTTP/1.1 connection reused %d times, want 1", reused)
	}

	// ALPN: a client may offer http/1.0 or http/1.1, or nothing; HTTP/2 alone is refused.
	for _, protos := range [][]string{{"http/1.0"}, {"http/1.1"}, nil, {"h2", "http/1.1"}} {
		p := cfg.Clone()
		p.NextProtos = protos
		conn, err := tls.Dial("tcp", f.addr, p)
		if err != nil {
			t.Fatalf("ALPN %v refused: %v", protos, err)
		}
		if got := conn.ConnectionState().NegotiatedProtocol; got == "h2" {
			t.Fatalf("ALPN %v negotiated h2", protos)
		}
		conn.Close()
	}
	p := cfg.Clone()
	p.NextProtos = []string{"h2"}
	if conn, err := tls.Dial("tcp", f.addr, p); err == nil {
		conn.Close()
		t.Fatal("a client offering only h2 was accepted")
	}
}

func TestRemoteRefusesWhatIsNotAuthorized(t *testing.T) {
	f := startRemote(t)
	good := tlsConfig(t, f.cred, "localhost")
	url := "https://" + f.addr + "/"
	body := []byte(servicesGet)

	// Another server's credential, and one from this server's authority that was never recorded.
	otherDir, _, _ := remoteDataDir(t, 1)
	other := open(t, otherDir, true)
	_, otherCred, err := other.AuthorizeRemote("elsewhere", 30)
	if err != nil {
		t.Fatal(err)
	}
	auth, _, err := remote.OpenAuthority(filepath.Join(f.dir, remote.Dir), false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	unrecorded, err := auth.IssueClient("unrecorded", 30, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// An expired credential, recorded as issued three days ago for one day.
	expired, err := auth.IssueClient("expired", 1, time.Now().Add(-72*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	f.a.remoteMu.Lock()
	err = f.a.registry.Add(expired.Client)
	f.a.remoteMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	noCert := good.Clone()
	noCert.Certificates = nil
	otherCfg := tlsConfig(t, otherCred, "localhost")
	otherCfg.RootCAs = good.RootCAs // trusts this server, presents another's credential
	trustsOther := tlsConfig(t, otherCred, "localhost")
	trustsOther.Certificates = good.Certificates // this server's credential, but trusts the other authority
	wrongName := good.Clone()
	wrongName.ServerName = "server.example"

	for name, cfg := range map[string]*tls.Config{
		"no certificate":              noCert,
		"another server's credential": otherCfg,
		"unrecorded credential":       tlsConfig(t, auth.Credential(unrecorded, remote.Endpoint{}), "localhost"),
		"expired credential":          tlsConfig(t, auth.Credential(expired, remote.Endpoint{}), "localhost"),
		"server not trusted":          trustsOther,
		"server name not certified":   wrongName,
	} {
		if s, _, _, err := send(httpsClient(cfg), url, body, nil); err == nil {
			t.Errorf("%s: answered %d", name, s)
		}
	}
	// The address the certificate names is checked too.
	byIP := good.Clone()
	byIP.ServerName = "127.0.0.1"
	if s, _, _, err := send(httpsClient(byIP), url, body, nil); err != nil || s != http.StatusOK {
		t.Fatalf("by certified address: %d %v", s, err)
	}

	// The original protocol's plain HTTP is not served on the remote port.
	if s, _, b, err := send(&http.Client{Timeout: 5 * time.Second}, "http://"+f.addr+"/", body, nil); err == nil &&
		(s == http.StatusOK || bytes.Contains(b, []byte("<response"))) {
		t.Fatalf("plain HTTP answered %d", s)
	}

	if got := f.a.Status().Requests - f.start; got != 1 {
		t.Fatalf("%d requests reached the services, want 1 (the one by address)", got)
	}
	st := f.a.Status().Remote
	if st.HandshakeFailures < 6 || st.NotAuthorized < 1 {
		t.Fatalf("refusals counted: %+v", st)
	}

	// The management page is not on the remote listener, whatever the client asks for.
	c := httpsClient(good)
	for _, r := range []struct{ method, path string }{{"GET", "/"}, {"GET", "/login"}, {"GET", "/api/status"},
		{"GET", "/remote"}, {"POST", "/service/stop"}, {"POST", "/remote/revoke"}, {"POST", "/shutdown"}} {
		req, _ := http.NewRequest(r.method, "https://"+f.addr+r.path, strings.NewReader("csrf=x"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if r.path == "/" && r.method == "POST" || resp.StatusCode == http.StatusOK || bytes.Contains(b, []byte("<html")) {
			t.Fatalf("%s %s answered %d", r.method, r.path, resp.StatusCode)
		}
	}
	if f.a.Status().State != Running {
		t.Fatal("the game service stopped")
	}

	// Malformed and oversized requests are refused, and the client is served afterwards.
	if s, _, _, err := send(c, url, []byte("<call model="), nil); err != nil || s != http.StatusBadRequest {
		t.Fatalf("malformed: %d %v", s, err)
	}
	if s, _, _, err := send(c, url, bytes.Repeat([]byte("a"), 2<<20), nil); err == nil && s != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized: %d", s)
	}
	if s, _, _, err := send(httpsClient(good), url, body, nil); err != nil || s != http.StatusOK {
		t.Fatalf("after refusals: %d %v", s, err)
	}
}

func TestRemoteRevocation(t *testing.T) {
	f := startRemote(t)
	bc, bcred, err := f.a.AuthorizeRemote("second client", 30)
	if err != nil {
		t.Fatal(err)
	}
	url := "https://" + f.addr + "/"
	body := []byte(servicesGet)
	a1, b1 := httpsClient(tlsConfig(t, f.cred, "localhost")), httpsClient(tlsConfig(t, bcred, "localhost"))
	if s, _, _, err := send(a1, url, body, nil); err != nil || s != http.StatusOK {
		t.Fatalf("before: %d %v", s, err)
	}

	// Revoked: the connection already open is refused its next request, and no new connection is accepted.
	if _, err := f.a.RevokeRemote(f.id); err != nil {
		t.Fatal(err)
	}
	reused := false
	req, _ := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) { reused = info.Reused }}))
	resp, err := a1.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !reused || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("open connection (reused %v) answered %d", reused, resp.StatusCode)
	}
	if s, _, _, err := send(httpsClient(tlsConfig(t, f.cred, "localhost")), url, body, nil); err == nil {
		t.Fatalf("new connection with a revoked credential answered %d", s)
	}
	// The other client is not affected.
	if s, _, _, err := send(b1, url, body, nil); err != nil || s != http.StatusOK {
		t.Fatalf("other client: %d %v", s, err)
	}

	// Kept across a restart, and across restoring a database backup made before the revocation: the list is not in
	// the database.
	if err := f.a.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	backup, err := f.a.Backup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.Restore(ctx, backup); err != nil {
		t.Fatal(err)
	}
	if err := f.a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if s, _, _, err := send(httpsClient(tlsConfig(t, f.cred, "localhost")), url, body, nil); err == nil {
		t.Fatalf("revoked credential accepted after restart and restore: %d", s)
	}
	if s, _, _, err := send(httpsClient(tlsConfig(t, bcred, "localhost")), url, body, nil); err != nil || s != http.StatusOK {
		t.Fatalf("second client after restart: %d %v", s, err)
	}
	clients, _ := f.a.RemoteClients()
	if len(clients) != 2 || clients[0].ID != bc.ID || clients[0].State != "authorized" || clients[1].State != "revoked" {
		t.Fatalf("list %+v", clients)
	}
	// Renewal is a new credential for the same client: the revoked one stays revoked.
	if _, _, err := f.a.AuthorizeRemote("test client", 30); err != nil {
		t.Fatal(err)
	}
}

func TestRemoteClientsAreLimitedSeparately(t *testing.T) {
	dir, _, _ := remoteDataDir(t, 1)
	a := open(t, dir, true)
	release := make(chan struct{})
	held := make(chan struct{}, 64)
	a.wrapHandler = func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Test-Hold") != "" {
				held <- struct{}{}
				<-release
			}
			h.ServeHTTP(w, r)
		})
	}
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Stop(ctx) })
	_, credA, _ := a.AuthorizeRemote("a", 30)
	_, credB, _ := a.AuthorizeRemote("b", 30)
	url := "https://" + a.Status().Remote.Address + "/"
	body := []byte(servicesGet)
	ca, cb := httpsClient(tlsConfig(t, credA, "localhost")), httpsClient(tlsConfig(t, credB, "localhost"))

	var wg sync.WaitGroup
	for i := 0; i < remote.MaxClientRequests; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if s, _, _, err := send(ca, url, body, map[string]string{"X-Test-Hold": "1"}); err != nil || s != http.StatusOK {
				t.Errorf("held request: %d %v", s, err)
			}
		}()
	}
	for i := 0; i < remote.MaxClientRequests; i++ {
		<-held
	}
	if s, _, _, err := send(ca, url, body, nil); err != nil || s != http.StatusServiceUnavailable {
		t.Fatalf("client a over its limit: %d %v", s, err)
	}
	if s, _, _, err := send(cb, url, body, nil); err != nil || s != http.StatusOK {
		t.Fatalf("client b while a is at its limit: %d %v", s, err)
	}
	close(release)
	wg.Wait()
	if s, _, _, err := send(ca, url, body, nil); err != nil || s != http.StatusOK {
		t.Fatalf("client a after: %d %v", s, err)
	}
}

// A connection lost after a result was sent: the server saves it at most once and never repeats it; the client
// reconnects and continues. Whether to send it again is the client's decision (see docs/REMOTE_CLIENT.md): the server has no
// identity by which to recognize a repeat.
func TestRemoteInterruptedResultIsSavedOnce(t *testing.T) {
	f := startRemote(t)
	cfg := tlsConfig(t, f.cred, "localhost")
	c := httpsClient(cfg)
	url := "https://" + f.addr + "/"
	model := "D39:J:A:A"
	s, _, reply, err := send(c, url, gameCall(model, `<gamedata method="cardregist"><card id="00000000000000d2" irid="`+
		sharedIRID+`" name="A" pass="1234" type="0" update="1" pazzleno="0" recovery="0"/></gamedata>`), nil)
	if err != nil || s != http.StatusOK {
		t.Fatalf("cardregist: %d %v", s, err)
	}
	gdid := attr(t, gdidAttr, string(reply))
	before := f.a.Status().Requests

	body := gameCall(model, gameEnd(gdid))
	conn, err := tls.Dial("tcp", f.addr, cfg)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(conn, "POST / HTTP/1.0\r\nContent-Type: text/xml\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
	conn.Close() // before any answer

	deadline := time.Now().Add(5 * time.Second)
	for f.a.Status().Requests == before && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	// The result is written under the request's context (S1.5): when the connection is gone before the write commits,
	// the transaction is rolled back whole; once committed, it stays. Either way, never twice and never in part.
	scores := f.a.count(t, "SELECT COUNT(*) FROM gf11dm10_scores WHERE game_type = 0 AND gdid = ?", gdid)
	if scores > 1 {
		t.Fatalf("%d results saved, want at most 1", scores)
	}
	t.Logf("interrupted result saved %d time(s)", scores)
	if s, _, _, err := send(httpsClient(cfg), url, []byte(servicesGet), nil); err != nil || s != http.StatusOK {
		t.Fatalf("after reconnecting: %d %v", s, err)
	}
	// Sent again on a new connection and answered, it is saved once more: the server does not retry or deduplicate.
	if s, _, _, err := send(httpsClient(cfg), url, body, nil); err != nil || s != http.StatusOK {
		t.Fatalf("result sent again: %d %v", s, err)
	}
	if n := f.a.count(t, "SELECT COUNT(*) FROM gf11dm10_scores WHERE game_type = 0 AND gdid = ?", gdid); n != scores+1 {
		t.Fatalf("%d results after sending again, want %d", n, scores+1)
	}
}

func TestRemoteStopsCleanlyAndRestarts(t *testing.T) {
	f := startRemote(t)
	cfg := tlsConfig(t, f.cred, "localhost")
	c := httpsClient(cfg)
	url := "https://" + f.addr + "/"
	if s, _, _, err := send(c, url, []byte(servicesGet), nil); err != nil || s != http.StatusOK {
		t.Fatalf("%d %v", s, err)
	}
	// An idle kept-alive connection does not hold Stop.
	began := time.Now()
	if err := f.a.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(began); took > 3*time.Second {
		t.Fatalf("Stop took %v", took)
	}
	if ln, err := net.Listen("tcp4", f.addr); err != nil {
		t.Fatalf("the remote port is still held: %v", err)
	} else {
		ln.Close()
	}
	if f.a.Status().Remote.Address != "" {
		t.Fatal("a stopped listener is reported")
	}
	res, err := f.a.Check(ctx)
	if err != nil || res.Integrity != nil {
		t.Fatalf("integrity after remote use: %v %v", res.Integrity, err)
	}
	if err := f.a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if s, _, _, err := send(httpsClient(cfg), url, []byte(servicesGet), nil); err != nil || s != http.StatusOK {
		t.Fatalf("after restart: %d %v", s, err)
	}
	if n := strings.Count(strings.Join(f.a.RecentLogs(), "\n"), "issued the server's certificate"); n != 1 {
		t.Fatalf("server certificate issued %d times, want once", n)
	}
}

func TestRemoteStartFailuresReleaseEverything(t *testing.T) {
	// The remote port in use: nothing is left running or open.
	dir, port, _ := remoteDataDir(t, 1)
	ln, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	a := open(t, dir, true)
	if err := a.Start(ctx); err == nil || !strings.Contains(err.Error(), "remote connections cannot listen") {
		t.Fatalf("Start: %v", err)
	}
	ln.Close()
	if a.Status().State != Stopped || a.db != nil || a.srv != nil || a.remote != nil {
		t.Fatal("a failed start left something open")
	}
	if err := a.Start(ctx); err != nil {
		t.Fatalf("after freeing the port: %v", err)
	}
	if err := a.Stop(ctx); err != nil {
		t.Fatal(err)
	}

	// A damaged credentials list: the remote listener does not start with an unknown set of clients.
	if err := os.WriteFile(filepath.Join(dir, remote.Dir, remote.ClientsFile), []byte("{damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	a.registry = nil // as a new process, which reads the list anew
	if err := a.Start(ctx); err == nil || !strings.Contains(err.Error(), remote.ClientsFile) {
		t.Fatalf("Start with a damaged list: %v", err)
	}
	if a.Status().State != Stopped {
		t.Fatal("started with a damaged credentials list")
	}
}
