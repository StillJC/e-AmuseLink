package remote

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// ClientsFile, in Dir, lists every credential issued and whether it is revoked. It holds no keys. It is kept apart
// from the database so that restoring a database backup cannot bring back a credential revoked since.
const ClientsFile = "clients.json"

// At most this many credentials are recorded, revoked and expired ones included.
const maxClients = 1000

// A revocation that cannot be saved in ClientsFile is also recorded, if possible, as an empty file named
// ClientsFile + revokeMarker + the credential's ID beside it. OpenRegistry applies such files, so the revocation
// survives a restart while only ClientsFile cannot be written (held open by another program, say), and saving the
// list removes them.
const revokeMarker = ".revoke-"

var (
	idPattern          = regexp.MustCompile(`^[0-9a-f]{16}$`)
	fingerprintPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Client is one issued credential. A client that is given a new credential, to renew it, has one entry for each.
type Client struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Fingerprint string     `json:"sha256"` // of the client's certificate: what the server checks
	Issued      time.Time  `json:"issued"`
	Expires     time.Time  `json:"expires"`
	Revoked     *time.Time `json:"revoked,omitempty"`
}

// State is "authorized", "expired" or "revoked".
func (c Client) State(now time.Time) string {
	switch {
	case c.Revoked != nil:
		return "revoked"
	case !now.Before(c.Expires):
		return "expired"
	}
	return "authorized"
}

// check refuses an entry that e-AmuseLink would not have written.
func (c Client) check() error {
	switch {
	case !idPattern.MatchString(c.ID):
		return errors.New("its ID is not 16 lowercase hex digits")
	case !fingerprintPattern.MatchString(c.Fingerprint):
		return errors.New("its sha256 is not 64 lowercase hex digits")
	case CheckName(c.Name) != nil:
		return errors.New("its name is not one e-AmuseLink accepts")
	case c.Issued.IsZero() || c.Expires.IsZero() || !c.Issued.Before(c.Expires):
		return errors.New("its issued and expires times are missing or out of order")
	case c.Revoked != nil && (c.Revoked.IsZero() || c.Revoked.Before(c.Issued)):
		return errors.New("its revoked time is missing or before it was issued")
	}
	return nil
}

// ErrNotSaved marks a change that holds in this process but is not in ClientsFile. See NotSavedError.
var ErrNotSaved = errors.New("not saved")

// NotSavedError is Revoke's error when the revocation holds in this process but ClientsFile could not be saved.
// Marked says whether a revocation marker was written instead, which keeps the credential revoked after a restart.
type NotSavedError struct {
	ID     string
	Marked bool
	Err    error
}

func (e *NotSavedError) Error() string {
	if e.Marked {
		return fmt.Sprintf("credential %s is revoked, and a marker file keeps it revoked after a restart, but the "+
			"credentials list could not be saved (%v); fix the problem and save again", e.ID, e.Err)
	}
	return fmt.Sprintf("credential %s is revoked only while this e-AmuseLink runs: neither the credentials list nor "+
		"a marker file could be saved (%v), so it would be accepted again after a restart. Fix the problem and save "+
		"again before stopping e-AmuseLink; see docs/REMOTE.md, \"Changes that could not be saved\"", e.ID, e.Err)
}

func (e *NotSavedError) Unwrap() []error { return []error{ErrNotSaved, e.Err} }

// ErrAlreadyRevoked is Revoke's error for a credential whose revocation is already saved.
var ErrAlreadyRevoked = errors.New("that credential is already revoked")

// Registry is the list of credentials, shared by the listener, which checks it on every connection and request, and
// whatever changes it. A change takes effect at once. An issued credential is recorded only once it is saved; a
// revocation holds at once and, if it cannot be saved, stays pending (Unsaved) until a later save succeeds.
type Registry struct {
	path string

	mu      sync.RWMutex
	clients []Client
	byPrint map[string]int
	unsaved error           // the last save's error while the list differs from the file; nil when saved
	pending map[string]bool // credentials whose revocation is not saved
	notes   []string
}

type registryFile struct {
	Version int      `json:"version"`
	Clients []Client `json:"clients"`
}

// parseRegistry reads a list and refuses anything e-AmuseLink would not have written: unknown fields or versions,
// trailing data, too many entries, malformed or duplicate IDs and fingerprints, bad names and times.
func parseRegistry(data []byte) ([]Client, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var f registryFile
	if err := dec.Decode(&f); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("data after the list")
	}
	if f.Version != 1 {
		return nil, fmt.Errorf("version %d is not one this e-AmuseLink knows", f.Version)
	}
	if len(f.Clients) > maxClients {
		return nil, fmt.Errorf("%d entries, more than the %d there can be", len(f.Clients), maxClients)
	}
	ids, prints := map[string]bool{}, map[string]bool{}
	for i, c := range f.Clients {
		err := c.check()
		switch {
		case err != nil:
		case ids[c.ID]:
			err = errors.New("its ID is recorded twice")
		case prints[c.Fingerprint]:
			err = errors.New("its sha256 is recorded twice")
		}
		if err != nil {
			return nil, fmt.Errorf("entry %d is damaged: %v", i+1, err)
		}
		ids[c.ID], prints[c.Fingerprint] = true, true
	}
	return f.Clients, nil
}

// OpenRegistry reads the list at path. A missing file is an empty list, written when first changed: no client is
// authorized. A damaged one is an error, so that nothing is served on a guess.
//
// It completes an interrupted save. A save writes path.tmp in full, syncs it, moves it to path.new, then over path,
// and never deletes path.new first, so a path.new is complete and left only by a save that did not finish. It is
// merged with path rather than trusted to be newer: credentials are never removed from the list and revocations are
// permanent, so the merge keeps every credential either holds and every revocation either records, at its earlier
// time. An older path.new therefore cannot undo a revocation saved in path (or restored there), and a newer one
// loses nothing. Revocation markers (see revokeMarker) are then applied to the merged list.
//
// The result is saved once, and only that save removes path.new and the markers. If it cannot be saved, the result
// still holds in this process and is reported by Unsaved; path.new and the markers stay, so the next start recovers
// the same state. Notes says what it did.
func OpenRegistry(path string) (*Registry, error) {
	r := &Registry{path: path, byPrint: map[string]int{}, pending: map[string]bool{}}

	var onDisk []Client
	data, err := readSmall(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		if onDisk, err = parseRegistry(data); err != nil {
			return nil, fmt.Errorf("%s: %w; no client can connect until it is repaired or restored, see docs/REMOTE.md",
				path, err)
		}
	}
	r.clients = onDisk

	tmp := path + ".new"
	recovered := false
	if info, err := os.Lstat(tmp); err == nil && info.Mode().IsRegular() {
		if data, err := readSmall(tmp); err == nil {
			if other, perr := parseRegistry(data); perr == nil {
				merged, err := mergeLists(r.clients, other)
				if err != nil {
					return nil, fmt.Errorf("%s and %s disagree: %w; see docs/REMOTE.md", path, filepath.Base(tmp), err)
				}
				r.clients, recovered = merged, true
				r.notes = append(r.notes, "completed an interrupted save of the credentials list")
			} else {
				r.notes = append(r.notes, "ignored an incomplete save of the credentials list ("+filepath.Base(tmp)+")")
			}
		}
	}
	for i, c := range r.clients {
		r.byPrint[c.Fingerprint] = i
	}

	marked, err := r.applyMarkers()
	if err != nil {
		return nil, err
	}

	// What path does not hold yet: revocations from path.new or markers.
	saved := map[string]bool{}
	for _, c := range onDisk {
		if c.Revoked != nil {
			saved[c.ID] = true
		}
	}
	for _, c := range r.clients {
		if c.Revoked != nil && !saved[c.ID] {
			r.pending[c.ID] = true
		}
	}

	switch {
	case recovered || marked:
		if err := r.saveLocked(); err != nil {
			r.notes = append(r.notes, "the credentials list still cannot be saved: "+err.Error())
		}
	default:
		// Markers whose revocations path already holds, or for credentials it does not hold.
		r.removeMarkers()
	}
	return r, nil
}

// applyMarkers revokes, in the list in memory, the credentials that revocation markers name, and reports whether any
// changed. It saves nothing and removes no marker.
func (r *Registry) applyMarkers() (bool, error) {
	marks, err := r.markers()
	if err != nil {
		return false, err
	}
	changed := false
	for _, id := range marks {
		i := r.index(id)
		if i < 0 {
			r.notes = append(r.notes, "ignored a revocation marker for an unknown credential")
			continue
		}
		if r.clients[i].Revoked != nil {
			continue // recorded already; the marker is removed by the next save
		}
		at := time.Now().UTC().Truncate(time.Second)
		if info, err := os.Lstat(r.markerPath(id)); err == nil {
			at = info.ModTime().UTC().Truncate(time.Second)
		}
		if at.Before(r.clients[i].Issued) {
			at = r.clients[i].Issued
		}
		next := append([]Client(nil), r.clients...)
		next[i].Revoked = &at
		r.clients = next
		changed = true
		r.notes = append(r.notes, "applied an unsaved revocation of credential "+id+" from its marker file")
	}
	return changed, nil
}

// mergeLists joins two copies of the list: every credential of either, in a's order then b's, each revoked if
// either copy revokes it, at the earlier time. The same ID with different certificates, names or dates, or the same
// certificate under two IDs, is damage and an error. More than the maximum number of credentials is an error.
func mergeLists(a, b []Client) ([]Client, error) {
	out := append([]Client(nil), a...)
	byID := map[string]int{}
	prints := map[string]string{}
	for i, c := range out {
		byID[c.ID] = i
		prints[c.Fingerprint] = c.ID
	}
	for _, c := range b {
		i, ok := byID[c.ID]
		if !ok {
			if id, dup := prints[c.Fingerprint]; dup {
				return nil, fmt.Errorf("one certificate is recorded as credentials %s and %s", id, c.ID)
			}
			byID[c.ID], prints[c.Fingerprint] = len(out), c.ID
			out = append(out, c)
			continue
		}
		have := out[i]
		if have.Fingerprint != c.Fingerprint || have.Name != c.Name || !have.Issued.Equal(c.Issued) ||
			!have.Expires.Equal(c.Expires) {
			return nil, fmt.Errorf("credential %s is recorded differently", c.ID)
		}
		if c.Revoked != nil && (have.Revoked == nil || c.Revoked.Before(*have.Revoked)) {
			at := *c.Revoked
			out[i].Revoked = &at
		}
	}
	if len(out) > maxClients {
		return nil, fmt.Errorf("together they hold more than %d credentials", maxClients)
	}
	return out, nil
}

// markers returns the IDs that revocation markers beside the list name, in order.
func (r *Registry) markers() ([]string, error) {
	entries, err := os.ReadDir(filepath.Dir(r.path))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	prefix := filepath.Base(r.path) + revokeMarker
	var ids []string
	for _, e := range entries {
		if id, ok := strings.CutPrefix(e.Name(), prefix); ok && idPattern.MatchString(id) && e.Type().IsRegular() {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// Notes says what OpenRegistry recovered or ignored, for the log.
func (r *Registry) Notes() []string { return r.notes }

func (r *Registry) index(id string) int {
	for i, c := range r.clients {
		if c.ID == id {
			return i
		}
	}
	return -1
}

// Authorized returns the credential with the certificate fingerprint given, if it may be used now.
func (r *Registry) Authorized(fingerprint string, now time.Time) (Client, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	i, ok := r.byPrint[fingerprint]
	if !ok {
		return Client{}, false
	}
	c := r.clients[i]
	return c, c.State(now) == "authorized"
}

// List returns every credential, oldest first.
func (r *Registry) List() []Client {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]Client(nil), r.clients...)
}

// Unsaved returns the error of the last save while changes in force are not saved, and the credentials whose
// revocation is not saved; nil when everything is saved.
func (r *Registry) Unsaved() ([]string, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.unsaved == nil {
		return nil, nil
	}
	ids := make([]string, 0, len(r.pending))
	for id := range r.pending {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids, r.unsaved
}

// Save saves the list if changes in force are not saved, and reports whether that succeeded.
func (r *Registry) Save() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.unsaved == nil {
		return nil
	}
	return r.saveLocked()
}

// Add records a new credential. It is recorded only if the list, with any changes not yet saved, can be saved.
func (r *Registry) Add(c Client) error {
	if err := c.check(); err != nil {
		return fmt.Errorf("credential not recorded: %v", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.clients) >= maxClients {
		return fmt.Errorf("%d credentials are recorded, the most there can be", maxClients)
	}
	if _, dup := r.byPrint[c.Fingerprint]; dup || r.index(c.ID) >= 0 {
		return errors.New("that credential is already recorded")
	}
	next := append(append([]Client(nil), r.clients...), c)
	if err := r.write(next); err != nil {
		return err
	}
	r.clients = next
	r.byPrint[c.Fingerprint] = len(next) - 1
	r.saved()
	return nil
}

// Revoke revokes the credential with the ID given. From then on no connection with it is accepted and no further
// request on a connection already open is served; a request already being served completes. If the list cannot be
// saved, the revocation still holds in this process and the error is a *NotSavedError; revoking again, or Save,
// retries the save.
func (r *Registry) Revoke(id string, now time.Time) (Client, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	i := r.index(id)
	if i < 0 {
		return Client{}, errors.New("no credential has that ID")
	}
	if r.clients[i].Revoked != nil {
		if !r.pending[id] {
			return r.clients[i], ErrAlreadyRevoked
		}
		if err := r.saveLocked(); err != nil {
			return r.clients[i], &NotSavedError{ID: id, Marked: r.mark(id), Err: err}
		}
		return r.clients[i], nil
	}
	next := append([]Client(nil), r.clients...)
	at := now.UTC().Truncate(time.Second)
	if at.Before(next[i].Issued) { // the clock went back
		at = next[i].Issued
	}
	next[i].Revoked = &at
	r.clients = next
	r.pending[id] = true
	if err := r.saveLocked(); err != nil {
		return next[i], &NotSavedError{ID: id, Marked: r.mark(id), Err: err}
	}
	return next[i], nil
}

func (r *Registry) markerPath(id string) string { return r.path + revokeMarker + id }

// mark writes id's revocation marker unless it exists, and reports whether it exists now.
func (r *Registry) mark(id string) bool {
	if info, err := os.Lstat(r.markerPath(id)); err == nil {
		return info.Mode().IsRegular()
	}
	return writeNew(r.markerPath(id), nil) == nil
}

// saveLocked saves the list in memory, holding mu for writing.
func (r *Registry) saveLocked() error {
	if err := r.write(r.clients); err != nil {
		r.unsaved = err
		return err
	}
	r.saved()
	return nil
}

// saved records that the file holds the list in memory, and removes the revocation markers it makes redundant.
func (r *Registry) saved() {
	r.unsaved = nil
	r.pending = map[string]bool{}
	r.removeMarkers()
}

func (r *Registry) removeMarkers() {
	ids, _ := r.markers()
	for _, id := range ids {
		os.Remove(r.markerPath(id))
	}
}

func (r *Registry) write(clients []Client) error {
	data, err := json.MarshalIndent(registryFile{Version: 1, Clients: clients}, "", "  ")
	if err != nil {
		return err
	}
	if err := replace(r.path, append(data, '\n')); err != nil {
		return fmt.Errorf("saving %s: %w", r.path, err)
	}
	return nil
}
