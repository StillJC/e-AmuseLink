package remote

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/StillJC/e-AmuseLink/internal/services_manager"
)

// Limits of the remote listener. A cabinet sends a few requests when it starts and a few for each game, each well
// under the game service's 1 MiB request limit; update files are its largest answers. The limits leave room for
// several cabinets behind one client and stop a client, authorized or not, from taking the server's resources.
const (
	// Connections open at once, TLS handshakes included. Further connections wait to be accepted.
	MaxConnections = 64
	// Requests one credential may have in progress at once; more are answered 503.
	MaxClientRequests = 8
	// Requests one credential may send: a burst of this many, then clientRate a second. More are answered 429.
	clientBurst = 120
	clientRate  = 20

	handshakeTimeout = 10 * time.Second // also the time allowed to send a request's headers
	readTimeout      = 30 * time.Second
	// Long enough to send an update file over a slow connection.
	writeTimeout   = 2 * time.Minute
	idleTimeout    = 60 * time.Second
	maxHeaderBytes = 16 << 10
)

var errNotAuthorized = errors.New("this client credential is not authorized on this server")

// Options configures a remote listener.
type Options struct {
	Address     string          // host:port to listen on
	Certificate tls.Certificate // the server's
	Authority   *x509.Certificate
	Registry    *Registry
	Handler     http.Handler // the game service's
	Logger      *log.Logger
	Now         func() time.Time

	maxConnections int // tests lower it
}

// Server is a running remote listener.
type Server struct {
	srv      *http.Server
	ln       net.Listener
	registry *Registry
	log      *log.Logger
	now      func() time.Time

	clientsMu sync.Mutex
	clients   map[string]*clientState

	handshakeFailures atomic.Uint64
	notAuthorized     atomic.Uint64
	serverErrors      atomic.Uint64          // the HTTP server's other messages
	lastLogged        [catCount]atomic.Int64 // when each category was last logged, unix seconds

	// Connections that have not yet sent a request (TLS handshake included), closed at once by Shutdown.
	newMu    sync.Mutex
	newConns map[net.Conn]struct{}
	closing  bool
}

type clientState struct {
	mu       sync.Mutex
	tokens   float64
	refilled time.Time
	lastSeen time.Time
	requests uint64
	refused  uint64 // over a limit
	inFlight int
}

// ClientActivity is what the listener has seen of one credential since it started. Nothing is saved.
type ClientActivity struct {
	LastSeen time.Time
	Requests uint64
	Refused  uint64 // requests over the rate or concurrency limit
}

// Stats counts what the listener refused since it started.
type Stats struct {
	// Connections that did not complete a TLS handshake: no certificate, one not from this server's authority, an
	// expired one, a credential not authorized here, or a connection that does not speak TLS.
	HandshakeFailures uint64
	// Of those, ones with a valid certificate whose credential is revoked or not recorded here, plus requests refused
	// on connections whose credential was revoked while they were open.
	NotAuthorized uint64
	// Other problems the HTTP server reported, such as failed accepts; see the log for their categories.
	ServerErrors uint64
}

// Listen binds the remote listener. Serve starts serving.
func Listen(o Options) (*Server, error) {
	now := o.Now
	if now == nil {
		now = time.Now
	}
	s := &Server{registry: o.Registry, log: o.Logger, now: now, clients: map[string]*clientState{},
		newConns: map[net.Conn]struct{}{}}

	pool := x509.NewCertPool()
	pool.AddCert(o.Authority)
	cfg := &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{o.Certificate},
		// The standard library checks the certificate's chain to the authority, its validity and that it is a client
		// certificate; VerifyConnection then checks that its credential is authorized here.
		ClientAuth: tls.RequireAndVerifyClientCert,
		ClientCAs:  pool,
		// TLS 1.3 suites are not configurable and all are AEAD. For TLS 1.2, only ECDHE with an AEAD cipher, for the
		// server's ECDSA key.
		CipherSuites: []uint16{
			tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
			tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
			tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256,
		},
		// HTTP/1.0, which the original games send, and HTTP/1.1. A client that offers no ALPN is accepted too; one
		// that offers only other protocols, such as h2 alone, is refused by the handshake.
		NextProtos: []string{"http/1.1", "http/1.0"},
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errNotAuthorized
			}
			if _, ok := s.registry.Authorized(Fingerprint(cs.PeerCertificates[0]), s.now()); !ok {
				s.notAuthorized.Add(1)
				return errNotAuthorized
			}
			return nil
		},
	}

	ln, err := net.Listen("tcp", o.Address)
	if err != nil {
		return nil, err
	}
	limit := o.maxConnections
	if limit == 0 {
		limit = MaxConnections
	}
	s.ln = tls.NewListener(newLimitListener(ln, limit), cfg)
	s.srv = &http.Server{
		Handler:           s.authorize(o.Handler),
		ReadHeaderTimeout: handshakeTimeout, // with ReadTimeout and WriteTimeout, also bounds the handshake
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		// No HTTP/2: requests are framed as HTTP/1.x, as the original games frame them, so a client can carry a
		// cabinet's request bytes unchanged.
		TLSNextProto: map[string]func(*http.Server, *tls.Conn, http.Handler){},
		ErrorLog:     log.New(errorLog{s}, "", 0),
		ConnState:    s.track,
	}
	return s, nil
}

// track keeps the connections that have not sent a request yet, closes one that arrives during Shutdown, and counts
// failed handshakes.
//
// A failed handshake is counted from the connection itself: closed with its TLS handshake not complete. net/http's
// own messages are not relied on, since which failures it reports differs between Go versions (before Go 1.23 a
// plain HTTP request to the TLS port is answered 400 without a message). Each connection closes once, so each
// failure is counted once; connections closed by Shutdown are not counted.
func (s *Server) track(c net.Conn, st http.ConnState) {
	if st == http.StateClosed {
		if tc, ok := c.(*tls.Conn); ok && !tc.ConnectionState().HandshakeComplete {
			s.newMu.Lock()
			closing := s.closing
			s.newMu.Unlock()
			if !closing {
				s.handshakeFailures.Add(1)
				s.logCategory(catHandshake)
			}
		}
	}
	s.newMu.Lock()
	defer s.newMu.Unlock()
	if st != http.StateNew {
		delete(s.newConns, c)
		return
	}
	if s.closing {
		c.Close()
		return
	}
	s.newConns[c] = struct{}{}
}

// Address is the bound address.
func (s *Server) Address() string { return s.ln.Addr().String() }

// Serve serves until Shutdown; it returns http.ErrServerClosed then.
func (s *Server) Serve() error { return s.srv.Serve(s.ln) }

// Shutdown stops accepting connections and waits for requests in progress, like http.Server.Shutdown. Connections
// that have not sent a request yet, such as one stalled in its TLS handshake, are closed at once rather than after
// the five seconds net/http would wait: no request of theirs has been read, so nothing is lost.
func (s *Server) Shutdown(ctx context.Context) error {
	s.newMu.Lock()
	s.closing = true
	for c := range s.newConns {
		c.Close()
	}
	s.newConns = map[net.Conn]struct{}{}
	s.newMu.Unlock()
	return s.srv.Shutdown(ctx)
}

// Stats returns the listener's counts.
func (s *Server) Stats() Stats {
	return Stats{HandshakeFailures: s.handshakeFailures.Load(), NotAuthorized: s.notAuthorized.Load(),
		ServerErrors: s.serverErrors.Load()}
}

// Activity returns what the listener has seen of each credential, by ID.
func (s *Server) Activity() map[string]ClientActivity {
	s.clientsMu.Lock()
	defer s.clientsMu.Unlock()
	out := make(map[string]ClientActivity, len(s.clients))
	for id, c := range s.clients {
		c.mu.Lock()
		out[id] = ClientActivity{LastSeen: c.lastSeen, Requests: c.requests, Refused: c.refused}
		c.mu.Unlock()
	}
	return out
}

// authorize serves a request only while its connection's credential is authorized, within the credential's limits.
// The credential's ID, from the TLS connection, is what the game service is told; nothing the client sends in the
// request itself can change it.
func (s *Server) authorize(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		now := s.now()
		c, ok := s.registry.Authorized(Fingerprint(r.TLS.PeerCertificates[0]), now)
		if !ok {
			// Revoked or expired while the connection was open.
			s.notAuthorized.Add(1)
			w.Header().Set("Connection", "close")
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		st := s.client(c.ID, now)
		status := st.admit(now)
		if status != 0 {
			http.Error(w, http.StatusText(status), status)
			return
		}
		defer st.done()
		next.ServeHTTP(w, r.WithContext(services_manager.WithClient(r.Context(), c.ID)))
	})
}

func (s *Server) client(id string, now time.Time) *clientState {
	s.clientsMu.Lock()
	defer s.clientsMu.Unlock()
	st := s.clients[id]
	if st == nil {
		// At most one entry per credential the registry authorizes, so the map is bounded by the registry.
		st = &clientState{tokens: clientBurst, refilled: now}
		s.clients[id] = st
	}
	return st
}

// admit takes a request in, or returns the status that refuses it.
func (c *clientState) admit(now time.Time) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lastSeen = now
	c.tokens += now.Sub(c.refilled).Seconds() * clientRate
	if c.tokens > clientBurst {
		c.tokens = clientBurst
	}
	c.refilled = now
	switch {
	case c.tokens < 1:
		c.refused++
		return http.StatusTooManyRequests
	case c.inFlight >= MaxClientRequests:
		c.refused++
		return http.StatusServiceUnavailable
	}
	c.tokens--
	c.inFlight++
	c.requests++
	return 0
}

func (c *clientState) done() {
	c.mu.Lock()
	c.inFlight--
	c.mu.Unlock()
}

// errorLog receives the HTTP server's own messages. Their text is never logged: net/http's messages can quote what a
// client sent (protocols it offered, malformed request parts) and name its address. Each message is sorted into a
// category by its fixed prefix, counted, and the category's fixed description logged at most once a minute. Its
// handshake messages are ignored: failed handshakes are counted and logged from the connections (see track).
type errorLog struct{ s *Server }

// Categories of the HTTP server's messages. Their descriptions are the only text logged.
const (
	catHandshake = iota // a TLS handshake failed: anyone who can reach the port can cause one
	catAccept           // accepting a connection failed
	catPanic            // a handler panicked (the game service recovers its own; this is a fallback)
	catOther            // anything else
	catCount
)

var categoryText = [catCount]string{
	catHandshake: "a connection failed its TLS handshake (no valid, authorized client certificate, or not TLS)",
	catAccept:    "accepting a connection failed; the listener keeps trying",
	catPanic:     "a request failed inside the server",
	catOther:     "the HTTP server reported a problem with a connection (details are not logged)",
}

func category(msg string) int {
	switch {
	case strings.Contains(msg, "TLS handshake error"):
		return catHandshake
	case strings.HasPrefix(msg, "http: Accept error"):
		return catAccept
	case strings.HasPrefix(msg, "http: panic serving"):
		return catPanic
	}
	return catOther
}

func (e errorLog) Write(p []byte) (int, error) {
	cat := category(string(p))
	if cat == catHandshake {
		return len(p), nil // counted from the connection, see track
	}
	e.s.serverErrors.Add(1)
	e.s.logCategory(cat)
	return len(p), nil
}

// logCategory logs a category's fixed description, at most once a minute.
func (s *Server) logCategory(cat int) {
	now := s.now().Unix()
	last := s.lastLogged[cat].Load()
	if now-last >= 60 && s.lastLogged[cat].CompareAndSwap(last, now) {
		s.log.Printf("remote: %s; further ones this minute are counted, not logged", categoryText[cat])
	}
}

// limitListener accepts at most n connections at once; Accept waits while n are open.
type limitListener struct {
	net.Listener
	sem       chan struct{}
	done      chan struct{}
	closeOnce sync.Once
}

func newLimitListener(ln net.Listener, n int) *limitListener {
	return &limitListener{Listener: ln, sem: make(chan struct{}, n), done: make(chan struct{})}
}

func (l *limitListener) Accept() (net.Conn, error) {
	select {
	case l.sem <- struct{}{}:
	case <-l.done:
		return nil, net.ErrClosed
	}
	c, err := l.Listener.Accept()
	if err != nil {
		<-l.sem
		return nil, err
	}
	return &limitConn{Conn: c, release: func() { <-l.sem }}, nil
}

func (l *limitListener) Close() error {
	l.closeOnce.Do(func() { close(l.done) })
	return l.Listener.Close()
}

type limitConn struct {
	net.Conn
	once    sync.Once
	release func()
}

func (c *limitConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}
