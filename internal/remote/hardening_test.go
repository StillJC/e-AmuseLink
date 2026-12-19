package remote

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// failSaving makes replace fail for path until the returned function is called.
func failSaving(t *testing.T, path string) (restore func()) {
	t.Helper()
	var mu sync.Mutex
	failing := true
	replaceFault = func(p string) error {
		mu.Lock()
		defer mu.Unlock()
		if failing && p == path {
			return errors.New("injected: the disk refused the write")
		}
		return nil
	}
	restore = func() { mu.Lock(); failing = false; mu.Unlock() }
	t.Cleanup(func() { replaceFault = nil })
	return restore
}

func registryWith(t *testing.T, n int) (*Authority, string, *Registry, []Issued) {
	t.Helper()
	a, dir := newAuthority(t)
	path := filepath.Join(dir, ClientsFile)
	r, err := OpenRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	var issued []Issued
	for i := 0; i < n; i++ {
		is, err := a.IssueClient(fmt.Sprintf("client %d", i), 30, now)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.Add(is.Client); err != nil {
			t.Fatal(err)
		}
		issued = append(issued, is)
	}
	return a, path, r, issued
}

// A revocation that cannot be saved holds at once, says so, can be saved later without a restart, and survives a
// restart through its marker file; other credentials are not affected.
func TestRevocationThatCannotBeSaved(t *testing.T) {
	_, path, r, is := registryWith(t, 2)
	one, two := is[0].Client, is[1].Client
	restore := failSaving(t, path)

	_, err := r.Revoke(one.ID, now)
	var ns *NotSavedError
	if !errors.Is(err, ErrNotSaved) || !errors.As(err, &ns) || !ns.Marked || ns.ID != one.ID {
		t.Fatalf("unsaved revocation reported as %v", err)
	}
	if _, ok := r.Authorized(one.Fingerprint, now); ok {
		t.Fatal("an unsaved revocation does not hold")
	}
	if _, ok := r.Authorized(two.Fingerprint, now); !ok {
		t.Fatal("another credential was affected")
	}
	if ids, err := r.Unsaved(); err == nil || len(ids) != 1 || ids[0] != one.ID {
		t.Fatalf("unsaved state: %v %v", ids, err)
	}
	// Revoking again retries the save, rather than refusing as already revoked.
	if _, err := r.Revoke(one.ID, now); !errors.Is(err, ErrNotSaved) {
		t.Fatalf("second revocation while unsaved: %v", err)
	}
	// Nothing new is recorded while the list cannot be saved.
	a2, _ := newAuthority(t)
	extra, _ := a2.IssueClient("extra", 30, now)
	if err := r.Add(extra.Client); err == nil {
		t.Fatal("a credential was recorded although the list cannot be saved")
	}
	if _, ok := r.Authorized(extra.Client.Fingerprint, now); ok {
		t.Fatal("an unsaved credential is authorized")
	}

	// A restart while the list still cannot be saved: the marker keeps the credential revoked.
	again, err := OpenRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := again.Authorized(one.Fingerprint, now); ok {
		t.Fatal("the revocation was lost in a restart although its marker was written")
	}
	if _, ok := again.Authorized(two.Fingerprint, now); !ok {
		t.Fatal("another credential was lost in the restart")
	}
	if ids, err := again.Unsaved(); err == nil || len(ids) != 1 {
		t.Fatalf("after restart: unsaved %v %v", ids, err)
	}
	if !strings.Contains(strings.Join(again.Notes(), "\n"), "marker") {
		t.Errorf("notes: %q", again.Notes())
	}

	// Once the cause is gone, saving succeeds without a restart and removes the marker.
	restore()
	if err := r.Save(); err != nil {
		t.Fatal(err)
	}
	if ids, err := r.Unsaved(); err != nil || ids != nil {
		t.Fatalf("still unsaved: %v %v", ids, err)
	}
	if _, err := os.Lstat(r.markerPath(one.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("marker left after saving: %v", err)
	}
	if _, err := r.Revoke(one.ID, now); !errors.Is(err, ErrAlreadyRevoked) {
		t.Fatalf("revoking a saved revocation: %v", err)
	}
	final, err := OpenRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := final.Authorized(one.Fingerprint, now); ok {
		t.Fatal("the saved revocation was lost")
	}
	if _, ok := final.Authorized(two.Fingerprint, now); !ok {
		t.Fatal("another credential was lost")
	}
	if len(final.Notes()) != 0 {
		t.Errorf("notes after a clean save: %q", final.Notes())
	}
}

// When neither the list nor a marker can be written, the error says the revocation lasts only while the process
// runs, and a restart without saving does bring the credential back: the documented case that needs the operator.
func TestRevocationWithNoStorageAtAll(t *testing.T) {
	_, path, r, is := registryWith(t, 1)
	one := is[0].Client
	failSaving(t, path)
	if err := os.Mkdir(r.markerPath(one.ID), 0o700); err != nil { // the marker's name is taken
		t.Fatal(err)
	}
	_, err := r.Revoke(one.ID, now)
	var ns *NotSavedError
	if !errors.As(err, &ns) || ns.Marked || !strings.Contains(err.Error(), "only while this e-AmuseLink runs") {
		t.Fatalf("revocation with no storage reported as %v", err)
	}
	if _, ok := r.Authorized(one.Fingerprint, now); ok {
		t.Fatal("the revocation does not hold in the running process")
	}
	again, err := OpenRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := again.Authorized(one.Fingerprint, now); !ok {
		t.Fatal("expected: with nothing saved, a restart forgets the revocation (documented)")
	}
}

func validEntry(id, print string) Client {
	return Client{ID: id, Name: "ok", Fingerprint: print, Issued: now, Expires: now.Add(24 * time.Hour)}
}

// The list is refused whole when anything in it is not what e-AmuseLink writes, so that no damaged field can
// authorize a credential by accident.
func TestRegistryRefusesMalformedLists(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ClientsFile)
	id1, id2 := "0123456789abcdef", "fedcba9876543210"
	p1, p2 := strings.Repeat("ab", 32), strings.Repeat("cd", 32)
	doc := func(clients ...Client) string {
		b, _ := json.Marshal(registryFile{Version: 1, Clients: clients})
		return string(b)
	}
	before := now.Add(-time.Hour)
	revokedEarly := validEntry(id1, p1)
	revokedEarly.Revoked = &before
	var zero time.Time
	revokedZero := validEntry(id1, p1)
	revokedZero.Revoked = &zero
	upper := validEntry(id1, strings.ToUpper(p1))
	badID := validEntry("0123", p1)
	badName := validEntry(id1, p1)
	badName.Name = "<script>"
	backwards := validEntry(id1, p1)
	backwards.Expires = now.Add(-time.Hour)
	noTimes := Client{ID: id1, Name: "ok", Fingerprint: p1}
	many := make([]Client, maxClients+1)
	for i := range many {
		many[i] = validEntry(fmt.Sprintf("%016x", i), fmt.Sprintf("%064x", i))
	}

	bad := map[string]string{
		"not JSON":             `{"version":1,"clients":[`,
		"empty":                ``,
		"array":                `[]`,
		"unknown version":      `{"version":2,"clients":[]}`,
		"no version":           `{"clients":[]}`,
		"unknown field":        `{"version":1,"clients":[],"admin":true}`,
		"unknown entry field":  strings.Replace(doc(validEntry(id1, p1)), `"name"`, `"trusted":true,"name"`, 1),
		"trailing data":        doc(validEntry(id1, p1)) + `{}`,
		"short ID":             doc(badID),
		"uppercase sha256":     doc(upper),
		"bad name":             doc(badName),
		"expires before issue": doc(backwards),
		"no times":             doc(noTimes),
		"revoked before issue": doc(revokedEarly),
		"zero revoked time":    doc(revokedZero),
		"duplicate ID":         doc(validEntry(id1, p1), validEntry(id1, p2)),
		"duplicate sha256":     doc(validEntry(id1, p1), validEntry(id2, p1)),
		"too many entries":     doc(many...),
		"revoked as text":      strings.Replace(doc(validEntry(id1, p1)), `"expires"`, `"revoked":"yes","expires"`, 1),
	}
	for name, content := range bad {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenRegistry(path); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	if err := os.WriteFile(path, []byte(doc(validEntry(id1, p1), validEntry(id2, p2))), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := OpenRegistry(path)
	if err != nil {
		t.Fatalf("a valid list was refused: %v", err)
	}
	if _, ok := r.Authorized(p1, now); !ok {
		t.Fatal("a valid entry is not authorized")
	}
	if _, ok := r.Authorized(strings.ToUpper(p1), now); ok {
		t.Fatal("a fingerprint matched in another spelling")
	}
	// The listener's own check rejects an entry an operator might try to add by hand.
	if err := r.Add(badName); err == nil {
		t.Fatal("Add accepted a malformed entry")
	}
}

// An interrupted save is completed or ignored: a complete clients.json.new is the newer list; an incomplete one is
// not used; a damaged clients.json is never guessed past.
func TestRegistryRecoversInterruptedSaves(t *testing.T) {
	_, path, r, is := registryWith(t, 2)
	tmp := path + ".new"
	oldList, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// The newer state: the first credential revoked. Produce it, then put the old list back beside it, as a crash
	// after writing clients.json.new but before the rename leaves them.
	if _, err := r.Revoke(is[0].Client.ID, now); err != nil {
		t.Fatal(err)
	}
	newList, _ := os.ReadFile(path)

	check := func(name string, wantRevoked bool, wantErr bool) {
		t.Helper()
		got, err := OpenRegistry(path)
		if wantErr {
			if err == nil {
				t.Errorf("%s: accepted", name)
			}
			return
		}
		if err != nil {
			t.Errorf("%s: %v", name, err)
			return
		}
		_, ok := got.Authorized(is[0].Client.Fingerprint, now)
		if ok == wantRevoked {
			t.Errorf("%s: first credential authorized %v", name, ok)
		}
		if _, ok := got.Authorized(is[1].Client.Fingerprint, now); !ok && (wantRevoked || len(got.List()) > 0) {
			t.Errorf("%s: second credential lost", name)
		}
	}
	write := func(p string, data []byte) {
		if data == nil {
			os.Remove(p)
			return
		}
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	write(path, oldList)
	write(tmp, newList)
	check("crash before the rename", true, false)
	if _, err := os.Lstat(tmp); !errors.Is(err, os.ErrNotExist) {
		t.Error("the completed save left clients.json.new")
	}

	write(path, nil)
	write(tmp, newList)
	check("rename interrupted after removing the old list", true, false)

	write(path, oldList)
	write(tmp, newList[:len(newList)/2])
	check("crash while writing clients.json.new", false, false)

	write(path, nil)
	write(tmp, newList[:len(newList)/2])
	if got, err := OpenRegistry(path); err != nil || len(got.List()) != 0 {
		t.Errorf("first save interrupted: %v, %d entries", err, len(got.List()))
	}

	// An older clients.json.new beside a newer list (a save that could not finish, then the list restored or
	// saved by other means) cannot undo the revocation the list records.
	write(path, newList)
	write(tmp, oldList)
	check("older clients.json.new beside a newer list", true, false)
	if _, err := os.Lstat(tmp); !errors.Is(err, os.ErrNotExist) {
		t.Error("the merge left clients.json.new")
	}
	if got, _ := os.ReadFile(path); !strings.Contains(string(got), `"revoked"`) {
		t.Error("the merged list was not saved with the revocation")
	}

	// Copies that disagree about a credential are damage: refused, not guessed.
	write(path, newList)
	write(tmp, []byte(strings.Replace(string(oldList), is[1].Client.Fingerprint, strings.Repeat("e", 64), 1)))
	check("copies that disagree", false, true)

	write(tmp, nil)
	write(path, oldList[:len(oldList)-20])
	check("damaged list", false, true)
}

// failPublishing makes replacing path fail after its new contents are written, until restored.
func failPublishing(t *testing.T, path string) (restore func()) {
	t.Helper()
	var mu sync.Mutex
	failing := true
	publishFault = func(p string) error {
		mu.Lock()
		defer mu.Unlock()
		if failing && p == path {
			return errors.New("injected: the disk refused the rename")
		}
		return nil
	}
	restore = func() { mu.Lock(); failing = false; mu.Unlock() }
	t.Cleanup(func() { publishFault = nil })
	return restore
}

// Recovery keeps all of its inputs, the interrupted save and the revocation markers, until the state merged from
// them is saved: a marker beside an interrupted save is applied, not deleted; a recovered list that cannot be
// published loses nothing, at once or at any later start; credentials no input revokes stay authorized.
func TestRecoveryKeepsItsInputsUntilSaved(t *testing.T) {
	_, path, r, is := registryWith(t, 4)
	tmp := path + ".new"
	oldList, _ := os.ReadFile(path)
	// The interrupted save: credential 0 revoked in clients.json.new only (a crash before its rename; no marker).
	if _, err := r.Revoke(is[0].Client.ID, now); err != nil {
		t.Fatal(err)
	}
	newList, _ := os.ReadFile(path)
	setup := func() {
		t.Helper()
		if err := os.WriteFile(path, oldList, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(tmp, newList, 0o600); err != nil {
			t.Fatal(err)
		}
		// Credential 1 revoked by a marker only (a revocation whose save failed in an earlier run).
		if err := os.WriteFile(path+revokeMarker+is[1].Client.ID, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	revoked := func(name string, got *Registry) {
		t.Helper()
		for i, c := range is {
			_, ok := got.Authorized(c.Client.Fingerprint, now)
			if want := i >= 2; ok != want {
				t.Errorf("%s: credential %d authorized %v, want %v", name, i, ok, want)
			}
		}
	}
	inputsKept := func(name string) {
		t.Helper()
		if _, err := os.Stat(path + revokeMarker + is[1].Client.ID); err != nil {
			t.Errorf("%s: the revocation marker was removed before its revocation was saved", name)
		}
		data, err := os.ReadFile(tmp)
		if err != nil {
			t.Errorf("%s: the interrupted save was removed before its contents were saved", name)
			return
		}
		if l, err := parseRegistry(data); err != nil || l[0].Revoked == nil {
			t.Errorf("%s: clients.json.new no longer records the revocation it held", name)
		}
	}

	// An interrupted save beside a marker, nothing failing: both revocations applied and saved, inputs consumed.
	setup()
	got, err := OpenRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	revoked("interrupted save beside a marker", got)
	if again, err := OpenRegistry(path); err != nil {
		t.Fatal(err)
	} else {
		revoked("restart after recovery", again)
	}
	if m, _ := got.markers(); len(m) != 0 {
		t.Error("markers left after their revocations were saved")
	}
	if _, err := os.Lstat(tmp); !errors.Is(err, os.ErrNotExist) {
		t.Error("clients.json.new left after its contents were saved")
	}

	// Publishing the recovered list fails: the state holds in this process, is reported unsaved, and every input
	// is kept, through repeated attempts and restarts.
	setup()
	restore := failPublishing(t, path)
	for attempt := 1; attempt <= 3; attempt++ {
		name := fmt.Sprintf("publishing failed, start %d", attempt)
		got, err := OpenRegistry(path)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		revoked(name, got)
		if ids, err := got.Unsaved(); err == nil || len(ids) == 0 {
			t.Errorf("%s: recovered state not reported as unsaved (%v, %v)", name, ids, err)
		}
		inputsKept(name)
		if err := got.Save(); err == nil {
			t.Errorf("%s: Save reported success", name)
		}
		inputsKept(name + ", after a failed Save")
	}
	if got, _ := os.ReadFile(path); string(got) != string(oldList) {
		t.Error("clients.json changed although publishing failed")
	}

	// Storage recovers: the next start saves everything and consumes the inputs.
	restore()
	got, err = OpenRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	revoked("after storage recovered", got)
	if _, err := got.Unsaved(); err != nil {
		t.Errorf("still unsaved: %v", err)
	}
	if m, _ := got.markers(); len(m) != 0 {
		t.Error("markers left after recovery was saved")
	}
	if _, err := os.Lstat(tmp); !errors.Is(err, os.ErrNotExist) {
		t.Error("clients.json.new left after recovery was saved")
	}
	final, _ := os.ReadFile(path)
	l, err := parseRegistry(final)
	if err != nil || l[0].Revoked == nil || l[1].Revoked == nil || l[2].Revoked != nil || l[3].Revoked != nil {
		t.Errorf("saved list wrong: %v", err)
	}
}

// Merging two copies keeps every credential and every revocation, at the earlier time.
func TestMergeListsKeepsEveryRevocation(t *testing.T) {
	early, late := now.Add(time.Hour), now.Add(2*time.Hour)
	p := func(n int) string { return strings.Repeat(fmt.Sprint(n), 64) }
	a := []Client{validEntry("0000000000000001", p(1)), validEntry("0000000000000002", p(2))}
	b := []Client{validEntry("0000000000000002", p(2)), validEntry("0000000000000001", p(1)),
		validEntry("0000000000000003", p(3))}
	a[0].Revoked = &late
	b[1].Revoked = &early
	b[0].Revoked = &late
	got, err := mergeLists(a, b)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].Revoked == nil || !got[0].Revoked.Equal(early) || got[1].Revoked == nil ||
		got[2].Revoked != nil {
		t.Errorf("merged %+v", got)
	}
	if !a[0].Revoked.Equal(late) {
		t.Error("merging changed its input")
	}
	dup := []Client{validEntry("0000000000000009", p(1))}
	if _, err := mergeLists(a, dup); err == nil {
		t.Error("one certificate under two IDs accepted")
	}
}

// The authority is checked whole at every start: a damaged, mismatched or expired one is refused with a pointer to
// the manual recovery, never replaced, even while the server's cached certificate would still serve.
func TestAuthorityIsCheckedAtStart(t *testing.T) {
	a, dir := newAuthority(t)
	if _, _, err := a.ServerCertificate([]string{"localhost"}, now); err != nil {
		t.Fatal(err)
	}
	keyPath, certPath := filepath.Join(dir, authorityKeyFile), filepath.Join(dir, authorityCertFile)
	goodKey, _ := os.ReadFile(keyPath)
	goodCert, _ := os.ReadFile(certPath)
	_, otherDir := newAuthority(t)
	otherKey, _ := os.ReadFile(filepath.Join(otherDir, authorityKeyFile))
	serverCert, _ := os.ReadFile(filepath.Join(dir, serverCertFile))

	refuse := func(name string, at time.Time, want string) {
		t.Helper()
		got, created, err := OpenAuthority(dir, true, at)
		if err == nil || created || got != nil || !strings.Contains(err.Error(), want) ||
			!strings.Contains(err.Error(), "docs/REMOTE.md") {
			t.Errorf("%s: %v (created %v)", name, err, created)
		}
		if k, _ := os.ReadFile(keyPath); !bytes.Equal(k, goodKey) && name != "damaged key" && name != "another authority's key" {
			t.Errorf("%s: the authority's key was changed", name)
		}
	}

	os.WriteFile(keyPath, []byte("-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n"), 0o600)
	refuse("damaged key", now, "damaged")
	os.WriteFile(keyPath, otherKey, 0o600)
	refuse("another authority's key", now, "not the key")
	os.WriteFile(keyPath, goodKey, 0o600)

	refuse("expired", a.Cert.NotAfter.Add(time.Minute), "expired")
	refuse("clock before the authority", a.Cert.NotBefore.Add(-time.Hour), "clock")

	os.WriteFile(certPath, serverCert, 0o600)
	refuse("server certificate as authority", now, "not an authority")
	os.WriteFile(certPath, []byte("garbage"), 0o600)
	refuse("damaged certificate", now, "damaged")
	os.WriteFile(certPath, goodCert, 0o600)

	if _, _, err := OpenAuthority(dir, true, now); err != nil {
		t.Fatalf("the restored authority is refused: %v", err)
	}

	// Issuing near the authority's end is refused rather than producing a credential that is already useless.
	if _, err := a.IssueClient("late", 30, a.Cert.NotAfter.Add(-time.Hour)); err == nil {
		t.Fatal("issued a credential the authority outlives by an hour")
	}
	if is, err := a.IssueClient("clamped", 30, a.Cert.NotAfter.Add(-10*24*time.Hour)); err != nil ||
		!is.Client.Expires.Equal(a.Cert.NotAfter.UTC().Truncate(time.Second)) {
		t.Fatalf("clamped credential: %v", err)
	}
}

// With the authority gone but its server certificate or credentials list left, no new authority is made.
func TestLostAuthorityIsNotReplaced(t *testing.T) {
	for _, left := range []string{ClientsFile, serverCertFile, serverKeyFile} {
		_, dir := newAuthority(t)
		os.WriteFile(filepath.Join(dir, ClientsFile), []byte(`{"version":1,"clients":[]}`), 0o600)
		os.WriteFile(filepath.Join(dir, serverCertFile), []byte("x"), 0o600)
		os.WriteFile(filepath.Join(dir, serverKeyFile), []byte("x"), 0o600)
		for _, f := range []string{ClientsFile, serverCertFile, serverKeyFile} {
			if f != left {
				os.Remove(filepath.Join(dir, f))
			}
		}
		os.Remove(filepath.Join(dir, authorityKeyFile))
		os.Remove(filepath.Join(dir, authorityCertFile))
		if _, created, err := OpenAuthority(dir, true, now); err == nil || created ||
			!strings.Contains(err.Error(), "missing") {
			t.Errorf("with %s left: %v, created %v", left, err, created)
		}
		if _, err := os.Lstat(filepath.Join(dir, authorityKeyFile)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("with %s left: an authority was made", left)
		}
	}
}

// A revoked credential cannot come back through TLS session resumption: the listener checks the credential on
// resumed handshakes too, and on every request.
func TestRevokedCredentialCannotResumeASession(t *testing.T) {
	ts := startTestServer(t, 0, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	cfg := clientConfig(t, ts.cred, "localhost")
	cfg.ClientSessionCache = tls.NewLRUClientSessionCache(4)
	c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: cfg, DisableKeepAlives: true}}
	resumed := false
	for i := 0; i < 3 && !resumed; i++ {
		resp, err := c.Get("https://" + ts.Address() + "/")
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		resumed = resp.TLS.DidResume
	}
	if !resumed {
		t.Fatal("sessions are not resumed, so this test proves nothing")
	}
	id := ts.registry.List()[0].ID
	if _, err := ts.registry.Revoke(id, time.Now()); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		resp, err := c.Get("https://" + ts.Address() + "/")
		if err == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusForbidden {
				t.Fatalf("revoked credential served after resumption (resumed %v): %d", resp.TLS.DidResume, resp.StatusCode)
			}
		}
	}
}

// A credential that expires while its connection is open is refused on the connection's next request, and the
// connection is closed.
func TestCredentialExpiringOnAnOpenConnection(t *testing.T) {
	ts := startTestServer(t, 0, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	c := ts.client(t)
	if code, err := get(c, ts); err != nil || code != http.StatusOK {
		t.Fatalf("before expiry: %d %v", code, err)
	}
	later := ts.registry.List()[0].Expires.Add(time.Second)
	ts.clock.Store(&later)
	resp, err := c.Get("https://" + ts.Address() + "/")
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || !resp.Close {
		t.Fatalf("after expiry: %d, close %v", resp.StatusCode, resp.Close)
	}
	if _, err := get(c, ts); err == nil {
		t.Fatal("a new connection with the expired credential was accepted")
	}
}

// Shutdown with a request in progress and a connection that never completes its handshake: the request completes,
// and the stalled handshake does not delay Shutdown (net/http alone would wait five seconds for it, half of the ten
// seconds e-AmuseLink allows a stop).
func TestShutdownWithStalledHandshakeAndActiveRequest(t *testing.T) {
	release := make(chan struct{})
	entered := make(chan struct{})
	ts := startTestServer(t, 0, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
		io.WriteString(w, "done")
	}))
	stalled, err := net.Dial("tcp", ts.Address())
	if err != nil {
		t.Fatal(err)
	}
	defer stalled.Close()

	answer := make(chan string, 1)
	go func() {
		resp, err := ts.client(t).Get("https://" + ts.Address() + "/")
		if err != nil {
			answer <- err.Error()
			return
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		answer <- string(b)
	}()
	<-entered

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	start := time.Now()
	done := make(chan error, 1)
	go func() { done <- ts.Shutdown(ctx) }()
	time.Sleep(200 * time.Millisecond)
	close(release)
	if got := <-answer; got != "done" {
		t.Fatalf("request in progress during shutdown: %q", got)
	}
	if err := <-done; err != nil {
		t.Fatalf("shutdown: %v after %v", err, time.Since(start))
	}
	took := time.Since(start)
	t.Logf("shutdown took %v with a stalled handshake", took.Round(10*time.Millisecond))
	if took > 2*time.Second {
		t.Fatalf("shutdown took %v", took)
	}
}

// Issuing, revoking and serving at the same time leave the list consistent: every recorded credential is either
// authorized or revoked, revoked ones are never served, and the file matches memory.
func TestConcurrentIssueRevokeAndRequests(t *testing.T) {
	a, path, r, is := registryWith(t, 4)
	var wg sync.WaitGroup
	stop := make(chan struct{})
	var served sync.Map
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				for _, c := range r.List() {
					if got, ok := r.Authorized(c.Fingerprint, now); ok && got.Revoked != nil {
						served.Store(c.ID, true)
					}
				}
			}
		}()
	}
	var added []Issued
	for i := 0; i < 20; i++ {
		x, err := a.IssueClient(fmt.Sprintf("c%d", i), 30, now)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.Add(x.Client); err != nil {
			t.Fatal(err)
		}
		added = append(added, x)
		if _, err := r.Revoke(is[i%4].Client.ID, now); err != nil && !errors.Is(err, ErrAlreadyRevoked) {
			t.Fatal(err)
		}
	}
	close(stop)
	wg.Wait()
	served.Range(func(k, v any) bool { t.Errorf("revoked credential %v was authorized", k); return true })
	again, err := OpenRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(again.List()) != 24 {
		t.Fatalf("file holds %d credentials", len(again.List()))
	}
	for _, c := range is {
		if _, ok := again.Authorized(c.Client.Fingerprint, now); ok {
			t.Errorf("revocation of %s lost", c.Client.ID)
		}
	}
	for _, c := range added {
		if _, ok := again.Authorized(c.Client.Fingerprint, now); !ok {
			t.Errorf("credential %s lost", c.Client.ID)
		}
	}
}

// Synthetic values standing for everything that must never reach the log.
var sensitive = []string{"203.0.113.77", "E004010000ABCDEF", "PIN4321", "0120100000ABCDEF0000", "gdid-SYNTH-9",
	"BEGIN PRIVATE KEY", "Bearer-SYNTH", "MODEL-C39:J:A:A:SYNTH"}

// The HTTP server's messages are sorted into fixed categories: none of their text is logged, whatever it quotes.
func TestErrorLogRecordsOnlyFixedCategories(t *testing.T) {
	ts := startTestServer(t, 0, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	el := errorLog{ts.Server}
	for _, msg := range []string{
		"http: TLS handshake error from 203.0.113.77:4444: tls: client requested unsupported application protocols ([E004010000ABCDEF PIN4321])",
		"http: Accept error: accept tcp 203.0.113.77:443: gdid-SYNTH-9; retrying in 5ms",
		"http: panic serving 203.0.113.77:1: card 0120100000ABCDEF0000 -----BEGIN PRIVATE KEY-----",
		"http: URL query contains semicolon: Bearer-SYNTH MODEL-C39:J:A:A:SYNTH",
		"http2: something else entirely PIN4321",
	} {
		el.Write([]byte(msg + "\n"))
	}
	logs := ts.logs.String()
	for _, v := range sensitive {
		if strings.Contains(logs, v) {
			t.Errorf("the log holds %q:\n%s", v, logs)
		}
	}
	for _, want := range []string{categoryText[catAccept], categoryText[catPanic], categoryText[catOther]} {
		if !strings.Contains(logs, want) {
			t.Errorf("category %q not logged", want)
		}
	}
	// net/http's handshake messages are neither counted nor logged: failed handshakes are counted once, from the
	// connection (TestHandshakeFailuresAreCountedOnceEach).
	if strings.Contains(logs, categoryText[catHandshake]) {
		t.Error("a handshake message of net/http was logged")
	}
	if st := ts.Stats(); st.HandshakeFailures != 0 || st.ServerErrors != 4 {
		t.Errorf("counts %+v", st)
	}
	// Each category is logged at most once a minute; the rest are counted.
	before := strings.Count(ts.logs.String(), "\n")
	el.Write([]byte("http: Accept error: accept tcp 203.0.113.77:443: too many open files; retrying in 5ms\n"))
	if strings.Count(ts.logs.String(), "\n") != before || ts.Stats().ServerErrors != 5 {
		t.Error("a second accept error within the minute was logged or not counted")
	}
}

// waitCount waits until n handshake failures are counted, then a little longer, and reports the count: exactly n
// shows each failure counted once.
func waitCount(ts *testServer, n uint64) uint64 {
	deadline := time.Now().Add(5 * time.Second)
	for ts.Stats().HandshakeFailures < n && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	return ts.Stats().HandshakeFailures
}

// Every kind of failed handshake is counted exactly once, whatever net/http logs about it (which differs between Go
// versions); completed handshakes, connections closed by Shutdown and served requests are not counted.
func TestHandshakeFailuresAreCountedOnceEach(t *testing.T) {
	ts := startTestServer(t, 0, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))

	// Not failures: a served request, and a connection that completes its handshake and closes without a request.
	if _, err := get(&http.Client{Timeout: 5 * time.Second,
		Transport: &http.Transport{TLSClientConfig: clientConfig(t, ts.cred, "localhost")}}, ts); err != nil {
		t.Fatal(err)
	}
	idle, err := tls.Dial("tcp", ts.Address(), clientConfig(t, ts.cred, "localhost"))
	if err != nil {
		t.Fatal(err)
	}
	idle.Write([]byte{}) // TLS 1.3: the client's certificate reaches the server with its first write
	idle.Close()
	if n := waitCount(ts, 0); n != 0 {
		t.Fatalf("%d failures counted for a request and a completed handshake", n)
	}

	// Failures, one of each kind.
	plain, _ := net.Dial("tcp", ts.Address()) // plain HTTP: before Go 1.23, net/http logs nothing for it
	plain.Write([]byte("POST / HTTP/1.0\r\n\r\n"))
	plain.Read(make([]byte, 256))
	plain.Close()
	silent, _ := net.Dial("tcp", ts.Address()) // closed before a word
	silent.Close()
	junk, _ := net.Dial("tcp", ts.Address()) // not TLS, not HTTP
	junk.Write([]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff})
	junk.Read(make([]byte, 64))
	junk.Close()
	noCert := clientConfig(t, ts.cred, "localhost")
	noCert.Certificates = nil
	if c, err := tls.Dial("tcp", ts.Address(), noCert); err == nil {
		c.Read(make([]byte, 1))
		c.Close()
	}
	untrusting := clientConfig(t, ts.cred, "localhost")
	untrusting.RootCAs = x509.NewCertPool() // the client refuses the server
	if c, err := tls.Dial("tcp", ts.Address(), untrusting); err == nil {
		c.Close()
		t.Fatal("an untrusted server was accepted")
	}
	if n := waitCount(ts, 5); n != 5 {
		t.Fatalf("%d failures counted for 5 failed handshakes", n)
	}

	// A handshake still open when the server stops is closed by Shutdown and not counted.
	stalled, _ := net.Dial("tcp", ts.Address())
	time.Sleep(100 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ts.Shutdown(ctx)
	stalled.Close()
	if n := waitCount(ts, 5); n != 5 {
		t.Errorf("%d failures counted after Shutdown, want 5", n)
	}
	if got := strings.Count(ts.logs.String(), categoryText[catHandshake]); got != 1 {
		t.Errorf("handshake category logged %d times in the minute, want 1", got)
	}
	if strings.Contains(ts.logs.String(), "127.0.0.1") {
		t.Errorf("log names an address: %q", ts.logs.String())
	}
}

// A real handshake carrying client-chosen text (protocols offered, the server name asked for) leaves none of it in
// the log.
func TestHandshakeFailureTextIsNotLogged(t *testing.T) {
	ts := startTestServer(t, 0, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	cfg := clientConfig(t, ts.cred, "localhost")
	cfg.NextProtos = []string{"E004010000ABCDEF", "PIN4321"}
	if conn, err := tls.Dial("tcp", ts.Address(), cfg); err == nil {
		conn.Read(make([]byte, 1))
		conn.Close()
	}
	cfg = clientConfig(t, ts.cred, "gdid-SYNTH-9.example")
	cfg.InsecureSkipVerify = true // only to send an unexpected server name; this client is the attacker
	if conn, err := tls.Dial("tcp", ts.Address(), cfg); err == nil {
		conn.Write([]byte("GET /?card=E004010000ABCDEF&pin=PIN4321 HTTP/1.1\r\nHost: x\r\n\r\n"))
		conn.Read(make([]byte, 512))
		conn.Close()
	}
	raw, _ := net.Dial("tcp", ts.Address())
	raw.Write([]byte("POST / HTTP/1.0\r\nX-Card: E004010000ABCDEF\r\n\r\n"))
	raw.Read(make([]byte, 512))
	raw.Close()
	if n := waitCount(ts, 2); n != 2 {
		t.Fatalf("%d handshake failures counted, want 2: %+v", n, ts.Stats())
	}
	for _, v := range sensitive {
		if strings.Contains(ts.logs.String(), v) {
			t.Errorf("the log holds %q:\n%s", v, ts.logs.String())
		}
	}
}
