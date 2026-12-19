package app

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/StillJC/e-AmuseLink/internal/remote"
)

// blockSaving makes the credentials list impossible to save, as a full disk or another program holding the file
// would, by putting a folder that cannot be removed where its replacement is written. It works the same on Windows
// and Linux, and for any user. The returned function removes it.
func blockSaving(t *testing.T, dir string) (unblock func()) {
	t.Helper()
	block := filepath.Join(dir, remote.Dir, remote.ClientsFile+".new")
	if err := os.MkdirAll(filepath.Join(block, "held"), 0o700); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.RemoveAll(block); err != nil {
			t.Fatal(err)
		}
	}
}

func logOf(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "logs", "e-AmuseLink.log"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A revocation that cannot be saved holds at once for new and open connections, leaves other clients alone, is
// reported as not saved, can be saved later without a restart, and survives a restart through its marker.
func TestRemoteRevocationThatCannotBeSaved(t *testing.T) {
	f := startRemote(t)
	_, bcred, err := f.a.AuthorizeRemote("second client", 30)
	if err != nil {
		t.Fatal(err)
	}
	url := "https://" + f.addr + "/"
	body := []byte(servicesGet)
	a1, b1 := httpsClient(tlsConfig(t, f.cred, "localhost")), httpsClient(tlsConfig(t, bcred, "localhost"))
	if s, _, _, err := send(a1, url, body, nil); err != nil || s != http.StatusOK {
		t.Fatalf("before: %d %v", s, err)
	}

	unblock := blockSaving(t, f.dir)
	_, err = f.a.RevokeRemote(f.id)
	var ns *remote.NotSavedError
	if !errors.Is(err, remote.ErrNotSaved) || !errors.As(err, &ns) || !ns.Marked {
		t.Fatalf("revocation reported as %v", err)
	}

	// In force: the kept-alive connection is refused its next request, new connections are refused.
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
		t.Fatalf("new connection with the revoked credential answered %d", s)
	}
	if s, _, _, err := send(b1, url, body, nil); err != nil || s != http.StatusOK {
		t.Fatalf("other client: %d %v", s, err)
	}

	// Reported as not saved, and retried, not refused, when revoked again.
	if ids, err := f.a.RemoteUnsaved(); err == nil || len(ids) != 1 || ids[0] != f.id {
		t.Fatalf("unsaved: %v %v", ids, err)
	}
	clients, _ := f.a.RemoteClients()
	for _, c := range clients {
		if (c.ID == f.id) != c.Unsaved {
			t.Errorf("client %s unsaved %v", c.ID, c.Unsaved)
		}
	}
	if _, err := f.a.RevokeRemote(f.id); !errors.Is(err, remote.ErrNotSaved) {
		t.Fatalf("revoking again while unsaved: %v", err)
	}
	if err := f.a.SaveRemote(); err == nil {
		t.Fatal("saved although saving is blocked")
	}
	// No credential is issued while the list cannot be saved.
	if _, _, err := f.a.AuthorizeRemote("third", 30); err == nil {
		t.Fatal("a credential was issued although the list cannot be saved")
	}

	// A full restart while still blocked: the marker keeps the revocation; the warning was logged at exit.
	if err := f.a.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logOf(t, f.dir), "is not saved in the credentials list") {
		t.Error("no warning at exit about the unsaved revocation")
	}
	a2 := open(t, f.dir, false)
	if err := a2.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a2.Stop(ctx) })
	if s, _, _, err := send(httpsClient(tlsConfig(t, f.cred, "localhost")), url, body, nil); err == nil {
		t.Fatalf("revoked credential accepted after a restart: %d", s)
	}
	if s, _, _, err := send(httpsClient(tlsConfig(t, bcred, "localhost")), url, body, nil); err != nil || s != http.StatusOK {
		t.Fatalf("other client after restart: %d %v", s, err)
	}
	if ids, err := a2.RemoteUnsaved(); err == nil || len(ids) != 1 {
		t.Fatalf("after restart: unsaved %v %v", ids, err)
	}

	// The cause removed, saving succeeds without a restart, and the revocation is permanent.
	unblock()
	if err := a2.SaveRemote(); err != nil {
		t.Fatal(err)
	}
	if ids, err := a2.RemoteUnsaved(); err != nil || ids != nil {
		t.Fatalf("still unsaved: %v %v", ids, err)
	}
	entries, _ := os.ReadDir(filepath.Join(f.dir, remote.Dir))
	for _, e := range entries {
		if strings.Contains(e.Name(), ".revoke-") || strings.HasSuffix(e.Name(), ".new") {
			t.Errorf("left in the remote folder: %s", e.Name())
		}
	}
	if err := a2.Close(ctx); err != nil {
		t.Fatal(err)
	}
	a3 := open(t, f.dir, false)
	clients, err = a3.RemoteClients()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range clients {
		if c.ID == f.id && (c.State != "revoked" || c.Unsaved) {
			t.Fatalf("after saving and restarting: %+v", c)
		}
	}
}

// Restoring an old copy of the credentials list brings back the revocations it predates, unlike restoring the
// database: the behaviour docs/REMOTE.md warns about.
func TestRestoringAnOldCredentialsListBringsBackRevokedCredentials(t *testing.T) {
	f := startRemote(t)
	url := "https://" + f.addr + "/"
	list := filepath.Join(f.dir, remote.Dir, remote.ClientsFile)
	old, err := os.ReadFile(list)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.RevokeRemote(f.id); err != nil {
		t.Fatal(err)
	}
	if err := f.a.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(list, old, 0o600); err != nil {
		t.Fatal(err)
	}
	a2 := open(t, f.dir, false)
	if err := a2.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a2.Stop(ctx) })
	if s, _, _, err := send(httpsClient(tlsConfig(t, f.cred, "localhost")), url, []byte(servicesGet), nil); err != nil || s != http.StatusOK {
		t.Fatalf("expected the old list to authorize the credential again (documented): %d %v", s, err)
	}
}

// staticSetup makes a data folder whose static configuration tries every way to reach private files: a file list
// rooted at the data folder naming them, traversal out of an update folder, links and hard links from an update
// folder to private files, conflicting entries for one URL path, a database with a custom name in a subfolder, and
// folders exposed whole. The database and keys exist first: the data folder is started once before the links are made.
func staticSetup(t *testing.T) (dir string, remotePort int) {
	t.Helper()
	remotePort = freePort(t)
	dir, _ = dataDirWithPort(t, `datasource: "server.db"`, `datasource: "store/records.dat"`,
		"static:\n  expose_folders: false\n", fmt.Sprintf(`static:
  expose_folders: true
  folder:
    - path: "/updates/"
      datapath: "updates"
      filelist: "updates/files.json"
    - path: "/all/"
      datapath: "."
      filelist: "all.json"
    - path: "/dir/"
      datapath: "."
    - path: "/upd/"
      datapath: "updates"
remote:
  enabled: true
  host: "127.0.0.1"
  port: %d
  names: ["localhost"]
`, remotePort))
	write := func(rel, content string) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("updates/data.bin", "update data")
	write("updates/a.bin", "file a")
	write("updates/b.bin", "file b")
	write("updates/late.bin", "late, replaced after start")
	write("updates/cred.pem", "-----BEGIN PRIVATE KEY-----")
	write("updates/real/x.bin", "x before")
	write("updates/other/x.bin", "x after")
	write("backups/old.db", "backup")
	write("updates/files.json", `{"files":[{"path":"data.bin"},{"path":"cred.pem"},{"path":"../store/records.dat"},
		{"path":"../remote/authority.key"},{"path":"j/authority.key"},{"path":"..\\config.yml"},{"path":"hard.bin"},
		{"path":"late.bin"},{"path":"jd/x.bin"},
		{"path":"a.bin","override_path":"same.bin"},{"path":"b.bin","override_path":"same.bin"},
		{"path":"data.bin","override_path":"mixed.bin"},{"path":"hard.bin","override_path":"mixed.bin"},
		{"path":"data.bin","override_path":"x:y.bin"}]}`)
	write("all.json", `{"files":[{"path":"store/records.dat"},{"path":"config.yml"},{"path":"remote/authority.key"},
		{"path":"remote/server.key"},{"path":"remote/clients.json"},{"path":"logs/e-AmuseLink.log"},
		{"path":"backups/old.db"},{"path":"updates/j/authority.key"},{"path":"updates/hard.bin"},
		{"path":"updates/data.bin"},{"path":"all.json"}]}`)

	// Start once, so that the database, the authority and the server's key exist, then link to them.
	if err := os.MkdirAll(filepath.Join(dir, "store"), 0o700); err != nil {
		t.Fatal(err)
	}
	a := open(t, dir, true)
	if _, _, err := a.AuthorizeRemote("prepare", 30); err != nil {
		t.Fatal(err)
	}
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.Close(ctx); err != nil {
		t.Fatal(err)
	}
	link(t, filepath.Join(dir, "updates", "j"), filepath.Join(dir, remote.Dir))
	link(t, filepath.Join(dir, "updates", "jd"), filepath.Join(dir, "updates", "real"))
	if err := os.Link(filepath.Join(dir, remote.Dir, "server.key"), filepath.Join(dir, "updates", "hard.bin")); err != nil {
		t.Fatal(err)
	}
	return dir, remotePort
}

// link makes a folder link: a junction on Windows, which needs no privilege, a symbolic link elsewhere.
func link(t *testing.T, l, target string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", l, target).CombinedOutput(); err != nil {
			t.Fatalf("junction: %v %s", err, out)
		}
		return
	}
	if err := os.Symlink(target, l); err != nil {
		t.Fatal(err)
	}
}

type fetcher func(method, path string) (int, string)

func fetchWith(t *testing.T, c *http.Client, base string) fetcher {
	return func(method, path string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(method, base+path, nil)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp.StatusCode, string(b)
	}
}

// Neither listener serves e-AmuseLink's own files, however the static configuration names them; remote clients get
// the listed update files only, bound to the files checked at start. Checked by the contents answered.
func TestStaticFilesNeverServePrivateFiles(t *testing.T) {
	dir, port := staticSetup(t)
	a := open(t, dir, false)
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Stop(ctx) })
	_, cred, err := a.AuthorizeRemote("client", 30)
	if err != nil {
		t.Fatal(err)
	}
	remoteGet := fetchWith(t, httpsClient(tlsConfig(t, cred, "localhost")), fmt.Sprintf("https://127.0.0.1:%d", port))
	localGet := fetchWith(t, &http.Client{Timeout: 10 * time.Second}, "http://"+a.Status().Address)

	private := map[string]string{} // what each private file holds, to recognise it in any answer
	for _, f := range []string{"config.yml", "store/records.dat", "remote/authority.key", "remote/server.key",
		"remote/clients.json", "backups/old.db"} {
		b, err := os.ReadFile(filepath.Join(dir, f))
		if err != nil {
			t.Fatal(err)
		}
		private[f] = string(b)
	}
	leaks := func(body string) string {
		for f, content := range private {
			if len(body) > 0 && (body == content || strings.Contains(body, "PRIVATE KEY") ||
				(len(content) > 64 && strings.Contains(body, content[:64]))) {
				return f
			}
		}
		return ""
	}

	// Update files: the same contents on both listeners; a URL path listed twice serves its last valid entry on
	// both; an entry for a private file does not displace a valid one.
	for path, want := range map[string]string{
		"/updates/data.bin": "update data", "/all/updates/data.bin": "update data", "/updates/jd/x.bin": "x before",
		"/updates/same.bin": "file b", "/updates/mixed.bin": "update data", "/updates/late.bin": "late, replaced after start",
	} {
		for name, get := range map[string]fetcher{"remote": remoteGet, "local": localGet} {
			if s, b := get("GET", path); s != http.StatusOK || b != want {
				t.Errorf("%s %s: %d %q, want %q", name, path, s, b, want)
			}
		}
	}
	// Folders exposed whole: legitimate files to this computer only.
	if s, b := localGet("GET", "/upd/data.bin"); s != http.StatusOK || b != "update data" {
		t.Errorf("local whole-folder update file: %d %q", s, b)
	}

	refusedBoth := []string{
		"/all/store/records.dat", "/all/config.yml", "/all/remote/authority.key", "/all/remote/server.key",
		"/all/remote/clients.json", "/all/logs/e-AmuseLink.log", "/all/backups/old.db", "/all/updates/j/authority.key",
		"/all/updates/hard.bin", "/all/all.json", "/updates/cred.pem", "/updates/j/authority.key", "/updates/hard.bin",
		"/updates/../store/records.dat", "/updates/%2e%2e/config.yml", "/updates/x:y.bin",
		"/dir/config.yml", "/dir/store/records.dat", "/dir/remote/authority.key", "/dir/remote/server.key",
		"/dir/remote/clients.json", "/dir/backups/old.db", "/dir/updates/cred.pem", "/dir/updates/hard.bin",
		"/dir/updates/j/authority.key", "/dir/%2e%2e/x", "/upd/hard.bin", "/upd/cred.pem", "/upd/j/authority.key",
		"/upd/../config.yml", "/upd/%2e%2e/config.yml", "/upd/", "/dir/",
	}
	for _, path := range refusedBoth {
		for name, get := range map[string]fetcher{"remote": remoteGet, "local": localGet} {
			s, b := get("GET", path)
			if f := leaks(b); f != "" || s == http.StatusOK {
				t.Errorf("%s %s: %d, answer holds %q", name, path, s, f)
			}
		}
	}
	// Whole-folder mappings are not remote at all.
	if s, b := remoteGet("GET", "/upd/data.bin"); s != http.StatusNotFound || b == "update data" {
		t.Errorf("remote whole-folder file: %d %q", s, b)
	}
	if s, _ := remoteGet("POST", "/updates/data.bin"); s == http.StatusOK {
		t.Errorf("POST to an update file: %d", s)
	}

	// After start: a hard link to a private key put in place of a listed file, and a junction or link retargeted,
	// are refused; the file checked at start is what the route serves, or nothing.
	late := filepath.Join(dir, "updates", "late.bin")
	if err := os.Remove(late); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(dir, remote.Dir, "authority.key"), late); err != nil {
		t.Fatal(err)
	}
	jd := filepath.Join(dir, "updates", "jd")
	if err := os.Remove(jd); err != nil {
		t.Fatal(err)
	}
	link(t, jd, filepath.Join(dir, "updates", "other"))
	for _, path := range []string{"/updates/late.bin", "/updates/jd/x.bin"} {
		for name, get := range map[string]fetcher{"remote": remoteGet, "local": localGet} {
			s, b := get("GET", path)
			if f := leaks(b); f != "" || s == http.StatusOK || b == "x after" {
				t.Errorf("after start, %s %s: %d %q (%s)", name, path, s, b[:min(len(b), 40)], f)
			}
		}
	}
	log := logOf(t, dir)
	for _, want := range []string{"is listed more than once", "it is one of e-AmuseLink's own files", "holds : or *"} {
		if !strings.Contains(log, want) {
			t.Errorf("log does not say %q", want)
		}
	}
}

// A remote folder others can read or change is refused, not used: neither the listener nor issuing starts.
func TestRemoteFolderMustBePrivate(t *testing.T) {
	dir, _, _ := remoteDataDir(t, 1)
	shared := filepath.Join(dir, remote.Dir)
	if err := os.Mkdir(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		// Everyone may read, as in a folder shared with other users.
		if out, err := exec.Command("icacls", shared, "/grant", "*S-1-1-0:(OI)(CI)R").CombinedOutput(); err != nil {
			t.Fatalf("icacls: %v %s", err, out)
		}
	} else if err := os.Chmod(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	a := open(t, dir, true)
	if err := a.Start(ctx); err == nil || !strings.Contains(err.Error(), "can be read or changed by") {
		a.Stop(ctx)
		t.Fatalf("started with a shared remote folder: %v", err)
	}
	if _, _, err := a.AuthorizeRemote("x", 30); err == nil {
		t.Fatal("issued a credential into a shared remote folder")
	}
	entries, _ := os.ReadDir(shared)
	if len(entries) != 0 {
		t.Fatalf("files were written into the shared folder: %v", entries)
	}
}

// On Unix, a key file others can read is refused even in a private folder.
func TestRemoteKeyFileMustBePrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file modes; Windows files take their folder's access, checked above")
	}
	dir, _, _ := remoteDataDir(t, 1)
	a := open(t, dir, true)
	if _, _, err := a.AuthorizeRemote("x", 30); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, remote.Dir, "authority.key"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.Start(ctx); err == nil || !strings.Contains(err.Error(), "authority.key") {
		a.Stop(ctx)
		t.Fatalf("started with a readable authority key: %v", err)
	}
}

// A damaged or missing authority stops the remote listener from starting, and the game service with it; nothing is
// replaced.
func TestRemoteRefusesADamagedAuthority(t *testing.T) {
	dir, _, _ := remoteDataDir(t, 1)
	a := open(t, dir, true)
	if _, _, err := a.AuthorizeRemote("x", 30); err != nil {
		t.Fatal(err)
	}
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(dir, remote.Dir, "authority.key")
	// Damaged key, with the server's certificate still valid and cached.
	os.WriteFile(keyPath, []byte("damaged"), 0o600)
	if err := a.Start(ctx); err == nil || !strings.Contains(err.Error(), "authority") {
		a.Stop(ctx)
		t.Fatalf("started with a damaged authority key: %v", err)
	}
	if st := a.Status(); st.State == Running {
		t.Fatal("the game service runs although the remote listener could not start")
	}
	// Both authority files gone while the credentials list remains: no new authority.
	os.Remove(keyPath)
	os.Remove(filepath.Join(dir, remote.Dir, "authority.crt"))
	if err := a.Start(ctx); err == nil || !strings.Contains(err.Error(), "missing") {
		a.Stop(ctx)
		t.Fatalf("started without its authority: %v", err)
	}
	if _, err := os.Lstat(keyPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a new authority was made")
	}
}
