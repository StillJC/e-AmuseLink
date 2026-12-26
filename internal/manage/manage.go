// Package manage is e-AmuseLink's management interface: pages served to a browser on this computer, on their own
// listener, separate from the game service's. It shows and controls the server through internal/app and does
// nothing app does not offer.
//
// Security model. The listener is on 127.0.0.1 only, and its one origin is http://127.0.0.1:port. By default the page
// opens without signing in: whoever can use this computer, and any program on it, may manage the server. Web pages in
// the user's browser can send requests here too, and they are not trusted:
//   - A request must name this listener in its Host header (127.0.0.1:port), which defeats DNS rebinding: a page on
//     another site that resolves its name to 127.0.0.1 still sends its own name. A GET for localhost:port is sent to
//     the 127.0.0.1 address, so that there is one origin; anything else for localhost is refused.
//   - Another site may lead the browser to a page here, as a link does, and nothing else: what the browser says it
//     loads for another site (Sec-Fetch-Site) as part of a page or from a script is refused.
//   - Every POST must come from a page of this listener (its Origin header) and carry the session's CSRF token.
//     No GET changes anything. No response allows cross-origin reading (no CORS headers), and a Content-Security-
//     Policy allows only this listener's own scripts, styles and images, and no framing.
//
// Sign-in. With remote connections enabled, or as management.sign_in says, every page but the sign-in page needs a
// session of its own. It is started with a one-time access code, valid for five minutes, that the person who started
// e-AmuseLink receives on its console, in a link whose code is in the URL fragment, which browsers never send to
// servers or in Referer headers; the sign-in page's script sends it in a POST and removes it from the address bar and
// history entry. The session cookie is HttpOnly and SameSite=Strict, and is not Secure, as the listener is plain HTTP.
//
// Limits of sign-in. It does not protect against programs running as the same user, which can read the console, the
// data folder and this process. Nor does it protect the session cookie from other web servers on 127.0.0.1: browsers
// send a host's cookies to every port of it, so a server on another port of 127.0.0.1, run by any user of this
// computer, receives the cookie when this browser visits it, and could use it here until the session ends (on
// sign-out, after two hours unused, after twelve hours, or when e-AmuseLink exits). The port in the cookie's name
// only keeps two e-AmuseLink instances from overwriting each other's cookie; neither it, SameSite nor the Host
// check changes which servers receive it. Signing out when done limits the exposure. HTTPS alone would not close
// this gap, since cookies are not kept apart by port: a Secure cookie still reaches an HTTPS server on another port
// of the same host. Keeping the credential out of cookies is recorded for S6.
package manage

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/StillJC/e-AmuseLink/internal/app"
	"github.com/StillJC/e-AmuseLink/internal/config"
	"github.com/StillJC/e-AmuseLink/internal/gameplay"
)

// Assets are files of the e-AmuseLink repository shown by the interface; main embeds them.
type Assets struct {
	Logo    []byte // PNG
	Icon    []byte // ICO
	Notices string // THIRD_PARTY_NOTICES.md
	License string // LICENSE
}

type Options struct {
	App    *app.App
	Assets Assets
	// Where the page's address and access links are printed: the console of the person who started e-AmuseLink. Never
	// the log.
	Console io.Writer
	// Asks the process to shut down; called after the shutdown page has been sent.
	Shutdown func()
	// Tests set the clock.
	Now func() time.Time
}

type Server struct {
	app      *app.App
	assets   Assets
	console  io.Writer
	shutdown func()
	now      func() time.Time
	log      *log.Logger
	signIn   bool // see config.SignInRequired; decided once, at start, and held to by app.Start
	auth     *auth
	pages    map[string]*template.Template
	// Parts of pages that scripts load on their own: the Overview's gameplay section and the Cabinets page's list.
	fragments *template.Template
	gameplay  *gameplay.Service

	// Set by Listen.
	srv    *http.Server
	ln     net.Listener
	port   string
	origin string // http://127.0.0.1:port

	// One operation at a time from the interface: a second is refused, not queued, while the first runs.
	busy      sync.Mutex
	operation atomic.Value // string: the running operation's name, or ""
	// Set, holding busy, when the application begins to shut down: no operation starts after it.
	closing atomic.Bool

	lastCheck atomic.Pointer[checkResult]
	linkMu    sync.Mutex
	lastLink  time.Time
}

func New(opts Options) (*Server, error) {
	if opts.App == nil || opts.Console == nil || opts.Shutdown == nil {
		return nil, errors.New("manage: App, Console and Shutdown are required")
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	cfg, err := opts.App.Config()
	if err != nil {
		return nil, err
	}
	pages, err := parsePages()
	if err != nil {
		return nil, err
	}
	fragments, err := template.New("summary.html").Funcs(templateFuncs).ParseFS(web, "web/parts.html", "web/summary.html")
	if err != nil {
		return nil, err
	}
	s := &Server{
		app:      opts.App,
		assets:   opts.Assets,
		console:  opts.Console,
		shutdown: opts.Shutdown,
		now:      now,
		log:      log.New(opts.App.LogOutput(), "", log.LstdFlags),
		signIn:   cfg.SignIn,
		auth:     newAuth(now, cfg.SignIn),
		pages:    pages,

		fragments: fragments,
		gameplay:  gameplay.New(opts.App),
	}
	s.gameplay.Log = s.log.Printf
	s.operation.Store("")
	s.app.SetManagementSignIn(s.signIn)
	return s, nil
}

// Listen binds the management listener. Only 127.0.0.1 is accepted, as config.Validate requires: the Host check,
// the access links and the session cookie all use that one address. A port in use is an error: no other port is
// tried, since the address is what the person using it expects.
func (s *Server) Listen(address string) error {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("management address %q: %w", address, err)
	}
	if host != config.ManagementHost {
		return fmt.Errorf("management address %q: only %s is allowed", address, config.ManagementHost)
	}
	ln, err := net.Listen("tcp4", address)
	if err != nil {
		return fmt.Errorf("the management page cannot listen on %s (is another program, or another e-AmuseLink, "+
			"using the port? Change management.port in config.yml): %w", address, err)
	}
	_, port, _ = net.SplitHostPort(ln.Addr().String())
	s.ln, s.port = ln, port
	s.origin = "http://" + net.JoinHostPort(host, port)
	s.srv = &http.Server{
		Handler:           s.routes(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		// Restore and check can take a while on a large database.
		WriteTimeout:   10 * time.Minute,
		IdleTimeout:    60 * time.Second,
		MaxHeaderBytes: 16 << 10,
		ErrorLog:       s.log,
	}
	s.log.Printf("management page listening on %s", ln.Addr())
	return nil
}

// Address is the bound address, host:port.
func (s *Server) Address() string { return s.ln.Addr().String() }

// Serve serves until Shutdown; it returns nil then.
func (s *Server) Serve() error {
	if err := s.srv.Serve(s.ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Shutdown refuses new operations, waits for the one running, if any, to finish (an operation is never cut short:
// its own time limit bounds it), then stops the listener and waits up to wait for other requests in progress.
// Those still running then are cut off, and an error says so. After Shutdown, no operation of the interface uses
// the application, which can then be closed.
func (s *Server) Shutdown(wait time.Duration) error {
	s.closing.Store(true)
	if op, _ := s.operation.Load().(string); op != "" {
		fmt.Fprintf(s.console, "waiting for the management page's operation (%s) to finish\n", op)
	}
	s.busy.Lock()
	defer s.busy.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	if err := s.srv.Shutdown(ctx); err != nil {
		return errors.Join(fmt.Errorf("management page requests did not finish: %w", err), s.srv.Close())
	}
	return nil
}

// closingMessage is shown when an operation is refused because the application is shutting down.
const closingMessage = "e-AmuseLink is shutting down; nothing more can be done from this page."

// AccessLink makes a new one-time access code, replacing any earlier one, and returns the link that signs in with
// it. The code is in the fragment, which the browser does not send.
func (s *Server) AccessLink() string {
	return s.origin + "/login#" + s.auth.newCode()
}

// PrintAccessLink prints a new access link to the console, and returns it.
func (s *Server) PrintAccessLink() string {
	link := s.AccessLink()
	fmt.Fprintf(s.console, "\nManagement page: %s\n  (signs in one browser once, within %d minutes; "+
		"the sign-in page can print a new link here)\n\n", link, int(codeLifetime/time.Minute))
	return link
}

// PrintLink prints on the console the link that opens the page, and returns it: the page's address, which stays the
// same, or with sign-in an access link.
func (s *Server) PrintLink() string {
	if s.signIn {
		return s.PrintAccessLink()
	}
	fmt.Fprintf(s.console, "\nManagement page: %s\n\n", s.origin)
	return s.origin
}

func (s *Server) cookieName() string { return "eamuselink_session_" + s.port }

// The Host header value that names this listener: its one origin's.
func (s *Server) allowedHost(host string) bool {
	return host == config.ManagementHost+":"+s.port
}

// sameOrigin reports whether a POST came from a page of this listener, by its Origin header, which browsers send with
// every POST. A missing or "null" Origin is refused.
func (s *Server) sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" || o == "null" {
		return false
	}
	u, err := url.Parse(o)
	return err == nil && u.Scheme == "http" && u.Host == r.Host && u.Path == "" && u.RawQuery == ""
}

const csp = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; " +
	"form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

// guard applies to every request: Host check, security headers and a body limit.
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		// Same-origin requests keep their Origin header, which the POST check needs; no other site is told where a
		// link from here was followed from.
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")

		if !s.allowedHost(r.Host) {
			// localhost cannot be a rebinding page's name: the person typed it. Pages are sent to the one origin;
			// the fragment, if any, stays with the browser through the redirect.
			if r.Host == "localhost:"+s.port && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
				http.Redirect(w, r, s.origin+r.URL.RequestURI(), http.StatusTemporaryRedirect)
				return
			}
			http.Error(w, "This address is not the e-AmuseLink management page. Use "+s.origin+".",
				http.StatusMisdirectedRequest)
			return
		}
		if foreign(r) {
			http.Error(w, "Refused: this request came from another site.", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		next.ServeHTTP(w, r)
	})
}

// foreign reports whether the browser says that a page of another site made the request, other than by leading the
// browser here, as a link does. Every current browser sends these headers; their absence proves nothing, and nothing
// that changes the server relies on them.
func foreign(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "cross-site", "same-site": // another port of 127.0.0.1 is the same site
		return !((r.Method == http.MethodGet || r.Method == http.MethodHead) &&
			r.Header.Get("Sec-Fetch-Mode") == "navigate" && r.Header.Get("Sec-Fetch-Dest") == "document")
	}
	return false
}

// recoverPanics answers a request whose handler panicked with a plain error, and logs only route, the fixed pattern
// the handler was registered with (such as "GET /players/{id}"), and the stack, which holds function names and
// addresses but not string contents. Nothing taken from the request is logged: not its path, query, headers or
// body. net/http's own recovery would log the panic's value, which could hold anything the handler had; it is not
// logged here.
func (s *Server) recoverPanics(route string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			if v == http.ErrAbortHandler {
				panic(v)
			}
			s.log.Printf("management page: internal error in %s\n%s", route, debug.Stack())
			http.Error(w, "Internal error: nothing more was done. The log has details.", http.StatusInternalServerError)
		}()
		next.ServeHTTP(w, r)
	})
}

// sessionID returns the ID of the session a request belongs to, which need not be valid, or "".
func (s *Server) sessionID(r *http.Request) string {
	if !s.signIn {
		return s.auth.shared
	}
	c, err := r.Cookie(s.cookieName())
	if err != nil {
		return ""
	}
	return c.Value
}

type request struct {
	session string
	csrf    string
	flash   []flash
}

// page wraps a GET handler that needs a session; without one, the browser is sent to sign in.
func (s *Server) page(h func(http.ResponseWriter, *http.Request, request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := s.sessionID(r)
		csrf, flashes, ok := s.auth.use(id)
		if !ok {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		h(w, r, request{session: id, csrf: csrf, flash: flashes})
	}
}

// api wraps a GET handler for the page scripts; without a session it answers 401.
func (s *Server) api(h func(http.ResponseWriter, *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.auth.check(s.sessionID(r)); !ok {
			http.Error(w, "sign in again", http.StatusUnauthorized)
			return
		}
		h(w, r)
	}
}

// action wraps a POST handler that changes something: it needs a session, a same-origin request and the session's
// CSRF token. The handler returns the page to go back to.
func (s *Server) action(h func(http.ResponseWriter, *http.Request, request) string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.sameOrigin(r) {
			http.Error(w, "Refused: this request did not come from the e-AmuseLink management page.", http.StatusForbidden)
			return
		}
		id := s.sessionID(r)
		csrf, ok := s.auth.check(id)
		if !ok {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Refused: the form could not be read.", http.StatusBadRequest)
			return
		}
		if !s.auth.csrfMatches(id, r.PostForm.Get("csrf")) {
			if !s.signIn {
				// Most likely a page left open while e-AmuseLink was restarted. Shown anew, it works again.
				s.auth.addFlash(id, flash{"error", "Nothing was done: that page was from before e-AmuseLink was last " +
					"started. It is up to date now; try again."})
				http.Redirect(w, r, pageOf(r.URL.Path), http.StatusSeeOther)
				return
			}
			http.Error(w, "Refused: the form has expired. Go back, reload the page and try again.", http.StatusForbidden)
			return
		}
		if back := h(w, r, request{session: id, csrf: csrf}); back != "" {
			http.Redirect(w, r, back, http.StatusSeeOther)
		}
	}
}

// pageOf returns the page that has the form for an action.
func pageOf(action string) string {
	for _, p := range []string{"/config", "/database", "/remote", "/shutdown"} {
		if action == p || strings.HasPrefix(action, p+"/") {
			return p
		}
	}
	return "/"
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	// Each route recovers from panics under its own pattern, the label its log entry uses.
	handle := func(pattern string, h http.Handler) { mux.Handle(pattern, s.recoverPanics(pattern, h)) }
	static, _ := fs.Sub(web, "web/static")
	handle("GET /static/", http.StripPrefix("/static/", s.staticFiles(static)))
	handle("GET /favicon.ico", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { s.serveAsset(w, r, "icon.ico") }))

	handle("GET /login", http.HandlerFunc(s.loginPage)) // without sign-in, leads to the Overview
	if s.signIn {
		handle("POST /login", http.HandlerFunc(s.login))
		handle("POST /login/link", http.HandlerFunc(s.newLink))
		handle("POST /logout", s.action(s.logout))
	}

	handle("GET /{$}", s.page(s.overview))
	handle("GET /config", s.page(s.configPage))
	handle("GET /database", s.page(s.databasePage))
	handle("GET /database/restore", s.page(s.restorePage))
	handle("GET /cabinets", s.page(s.cabinetsPage))
	handle("GET /remote", s.page(s.remotePage))
	handle("GET /logs", s.page(s.logsPage))
	handle("GET /about", s.page(s.aboutPage))
	handle("GET /about/notices", s.page(s.textPage(func() string { return s.assets.Notices })))
	handle("GET /about/license", s.page(s.textPage(func() string { return s.assets.License })))
	handle("GET /shutdown", s.page(s.shutdownPage))

	handle("GET /games", s.page(s.gamesPage))
	handle("GET /players", s.page(s.playersPage))
	handle("GET /players/{id}", s.page(s.playerPage))
	handle("GET /rankings", s.page(s.rankingsPage))
	handle("GET /stats", s.page(s.statsPage))

	handle("GET /api/status", s.api(s.statusJSON))
	handle("GET /api/gameplay", s.api(s.gameplaySummary))
	handle("GET /api/cabinets", s.api(s.cabinetsPart))
	handle("GET /api/logs", s.api(s.logsJSON))

	handle("POST /service/start", s.action(s.startService))
	handle("POST /service/stop", s.action(s.stopService))
	handle("POST /service/restart", s.action(s.restartService))
	handle("POST /config", s.action(s.saveConfig))
	handle("POST /database/backup", s.action(s.backup))
	handle("POST /database/check", s.action(s.check))
	handle("POST /database/restore", s.action(s.restore))
	handle("POST /shutdown", s.action(s.shutdownApp))
	handle("POST /remote/authorize", s.action(s.authorizeRemote))
	handle("POST /remote/revoke", s.action(s.revokeRemote))
	handle("POST /remote/save", s.action(s.saveRemote))
	return s.guard(mux)
}

// run runs one operation of the interface, unless another is running or the application is shutting down; it
// returns false then.
func (s *Server) run(name string, f func()) bool {
	if !s.busy.TryLock() {
		return false
	}
	defer s.busy.Unlock()
	if s.closing.Load() {
		return false
	}
	s.operation.Store(name)
	defer s.operation.Store("")
	f()
	return true
}

func (s *Server) busyMessage() string {
	if s.closing.Load() {
		return closingMessage
	}
	if op, _ := s.operation.Load().(string); op != "" {
		return "Another operation (" + op + ") is in progress. Wait for it to finish, then try again."
	}
	return "Another operation is in progress. Wait for it to finish, then try again."
}

// operationContext is for operations started from the interface: they continue if the browser goes away, but not
// for ever.
func operationContext(r *http.Request, limit time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(r.Context()), limit)
}

func itoa(n uint64) string { return strconv.FormatUint(n, 10) }
