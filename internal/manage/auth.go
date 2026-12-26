package manage

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"sync"
	"time"
)

// Sessions of the management interface. Without sign-in there is one, for every browser, which lasts as long as this
// process: it carries the CSRF token and the messages for the next page, and proves nothing about who uses it. With
// sign-in, a one-time access code, given on the console in the access link, is exchanged for a session kept in a
// cookie. Codes and session IDs are 256-bit random values; they are never logged.
const (
	codeLifetime = 5 * time.Minute
	sessionIdle  = 2 * time.Hour
	sessionLimit = 12 * time.Hour
	maxSessions  = 8
)

type session struct {
	csrf    string
	created time.Time
	seen    time.Time
	flash   []flash
}

type flash struct {
	Kind string // "ok" or "error"
	Text string
}

type auth struct {
	mu  sync.Mutex
	now func() time.Time

	code        string // the one access code that is valid, or ""
	codeExpires time.Time

	shared string // the ID of the one session used without sign-in, or ""

	// Keyed by the SHA-256 of the session ID, so that looking one up takes no time that depends on the ID.
	sessions map[[32]byte]*session
}

func newAuth(now func() time.Time, signIn bool) *auth {
	a := &auth{now: now, sessions: map[[32]byte]*session{}}
	if !signIn {
		a.shared = random()
		a.sessions[sha256.Sum256([]byte(a.shared))] = &session{csrf: random()}
	}
	return a
}

// Test seam.
var randRead = rand.Read

func random() string {
	b := make([]byte, 32)
	// go.mod allows Go 1.22, whose crypto/rand.Read can fail (from Go 1.24 it never returns an error). No code or
	// session is ever made from bytes that are not random: the request fails instead (see recoverPanics), and at
	// startup, e-AmuseLink.
	if _, err := randRead(b); err != nil {
		panic("manage: no random numbers for a credential: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// newCode makes a new access code, which replaces any earlier one.
func (a *auth) newCode() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.code = random()
	a.codeExpires = a.now().Add(codeLifetime)
	return a.code
}

// redeem exchanges a valid access code for a new session, and returns the session's ID. The code is then used up.
func (a *auth) redeem(code string) (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	if a.code == "" || !now.Before(a.codeExpires) || subtle.ConstantTimeCompare([]byte(code), []byte(a.code)) != 1 {
		return "", false
	}
	a.code = ""

	a.expire(now)
	if len(a.sessions) >= maxSessions {
		var oldest [32]byte
		var oldestSeen time.Time
		for k, s := range a.sessions {
			if oldestSeen.IsZero() || s.seen.Before(oldestSeen) {
				oldest, oldestSeen = k, s.seen
			}
		}
		delete(a.sessions, oldest)
	}
	id := random()
	a.sessions[sha256.Sum256([]byte(id))] = &session{csrf: random(), created: now, seen: now}
	return id, true
}

func (a *auth) expire(now time.Time) {
	if a.shared != "" {
		return
	}
	for k, s := range a.sessions {
		if !now.Before(s.seen.Add(sessionIdle)) || !now.Before(s.created.Add(sessionLimit)) {
			delete(a.sessions, k)
		}
	}
}

// use returns the session's CSRF token and pending messages, which it clears, and marks the session used; ok is
// false for an unknown or expired session.
func (a *auth) use(id string) (csrf string, flashes []flash, ok bool) {
	if id == "" {
		return "", nil, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	a.expire(now)
	s := a.sessions[sha256.Sum256([]byte(id))]
	if s == nil {
		return "", nil, false
	}
	s.seen = now
	flashes, s.flash = s.flash, nil
	return s.csrf, flashes, true
}

// check marks a valid session used and returns its CSRF token, leaving its messages for the next page.
func (a *auth) check(id string) (csrf string, ok bool) {
	if id == "" {
		return "", false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	a.expire(now)
	s := a.sessions[sha256.Sum256([]byte(id))]
	if s == nil {
		return "", false
	}
	s.seen = now
	return s.csrf, true
}

// csrfMatches reports whether token is the session's CSRF token; the session must be valid.
func (a *auth) csrfMatches(id, token string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.sessions[sha256.Sum256([]byte(id))]
	return s != nil && token != "" && subtle.ConstantTimeCompare([]byte(token), []byte(s.csrf)) == 1
}

// addFlash keeps a message for the session's next page.
func (a *auth) addFlash(id string, f flash) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if s := a.sessions[sha256.Sum256([]byte(id))]; s != nil && len(s.flash) < 8 {
		s.flash = append(s.flash, f)
	}
}

func (a *auth) end(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if id == a.shared {
		return // it ends with the process
	}
	delete(a.sessions, sha256.Sum256([]byte(id)))
}
