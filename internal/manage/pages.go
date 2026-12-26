package manage

import (
	"bytes"
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/StillJC/e-AmuseLink/internal/app"
	"github.com/StillJC/e-AmuseLink/internal/config"
	"github.com/StillJC/e-AmuseLink/internal/gameplay"
	"github.com/StillJC/e-AmuseLink/internal/remote"
)

//go:embed web
var web embed.FS

// Links on the About page. They are followed only when the person using the page clicks them; nothing is fetched.
const (
	repositoryURL = "https://github.com/StillJC/e-AmuseLink"
	discordURL    = "https://discord.gg/e3ADpmY54f"
	eamoldURL     = "https://github.com/987123879113/eamold"
)

var pageNames = []string{"login", "overview", "config", "database", "restore", "cabinets", "logs", "about", "text",
	"shutdown", "stopped", "games", "players", "player", "rankings", "stats", "unavailable", "remote"}

var templateFuncs = template.FuncMap{
	"clock":    func(t time.Time) string { return t.Format("2006-01-02 15:04:05") },
	"duration": duration,
	"size":     size,
	"num":      num,
	"stamp":    stamp,
	"add":      func(a, b int64) int64 { return a + b },
	"results": func(g *gameplay.Game, rows []gameplay.Result, rank, player bool) resultsView {
		return resultsView{Game: g, Rows: rows, Rank: rank, Player: player}
	},
}

// resultsView is what the results template shows: which columns depend on the game's family.
type resultsView struct {
	Game         *gameplay.Game
	Rows         []gameplay.Result
	Rank, Player bool
}

// stamp writes a stored Unix time in this computer's time zone, or "" for a row stored before times were recorded.
func stamp(t sql.NullInt64) string {
	if !t.Valid {
		return ""
	}
	return time.Unix(t.Int64, 0).Format("2006-01-02 15:04")
}

// num writes a count, int or int64, with thousands separators.
func num(v any) string {
	var n int64
	switch x := v.(type) {
	case int64:
		n = x
	case int:
		n = int64(x)
	case uint64:
		n = int64(x)
	}
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

func parsePages() (map[string]*template.Template, error) {
	pages := map[string]*template.Template{}
	for _, name := range pageNames {
		t, err := template.New("layout.html").Funcs(templateFuncs).ParseFS(web, "web/layout.html", "web/parts.html", "web/"+name+".html")
		if err != nil {
			return nil, err
		}
		pages[name] = t
	}
	return pages, nil
}

// view is what every page's template gets.
type view struct {
	Title   string
	Nav     string // the navigation entry to mark, "" for none
	Signed  bool
	SignOut bool // whether there is a session to sign out of
	CSRF    string
	Flash   []flash
	Version string
	// Credentials whose revocation holds but is not saved: shown on every signed-in page until saved.
	Unsaved []string
	Data    any
}

func (s *Server) render(w http.ResponseWriter, status int, name string, v view) {
	v.Version = s.app.Status().Version
	v.SignOut = v.Signed && s.signIn
	if v.Signed {
		if ids, err := s.app.RemoteUnsaved(); err != nil {
			v.Unsaved = ids
		}
	}
	var b bytes.Buffer
	if err := s.pages[name].Execute(&b, v); err != nil {
		s.log.Printf("management page %s: %v", name, err)
		http.Error(w, "The page could not be shown; see the log.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	w.Write(b.Bytes())
}

func (s *Server) signed(r request, title, nav string, data any) view {
	return view{Title: title, Nav: nav, Signed: true, CSRF: r.csrf, Flash: r.flash, Data: data}
}

// Static files: the embedded stylesheet and script, and the logo and icon from Assets. The types are set here
// rather than taken from the system's table, which on Windows can map .js to text/plain.
var staticTypes = map[string]string{
	".css": "text/css; charset=utf-8",
	".js":  "text/javascript; charset=utf-8",
	".png": "image/png",
	".ico": "image/x-icon",
}

var loaded = time.Now()

func (s *Server) staticFiles(static fs.FS) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := r.URL.Path
		switch name {
		case "logo.png", "icon.ico":
			s.serveAsset(w, r, name)
			return
		}
		data, err := fs.ReadFile(static, name)
		if err != nil || strings.Contains(name, "/") || staticTypes[path.Ext(name)] == "" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", staticTypes[path.Ext(name)])
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeContent(w, r, name, loaded, bytes.NewReader(data))
	})
}

func (s *Server) serveAsset(w http.ResponseWriter, r *http.Request, name string) {
	data := s.assets.Logo
	if name == "icon.ico" {
		data = s.assets.Icon
	}
	if len(data) == 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", staticTypes[path.Ext(name)])
	w.Header().Set("Cache-Control", "private, max-age=86400")
	http.ServeContent(w, r, name, loaded, bytes.NewReader(data))
}

// Sign-in.

var loginNotes = map[string]string{
	"sent": "A new access link is in the e-AmuseLink window.",
	"out":  "You have signed out.",
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auth.check(s.sessionID(r)); ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	var notes []flash
	if n := loginNotes[r.URL.Query().Get("note")]; n != "" {
		notes = append(notes, flash{"ok", n})
	}
	s.render(w, http.StatusOK, "login", view{Title: "Sign in", Flash: notes})
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if !s.sameOrigin(r) {
		http.Error(w, "Refused: this request did not come from the e-AmuseLink management page.", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Refused: the form could not be read.", http.StatusBadRequest)
		return
	}
	id, ok := s.auth.redeem(r.PostForm.Get("code"))
	if !ok {
		s.log.Printf("management page: sign-in refused (access code wrong, already used or expired)")
		s.render(w, http.StatusUnauthorized, "login", view{Title: "Sign in", Flash: []flash{{"error",
			"That access link is wrong, already used or expired. Use the newest link in the e-AmuseLink window, " +
				"or get a new one below."}}})
		return
	}
	http.SetCookie(w, &http.Cookie{Name: s.cookieName(), Value: id, Path: "/", HttpOnly: true,
		SameSite: http.SameSiteStrictMode})
	s.log.Printf("management page: signed in")
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// newLink prints a new access link on the console, at most once every 10 seconds.
func (s *Server) newLink(w http.ResponseWriter, r *http.Request) {
	if !s.sameOrigin(r) {
		http.Error(w, "Refused: this request did not come from the e-AmuseLink management page.", http.StatusForbidden)
		return
	}
	s.linkMu.Lock()
	now := s.now()
	if now.Sub(s.lastLink) >= 10*time.Second {
		s.lastLink = now
		s.PrintAccessLink()
	}
	s.linkMu.Unlock()
	http.Redirect(w, r, "/login?note=sent", http.StatusSeeOther)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request, req request) string {
	id := req.session
	s.auth.end(id)
	http.SetCookie(w, &http.Cookie{Name: s.cookieName(), Value: "", Path: "/", MaxAge: -1, HttpOnly: true,
		SameSite: http.SameSiteStrictMode})
	return "/login?note=out"
}

// Overview and status.

type statusView struct {
	State        string   `json:"state"`
	StateText    string   `json:"stateText"`
	Address      string   `json:"address"`
	ServicesHost string   `json:"servicesHost"`
	Uptime       string   `json:"uptime"`
	Requests     string   `json:"requests"`
	Failures     string   `json:"failures"`
	Cabinets     string   `json:"cabinets"`
	Schema       string   `json:"schema"`
	Busy         string   `json:"busy"`
	Warnings     []string `json:"warnings"`
	CanStart     bool     `json:"canStart"`
	CanStop      bool     `json:"canStop"`
	CanRestart   bool     `json:"canRestart"`
}

var stateText = map[app.State]string{
	app.Stopped:  "Stopped",
	app.Starting: "Starting",
	app.Running:  "Running",
	app.Stopping: "Stopping",
	app.Failed:   "Failed",
}

// listening and advertised describe the game service's addresses; local and lan are "" unless it is on the LAN.
func listening(address, local string) string {
	if local == "" {
		return address
	}
	return address + " (local network), " + local + " (this computer)"
}

func advertised(host, lan string) string {
	if lan == "" {
		return host
	}
	return lan + " (local network), " + host + " (this computer)"
}

func (s *Server) status() statusView {
	st := s.app.Status()
	busy, _ := s.operation.Load().(string)
	v := statusView{
		State:        string(st.State),
		StateText:    stateText[st.State],
		Address:      listening(st.Address, st.LocalAddress),
		ServicesHost: advertised(st.ServicesHost, st.LANServicesHost),
		Requests:     itoa(st.Requests),
		Failures:     itoa(st.Failures),
		Cabinets:     strconv.Itoa(activeCabinets(st.Cabinets)),
		Busy:         busy,
		Warnings:     []string{},
	}
	cfg, cfgErr := s.app.Config()
	if st.State != app.Running {
		v.ServicesHost = ""
		if cfgErr == nil {
			port, local, lan := strconv.Itoa(cfg.Settings.Port), "", ""
			if cfg.LAN {
				local, lan = net.JoinHostPort("127.0.0.1", port), cfg.LANServices
			}
			v.Address = listening(net.JoinHostPort(cfg.Host, port), local) + " (when started)"
			v.ServicesHost = advertised(cfg.Settings.ServicesHost, lan)
		}
	}
	if st.State == app.Running {
		v.Uptime = duration(s.now().Sub(st.StartedAt))
		v.Schema = strconv.Itoa(st.SchemaVersion)
	} else if c := s.lastCheck.Load(); c != nil && c.Schema != "" {
		v.Schema = c.Schema + " (at the check, " + c.At.Format("15:04") + ")"
	} else {
		v.Schema = "read when the game service starts"
	}
	idle := busy == "" && !s.closing.Load()
	if s.closing.Load() {
		v.Busy = "shutting down e-AmuseLink"
	}
	v.CanStart = idle && st.State == app.Stopped
	// Stopping with nothing running here: a stop's wait for requests in progress ended (app.Stop); stopping again
	// waits again.
	v.CanStop = idle && (st.State == app.Running || st.State == app.Failed || st.State == app.Stopping)
	v.CanRestart = idle && st.State == app.Running

	switch {
	case st.State == app.Stopping && idle:
		v.Warnings = append(v.Warnings, "The game service accepts no new requests, but some were still in progress "+
			"when the stop's wait ended, so the database stays open for them. Use Stop again to wait for them once "+
			"more.")
	case st.State == app.Failed:
		v.Warnings = append(v.Warnings, "The game service stopped unexpectedly: "+st.LastError+
			". Stop it to release the database, then start it again.")
	case st.State == app.Stopped && st.LastError != "":
		v.Warnings = append(v.Warnings, "The game service did not start or stop cleanly: "+st.LastError)
	}
	if cfgErr != nil {
		v.Warnings = append(v.Warnings, "config.yml cannot be used: "+cfgErr.Error())
	} else if cfg.SignIn != s.signIn {
		if st.LastError != app.ErrFullRestart.Error() { // or it is said above
			v.Warnings = append(v.Warnings, app.ErrFullRestart.Error()+".")
		}
	} else if st.State == app.Running && st.ConfigDigest != "" && cfg.Digest != st.ConfigDigest {
		v.Warnings = append(v.Warnings, "config.yml has changed since the game service started. Restart the game "+
			"service to use the new settings.")
	}
	if len(s.app.InterruptedRestores()) > 0 {
		v.Warnings = append(v.Warnings, "A database restore was interrupted. See the Database page before starting "+
			"the game service.")
	}
	if st.LogError != "" {
		v.Warnings = append(v.Warnings, "The log file cannot be written: "+st.LogError)
	}
	return v
}

type overviewData struct {
	Status     statusView
	Version    string
	DataDir    string
	Management string
	Opened     time.Time
}

func (s *Server) overview(w http.ResponseWriter, r *http.Request, req request) {
	st := s.app.Status()
	s.render(w, http.StatusOK, "overview", s.signed(req, "Overview", "overview", overviewData{
		Status:     s.status(),
		Version:    st.Version,
		DataDir:    st.DataDir,
		Management: s.Address(),
		Opened:     st.OpenedAt,
	}))
}

func (s *Server) statusJSON(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(s.status())
}

// Game service control.

// The pages an action may return to.
func back(r *http.Request) string {
	switch b := r.PostForm.Get("back"); b {
	case "/", "/database", "/config":
		return b
	}
	return "/"
}

func (s *Server) startService(w http.ResponseWriter, r *http.Request, req request) string {
	id := req.session
	if !s.run("starting the game service", func() { s.start(r, id) }) {
		s.auth.addFlash(id, flash{"error", s.busyMessage()})
	}
	return back(r)
}

func (s *Server) start(r *http.Request, id string) {
	ctx, cancel := operationContext(r, time.Minute)
	defer cancel()
	s.log.Printf("management page: start requested")
	if err := s.app.Start(ctx); err != nil {
		s.auth.addFlash(id, flash{"error", "The game service did not start: " + err.Error()})
		return
	}
	s.auth.addFlash(id, flash{"ok", "The game service is running on " + s.app.Status().Address + "."})
}

func (s *Server) stopService(w http.ResponseWriter, r *http.Request, req request) string {
	id := req.session
	if !s.run("stopping the game service", func() { s.stop(r, id) }) {
		s.auth.addFlash(id, flash{"error", s.busyMessage()})
	}
	return back(r)
}

func (s *Server) stop(r *http.Request, id string) bool {
	ctx, cancel := operationContext(r, stopTime)
	defer cancel()
	s.log.Printf("management page: stop requested")
	if err := s.app.Stop(ctx); err != nil {
		s.auth.addFlash(id, flash{"error", stopFailure(err)})
		return false
	}
	s.auth.addFlash(id, flash{"ok", "The game service is stopped. The management page keeps running."})
	return true
}

// stopTime is how long a stop from the page waits for requests in progress.
var stopTime = 10 * time.Second

func stopFailure(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Sprintf("Requests were still in progress after %v. The game service accepts no new ones, and "+
			"the database stays open for those in progress. Use Stop again to wait for them once more.", stopTime)
	}
	return "The game service did not stop: " + err.Error()
}

func (s *Server) restartService(w http.ResponseWriter, r *http.Request, req request) string {
	id := req.session
	ok := s.run("restarting the game service", func() {
		// Not stopped for a configuration it could not start with.
		if cfg, err := s.app.Config(); err == nil && cfg.SignIn != s.signIn {
			s.auth.addFlash(id, flash{"error", "Nothing was restarted: " + app.ErrFullRestart.Error() + "."})
			return
		}
		if s.stop(r, id) {
			s.start(r, id)
		}
	})
	if !ok {
		s.auth.addFlash(id, flash{"error", s.busyMessage()})
	}
	return back(r)
}

func (s *Server) shutdownPage(w http.ResponseWriter, r *http.Request, req request) {
	s.render(w, http.StatusOK, "shutdown", s.signed(req, "Shut down", "", s.status()))
}

func (s *Server) shutdownApp(w http.ResponseWriter, r *http.Request, req request) string {
	id := req.session
	if r.PostForm.Get("confirm") != "shutdown" {
		return "/shutdown"
	}
	// As an operation of this page, so that it does not overlap a backup, check, restore or configuration change,
	// and nothing starts after it. The game service is stopped here, where its outcome can be shown; the rest (this
	// listener, then the data folder) is released by the process as it exits, after this page has been answered.
	var stopErr error
	ok := s.run("shutting down e-AmuseLink", func() {
		s.log.Printf("management page: shutdown requested")
		ctx, cancel := operationContext(r, stopTime)
		defer cancel()
		if stopErr = s.app.Stop(ctx); stopErr == nil {
			s.closing.Store(true)
		}
	})
	switch {
	case !ok:
		s.auth.addFlash(id, flash{"error", "Nothing was shut down. " + s.busyMessage()})
		return "/"
	case stopErr != nil:
		s.auth.addFlash(id, flash{"error", "Nothing was shut down. " + stopFailure(stopErr)})
		return "/"
	}
	s.auth.end(id)
	s.render(w, http.StatusOK, "stopped", view{Title: "Shut down"})
	s.shutdown()
	return ""
}

// Configuration.

type configForm struct {
	Host, Port, ServicesHost, LANServices, Keepalive, ShopServer, ManagementPort string
}

type hostOption struct{ Value, Label string }

type configData struct {
	Form         configForm
	Digest       string
	Hosts        []hostOption
	Automatic    string // what games on the LAN are told with the form's saved settings, "" when not on the LAN
	DatabaseFile string
	Management   string // the address the running page is on
	Errors       []string
	Running      bool
}

func formOf(c config.Settings) configForm {
	return configForm{
		Host:           c.Host,
		Port:           strconv.Itoa(c.Port),
		ServicesHost:   c.ServicesHost,
		LANServices:    c.LANServices,
		Keepalive:      c.Keepalive,
		ShopServer:     c.ShopServer,
		ManagementPort: strconv.Itoa(c.ManagementPort),
	}
}

func (s *Server) configData(form *configForm) (configData, error) {
	c, err := s.app.Config()
	if err != nil {
		return configData{}, err
	}
	d := configData{Form: formOf(c.Settings), Digest: c.Digest, DatabaseFile: c.DatabaseFile,
		Management: s.Address(), Running: s.app.Status().State == app.Running}
	if form != nil {
		d.Form = *form
	}
	if c.LAN {
		d.Automatic = c.LANServices
	}
	d.Hosts = append(d.Hosts, hostOption{config.ManagementHost, "127.0.0.1: this computer only"})
	for _, a := range app.LANAddresses() {
		d.Hosts = append(d.Hosts, hostOption{a.Address, a.Address + ": local network (" + a.Interface + ")"})
	}
	for _, h := range d.Hosts {
		if h.Value == d.Form.Host {
			return d, nil
		}
	}
	label := d.Form.Host
	if a, err := netip.ParseAddr(d.Form.Host); err == nil && a.IsPrivate() {
		label += ": not an address of this computer now"
	}
	d.Hosts = append(d.Hosts, hostOption{d.Form.Host, label})
	return d, nil
}

func (s *Server) configPage(w http.ResponseWriter, r *http.Request, req request) {
	d, err := s.configData(nil)
	if err != nil {
		req.flash = append(req.flash, flash{"error", "config.yml cannot be read: " + err.Error() +
			". Correct it in a text editor; it is in the data folder."})
		s.render(w, http.StatusOK, "config", s.signed(req, "Configuration", "config", nil))
		return
	}
	s.render(w, http.StatusOK, "config", s.signed(req, "Configuration", "config", d))
}

func (s *Server) saveConfig(w http.ResponseWriter, r *http.Request, req request) string {
	id := req.session
	f := configForm{
		Host:           strings.TrimSpace(r.PostForm.Get("host")),
		Port:           strings.TrimSpace(r.PostForm.Get("port")),
		ServicesHost:   strings.TrimSpace(r.PostForm.Get("services_host")),
		LANServices:    strings.TrimSpace(r.PostForm.Get("lan_services_host")),
		Keepalive:      strings.TrimSpace(r.PostForm.Get("keepalive")),
		ShopServer:     strings.TrimSpace(r.PostForm.Get("shop_server")),
		ManagementPort: strings.TrimSpace(r.PostForm.Get("management_port")),
	}
	if other := strings.TrimSpace(r.PostForm.Get("host_other")); other != "" {
		f.Host = other
	}
	var problems []string
	number := func(label, text string) int {
		n, err := strconv.Atoi(text)
		if err != nil {
			problems = append(problems, label+": enter a whole number from 1 to 65535.")
		}
		return n
	}
	settings := config.Settings{
		Host:           f.Host,
		Port:           number("Game service port", f.Port),
		ServicesHost:   f.ServicesHost,
		LANServices:    f.LANServices,
		Keepalive:      f.Keepalive,
		ShopServer:     f.ShopServer,
		ManagementPort: number("Management page port", f.ManagementPort),
	}

	var changed []string
	var err error
	if len(problems) == 0 {
		if !s.run("saving the configuration", func() {
			changed, err = s.app.UpdateSettings(r.PostForm.Get("digest"), settings)
		}) {
			s.auth.addFlash(id, flash{"error", s.busyMessage()})
			return "/config"
		}
		if err != nil {
			problems = append(problems, strings.Split(strings.TrimPrefix(err.Error(), "invalid configuration:\n"), "\n")...)
		}
	}
	if len(problems) > 0 {
		form := &f
		if errors.Is(err, app.ErrConfigChanged) {
			form = nil // show what the file now says
			problems = []string{"config.yml was changed outside the management page after this page was loaded. " +
				"Nothing was saved; the form now shows the file's current settings."}
		}
		d, rerr := s.configData(form)
		if rerr != nil {
			s.auth.addFlash(id, flash{"error", "config.yml cannot be read: " + rerr.Error()})
			return "/config"
		}
		if form != nil {
			// The submitted values stay tied to the file they were made from: with the file's current digest, the
			// next submission could overwrite a change made since without noticing it.
			d.Digest = r.PostForm.Get("digest")
		}
		for i := range problems {
			problems[i] = strings.TrimSpace(problems[i])
		}
		d.Errors = problems
		s.render(w, http.StatusUnprocessableEntity, "config", s.signed(req, "Configuration", "config", d))
		return ""
	}

	if len(changed) == 0 {
		s.auth.addFlash(id, flash{"ok", "Nothing changed."})
		return "/config"
	}
	note := "Saved " + strings.Join(changed, ", ") + "."
	for _, k := range changed {
		if k == "management.port" {
			note += " The management page moves to the new port when e-AmuseLink is next started."
			break
		}
	}
	if c, err := s.app.Config(); err == nil && c.SignIn != s.signIn {
		note += " Shut e-AmuseLink down and start it again to use the file's settings."
	} else if len(changed) > 1 || changed[0] != "management.port" {
		if s.app.Status().State == app.Running {
			note += " Restart the game service to use the game settings."
		} else {
			note += " The game settings are used when the game service starts."
		}
	}
	if c, err := s.app.Config(); err == nil && c.LAN {
		here := false
		for _, a := range app.LANAddresses() {
			here = here || a.Address == c.Host
		}
		if !here {
			s.auth.addFlash(id, flash{"error", c.Host + " is not an address of this computer now. The game service " +
				"cannot start until it is, or until another address is chosen."})
		}
		if c.Settings.Port != 80 {
			note += " Original cabinets first connect to port 80; for them, use that port."
		}
	}
	s.auth.addFlash(id, flash{"ok", note})
	return "/config"
}

// Database.

type checkResult struct {
	At     time.Time
	OK     bool
	Text   string
	Schema string
}

type backupView struct {
	Name     string
	Size     string
	Modified time.Time
}

type databaseData struct {
	Running     bool
	Path        string
	Size        string
	Schema      string
	LastCheck   *checkResult
	Backups     []backupView
	BackupsDir  string
	Interrupted []string
	Problem     string
}

func (s *Server) databasePage(w http.ResponseWriter, r *http.Request, req request) {
	st := s.app.Status()
	d := databaseData{Running: st.State == app.Running, LastCheck: s.lastCheck.Load(),
		BackupsDir: filepath.Join(st.DataDir, "backups"), Interrupted: s.app.InterruptedRestores()}
	d.Schema = s.status().Schema
	if p, err := s.app.DatabasePath(); err != nil {
		d.Problem = "config.yml cannot be used: " + err.Error()
	} else {
		d.Path = p
		if info, err := os.Stat(p); err == nil {
			d.Size = size(info.Size())
		} else {
			d.Size = "no file yet"
		}
	}
	backups, err := s.app.Backups()
	if err != nil {
		req.flash = append(req.flash, flash{"error", "The backups folder cannot be read: " + err.Error()})
	}
	for _, b := range backups {
		d.Backups = append(d.Backups, backupView{Name: b.Name, Size: size(b.Size), Modified: b.Modified})
	}
	s.render(w, http.StatusOK, "database", s.signed(req, "Database", "database", d))
}

func (s *Server) backup(w http.ResponseWriter, r *http.Request, req request) string {
	id := req.session
	ok := s.run("writing a backup", func() {
		ctx, cancel := operationContext(r, 10*time.Minute)
		defer cancel()
		s.log.Printf("management page: backup requested")
		p, err := s.app.Backup(ctx)
		if err != nil {
			s.auth.addFlash(id, flash{"error", "No backup was written: " + err.Error()})
			return
		}
		s.auth.addFlash(id, flash{"ok", "Backup written and verified: " + filepath.Base(p) + "."})
	})
	if !ok {
		s.auth.addFlash(id, flash{"error", s.busyMessage()})
	}
	return "/database"
}

func (s *Server) check(w http.ResponseWriter, r *http.Request, req request) string {
	id := req.session
	ok := s.run("checking the database", func() {
		ctx, cancel := operationContext(r, 10*time.Minute)
		defer cancel()
		s.log.Printf("management page: integrity check requested")
		res, err := s.app.Check(ctx)
		if err != nil {
			s.auth.addFlash(id, flash{"error", "The check did not run: " + err.Error()})
			return
		}
		c := &checkResult{At: s.now(), OK: res.Integrity == nil}
		c.Schema = fmt.Sprintf("%s, version %d", res.Classification.Kind, res.Classification.UserVersion)
		if c.OK {
			c.Text = "Integrity ok. Schema: " + c.Schema + "."
		} else {
			c.Text = "Integrity problem: " + res.Integrity.Error()
		}
		if !res.Classification.Kind.Migratable() {
			c.OK = false
			c.Text += " This schema is not one e-AmuseLink can use."
		}
		s.lastCheck.Store(c)
		kind := "ok"
		if !c.OK {
			kind = "error"
		}
		s.auth.addFlash(id, flash{kind, c.Text})
	})
	if !ok {
		s.auth.addFlash(id, flash{"error", s.busyMessage()})
	}
	return "/database"
}

type restoreData struct {
	Backup      backupView
	Fingerprint string // what the confirmation is for: the restore is refused if the file has changed since
	Running     bool
	Path        string
}

func (s *Server) restorePage(w http.ResponseWriter, r *http.Request, req request) {
	b, err := s.app.BackupInfo(r.URL.Query().Get("name"))
	if err != nil {
		s.auth.addFlash(req.session, flash{"error", "That backup is not in the backups folder."})
		http.Redirect(w, r, "/database", http.StatusSeeOther)
		return
	}
	p, _ := s.app.DatabasePath()
	s.render(w, http.StatusOK, "restore", s.signed(req, "Restore a backup", "database", restoreData{
		Backup:      backupView{Name: b.Name, Size: size(b.Size), Modified: b.Modified},
		Fingerprint: b.Fingerprint,
		Running:     s.app.Status().State != app.Stopped,
		Path:        p,
	}))
}

func (s *Server) restore(w http.ResponseWriter, r *http.Request, req request) string {
	id := req.session
	name := r.PostForm.Get("name")
	if r.PostForm.Get("confirm") != "replace" {
		s.auth.addFlash(id, flash{"error", "Nothing was restored: tick the box to confirm that the current database " +
			"is to be replaced."})
		return "/database/restore?name=" + url.QueryEscape(name)
	}
	back := "/database"
	ok := s.run("restoring a backup", func() {
		ctx, cancel := operationContext(r, 10*time.Minute)
		defer cancel()
		s.log.Printf("management page: restore requested")
		kept, err := s.app.RestoreBackup(ctx, name, r.PostForm.Get("fingerprint"))
		switch {
		case errors.Is(err, app.ErrNoSuchBackup):
			s.auth.addFlash(id, flash{"error", "Nothing was restored: that backup is not in the backups folder."})
		case errors.Is(err, app.ErrBackupChanged):
			s.auth.addFlash(id, flash{"error", "Nothing was restored: the backup file has changed since this page " +
				"was shown. Check the details below and confirm again."})
			back = "/database/restore?name=" + url.QueryEscape(name)
		case err != nil:
			s.auth.addFlash(id, flash{"error", "Nothing was restored: " + err.Error()})
		case kept != "":
			s.auth.addFlash(id, flash{"ok", "Restored " + name + ". The database it replaced is kept in " + kept + "."})
		default:
			s.auth.addFlash(id, flash{"ok", "Restored " + name + "."})
		}
	})
	if !ok {
		s.auth.addFlash(id, flash{"error", s.busyMessage()})
	}
	return back
}

// Remote clients.

type remoteData struct {
	Status      app.RemoteStatus
	Configured  bool
	Authority   string
	Fingerprint string
	Clients     []app.RemoteClient
	Problem     string
	Unsaved     string // why the credentials list could not be saved, while a revocation is not saved
}

func (s *Server) remotePage(w http.ResponseWriter, r *http.Request, req request) {
	st := s.app.Status()
	d := remoteData{Status: st.Remote}
	if cfg, err := s.app.Config(); err == nil {
		d.Configured = cfg.Remote
	}
	d.Authority, d.Fingerprint, _ = s.app.RemoteAuthority()
	clients, err := s.app.RemoteClients()
	if err != nil {
		d.Problem = "The client credentials list cannot be read: " + err.Error()
	}
	d.Clients = clients
	if _, err := s.app.RemoteUnsaved(); err != nil {
		d.Unsaved = err.Error()
	}
	s.render(w, http.StatusOK, "remote", s.signed(req, "Remote clients", "remote", d))
}

func (s *Server) authorizeRemote(w http.ResponseWriter, r *http.Request, req request) string {
	name := strings.TrimSpace(r.PostForm.Get("name"))
	days, err := strconv.Atoi(r.PostForm.Get("days"))
	if err != nil {
		s.auth.addFlash(req.session, flash{"error", "No credential was issued: the number of days is not a number."})
		return "/remote"
	}
	c, cred, err := s.app.AuthorizeRemote(name, days)
	if err != nil {
		s.auth.addFlash(req.session, flash{"error", "No credential was issued: " + err.Error()})
		return "/remote"
	}
	s.log.Printf("management page: remote client credential %s issued", c.ID)
	// The one copy of the client's key goes to the browser as a download and is not kept.
	h := w.Header()
	h.Set("Content-Type", "application/x-pem-file")
	h.Set("Content-Disposition", `attachment; filename="`+app.CredentialFileName(c)+`"`)
	h.Set("Content-Length", strconv.Itoa(len(cred)))
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	_, err = w.Write(cred)
	if err == nil {
		err = http.NewResponseController(w).Flush()
	}
	if err != nil {
		// The browser did not take the file, so its key exists nowhere: revoke the credential rather than leave
		// it authorized. A file that was sent but not saved by the browser cannot be detected here.
		_, rerr := s.app.RevokeRemote(c.ID)
		s.log.Printf("management page: credential %s revoked: its download did not complete (revoking: %v)", c.ID, rerr)
		s.auth.addFlash(req.session, flash{"error", "Credential " + c.ID + " was revoked: its download did not " +
			"complete. Issue a new one."})
		return ""
	}
	s.auth.addFlash(req.session, flash{"ok", "Credential " + c.ID + " issued, valid until " +
		c.Expires.Local().Format(time.DateOnly) + ", and downloaded as " + app.CredentialFileName(c) +
		". Give the file to the client's operator privately, then delete your copy. If your browser did not save " +
		"the file, revoke this credential and issue a new one."})
	return ""
}

func (s *Server) saveRemote(w http.ResponseWriter, r *http.Request, req request) string {
	if err := s.app.SaveRemote(); err != nil {
		s.auth.addFlash(req.session, flash{"error", "Still not saved: " + err.Error()})
		return "/remote"
	}
	s.log.Printf("management page: remote credentials list saved")
	s.auth.addFlash(req.session, flash{"ok", "The credentials list is saved: every revocation is permanent."})
	return "/remote"
}

func (s *Server) revokeRemote(w http.ResponseWriter, r *http.Request, req request) string {
	if r.PostForm.Get("confirm") != "revoke" {
		s.auth.addFlash(req.session, flash{"error", "Nothing was revoked: tick confirm first."})
		return "/remote"
	}
	c, err := s.app.RevokeRemote(r.PostForm.Get("id"))
	if errors.Is(err, remote.ErrNotSaved) {
		s.log.Printf("management page: remote client credential %s revoked, not saved", c.ID)
		s.auth.addFlash(req.session, flash{"error", "Revoked, but NOT SAVED: " + err.Error()})
		return "/remote"
	}
	if err != nil {
		s.auth.addFlash(req.session, flash{"error", "Nothing was revoked: " + err.Error()})
		return "/remote"
	}
	s.log.Printf("management page: remote client credential %s revoked", c.ID)
	s.auth.addFlash(req.session, flash{"ok", "Credential " + c.ID + " (" + c.Name + ") is revoked."})
	return "/remote"
}

// Logs.

type logsData struct {
	Query    string
	Problems bool
	Lines    []string
	Total    int
}

func (s *Server) logLines(r *http.Request) logsData {
	q := r.URL.Query().Get("q")
	if len(q) > 100 {
		q = q[:100]
	}
	d := logsData{Query: q, Problems: r.URL.Query().Get("level") == "problems", Lines: []string{}}
	all := s.app.RecentLogs()
	d.Total = len(all)
	lq := strings.ToLower(q)
	for _, l := range all {
		l = readable(l)
		low := strings.ToLower(l)
		if lq != "" && !strings.Contains(low, lq) {
			continue
		}
		if d.Problems && !problem(low) {
			continue
		}
		d.Lines = append(d.Lines, l)
	}
	return d
}

func problem(low string) bool {
	for _, w := range []string{"error", "warn", "fail", "refused", "rejected", "panic", "cannot"} {
		if strings.Contains(low, w) {
			return true
		}
	}
	return false
}

// readable rewrites the JSON lines of the services' logger as "time LEVEL message", like the other lines.
func readable(line string) string {
	if !strings.HasPrefix(line, `{"time":`) {
		return line
	}
	var e struct{ Time, Level, Message string }
	if json.Unmarshal([]byte(line), &e) != nil {
		return line
	}
	if t, err := time.Parse(time.RFC3339Nano, e.Time); err == nil {
		e.Time = t.Format("2006/01/02 15:04:05")
	}
	return e.Time + " " + e.Level + " " + e.Message
}

func (s *Server) logsPage(w http.ResponseWriter, r *http.Request, req request) {
	s.render(w, http.StatusOK, "logs", s.signed(req, "Logs", "logs", s.logLines(r)))
}

func (s *Server) logsJSON(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(s.logLines(r))
}

// About.

type aboutData struct {
	Version, Repository, Discord, Eamold string
	Revision, RevisionURL                string                  // the build's source revision, "" for a build from a modified tree
	Catalog                              *gameplay.CatalogStatus // nil when the database cannot be read
}

// linkedRevision is the source revision a build's page can link to: a full or abbreviated Git commit id, and only
// for a build whose source did not differ from it. A modified or unknown source has none.
func linkedRevision(revision string, modified bool) string {
	if modified || len(revision) < 7 || len(revision) > 40 || strings.Trim(revision, "0123456789abcdef") != "" {
		return ""
	}
	return revision
}

func (s *Server) aboutPage(w http.ResponseWriter, r *http.Request, req request) {
	d := aboutData{Version: s.app.Status().Version, Repository: repositoryURL, Discord: discordURL, Eamold: eamoldURL}
	if d.Revision = linkedRevision(app.Source()); d.Revision != "" {
		d.RevisionURL = repositoryURL + "/tree/" + d.Revision
	}
	// The catalog's state needs the database; the About page is shown without it.
	if c, err := s.gameplay.Catalog(r.Context()); err == nil {
		d.Catalog = &c
	}
	s.render(w, http.StatusOK, "about", s.signed(req, "About", "about", d))
}

func (s *Server) textPage(text func() string) func(http.ResponseWriter, *http.Request, request) {
	return func(w http.ResponseWriter, r *http.Request, req request) {
		title := "Third-party notices"
		if strings.HasSuffix(r.URL.Path, "license") {
			title = "License"
		}
		s.render(w, http.StatusOK, "text", s.signed(req, title, "about", text()))
	}
}

// Formatting.

func duration(d time.Duration) string {
	d = d.Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d s", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d min %d s", int(d.Minutes()), int(d.Seconds())%60)
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h %d min", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%d days %d h", int(d.Hours())/24, int(d.Hours())%24)
}

func size(n int64) string {
	switch {
	case n < 1<<10:
		return fmt.Sprintf("%d bytes", n)
	case n < 1<<20:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	case n < 1<<30:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%.2f GiB", float64(n)/(1<<30))
}
