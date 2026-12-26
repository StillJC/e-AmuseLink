// Package app is the e-AmuseLink server as a component: it owns the data folder, the database and the game service
// listener, and starts and stops them as one unit. The command line and a future management interface both use it.
package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	gommonlog "github.com/labstack/gommon/log"

	"github.com/StillJC/e-AmuseLink/internal/config"
	"github.com/StillJC/e-AmuseLink/internal/database"
	"github.com/StillJC/e-AmuseLink/internal/datadir"
	"github.com/StillJC/e-AmuseLink/internal/logfile"
	"github.com/StillJC/e-AmuseLink/internal/remote"
)

type State string

const (
	Stopped  State = "stopped"
	Starting State = "starting"
	Running  State = "running"
	Stopping State = "stopping"
	// The listener stopped serving on its own while Running. Stop releases what is left.
	Failed State = "failed"
)

// Log files rotate at 4 MiB with five old files kept: at most 24 MiB of logs.
const (
	logMaxBytes = 4 << 20
	logKeep     = 5
)

type Options struct {
	DataDir string
	// The eamold schemas, from database.LoadSchemas.
	Schemas *database.Schemas
	// Allow creating the database file when it is missing although the data folder already had a configuration.
	// On the first run, when Open writes the default configuration, creation is always allowed.
	CreateDatabase bool
	// Log messages also go here, such as to the console. nil for none.
	Console io.Writer
	// The clock that cabinets are observed by; nil for time.Now. Tests set it.
	Now func() time.Time
}

// App is one server instance. Its methods are safe for concurrent use; Start, Stop, Backup, Restore, Check and Close
// run one at a time.
type App struct {
	op sync.Mutex // serializes Start, Stop, Backup, Restore, Check and Close

	dir      *datadir.Dir
	schemas  *database.Schemas
	logFile  *logfile.Writer
	logOut   io.Writer
	log      *log.Logger
	logs     *logRing
	cabinets *cabinetTracker
	now      func() time.Time // see Options.Now

	allowCreate bool

	managementSignIn atomic.Pointer[bool] // see SetManagementSignIn

	// The system's, unless a test replaces them.
	lanAddresses func() []LANAddress
	listen       func(network, address string) (net.Listener, error)

	// Test seams: wrap the game service's handler, to hold requests in progress, and its listeners, to make them fail.
	wrapHandler  func(http.Handler) http.Handler
	wrapListener func(net.Listener) net.Listener

	// Resources of a started instance; owned by op.
	db        *database.Handle
	srv       *http.Server
	serveEnd  chan struct{}
	remote    *remote.Server // nil unless remote connections are enabled
	remoteEnd chan struct{}

	// The remote clients' authority and credentials list, read when first needed. remoteMu is taken after op, never
	// held while waiting for requests, so that revoking a credential does not wait for a backup.
	remoteMu sync.Mutex
	registry *remote.Registry

	statusMu sync.Mutex
	status   Status

	// The read-only pool for the management interface's gameplay pages; see reads.go. readMu is taken after op,
	// readerMu after readMu.
	readMu     sync.RWMutex
	readerMu   sync.Mutex
	reader     *database.Reader
	readPath   string        // the database the pool last opened
	readGen    atomic.Uint64 // see Read
	readClosed bool          // set by Close, holding readMu
}

// Status describes the instance at one moment.
type Status struct {
	State         State
	Version       string
	DataDir       string
	Database      string
	SchemaVersion int
	Address       string // the bound listener, host:port, while running
	ServicesHost  string // the address games are told to use
	// While Address is on the local network: the listener for this computer, and what games on the LAN are told.
	LocalAddress    string
	LANServicesHost string
	StartedAt       time.Time
	OpenedAt        time.Time // when this instance took the data folder
	// The SHA-256, in hex, of the configuration file the running game service read; compare Config().Digest.
	ConfigDigest string
	LastError    string
	ended        chan struct{}
	// Set while the log file cannot be written or rotated; messages still reach the console, if there is one.
	LogError string
	Requests uint64 // requests that reached the services since Open
	Failures uint64 // of those, ones a service call failed in
	// Cabinets seen in requests since Open, most recent first, those no longer active included. See Cabinet.
	Cabinets []Cabinet
	// How long after its last request a cabinet is no longer active: management.cabinet_inactive_after at Open.
	CabinetTimeout time.Duration
	Remote         RemoteStatus
	remote         *remote.Server
	registry       *remote.Registry // the credentials list, once read
}

// Open takes ownership of the data folder: it makes it if needed, locks it, opens the log, and writes the default
// configuration on first run. The game service is not started.
func Open(opts Options) (*App, error) {
	if opts.Schemas == nil {
		return nil, errors.New("no schemas")
	}
	dir, err := datadir.Open(opts.DataDir)
	if err != nil {
		return nil, err
	}

	logFile, err := logfile.Open(dir.Join(datadir.LogsDir), "e-AmuseLink", logMaxBytes, logKeep)
	if err != nil {
		dir.Close()
		return nil, fmt.Errorf("opening log: %w", err)
	}
	// The console first and the file last: a writer that fails stops a MultiWriter, and a log file that cannot be
	// written must not keep messages from the console or from the recent lines kept for the management interface.
	logs := &logRing{}
	var logOut io.Writer = io.MultiWriter(logs, logFile)
	if opts.Console != nil {
		logOut = io.MultiWriter(opts.Console, logs, logFile)
	}

	now := opts.Now
	if now == nil {
		now = time.Now
	}
	a := &App{
		dir:      dir,
		schemas:  opts.Schemas,
		logFile:  logFile,
		logOut:   logOut,
		log:      log.New(logOut, "", log.LstdFlags),
		logs:     logs,
		cabinets: newCabinetTracker(now),
		now:      now,

		lanAddresses: LANAddresses,
		listen:       net.Listen,
	}
	a.status = Status{State: Stopped, Version: BuildVersion(), DataDir: dir.Path, OpenedAt: time.Now()}
	logFile.ReportErrors(func(err error) {
		a.setStatus(func(s *Status) { s.LogError = err.Error() })
		if opts.Console != nil {
			fmt.Fprintf(opts.Console, "%s warning: %v\n", time.Now().Format("2006/01/02 15:04:05"), err)
		}
	})

	for _, p := range dir.Created {
		a.log.Printf("made %s, which only this user, SYSTEM and administrators can open", p)
	}

	created, err := dir.CreateConfig(config.Default)
	if err != nil {
		a.release()
		return nil, err
	}
	if created {
		a.log.Printf("first run: wrote %s", dir.Join(datadir.ConfigFile))
	}
	a.allowCreate = created || opts.CreateDatabase

	// Checked now so that a bad configuration is reported before anything else happens.
	cfg, _, _, err := a.loadConfig()
	if err != nil {
		a.release()
		return nil, err
	}
	a.status.CabinetTimeout = time.Duration(cfg.Management.CabinetInactiveAfter) * time.Second

	a.log.Printf("e-AmuseLink %s, data folder %s", a.status.Version, dir.Path)
	for _, w := range datadir.PrivacyWarnings(dir.Path) {
		a.log.Printf("warning: %s", w)
	}
	return a, nil
}

// LogOutput is where the instance's log goes, for other loggers in the process to share.
func (a *App) LogOutput() io.Writer { return a.logOut }

// RedirectProcessLogs sends the process-wide loggers the eamold services write to, the standard library's and
// gommon's, to the instance's log and console, and returns a function that sends them back to standard error.
func (a *App) RedirectProcessLogs() (restore func()) {
	log.SetOutput(a.logOut)
	gommonlog.SetOutput(a.logOut)
	return func() {
		log.SetOutput(os.Stderr)
		gommonlog.SetOutput(os.Stderr)
	}
}

// loadConfig reads and validates the configuration, and returns it with the database's path and the file's digest.
func (a *App) loadConfig() (*config.Config, string, string, error) {
	if a.dir == nil {
		return nil, "", "", errClosed
	}
	path := a.dir.Join(datadir.ConfigFile)
	data, err := config.ReadFile(path)
	if err != nil {
		return nil, "", "", err
	}
	cfg, err := config.Parse(data)
	if err != nil {
		return nil, "", "", fmt.Errorf("%s: %w", path, err)
	}
	warnings, err := cfg.Validate()
	if err != nil {
		return nil, "", "", fmt.Errorf("%s: %w", path, err)
	}
	for _, w := range warnings {
		a.log.Printf("warning: %s", w)
	}

	dbPath := a.dir.Join(cfg.Database.DataSource)
	inside, err := a.dir.Contains(dbPath)
	if err != nil {
		return nil, "", "", fmt.Errorf("database path %s: %w", dbPath, err)
	}
	if !inside {
		return nil, "", "", fmt.Errorf("database path %s leads outside the data folder through a link", dbPath)
	}
	return cfg, dbPath, digest(data), nil
}

func (a *App) setStatus(update func(*Status)) {
	a.statusMu.Lock()
	update(&a.status)
	a.statusMu.Unlock()
}

// Status returns the current status. It does not wait for a Start or Stop in progress.
func (a *App) Status() Status {
	a.statusMu.Lock()
	s := a.status
	a.statusMu.Unlock()
	s.Requests = a.cabinets.requests.Load()
	s.Failures = a.cabinets.failures.Load()
	s.Cabinets = a.cabinets.snapshot()
	// After the snapshot, so that no request recorded in it, not even one that was in progress when its credential was
	// revoked, can make a cabinet active once Revoke has returned. Not holding statusMu, as the list may be being saved.
	now := a.now()
	setClients(s.Cabinets, s.registry, now)
	markActive(s.Cabinets, s.State == Running, s.StartedAt, now, s.CabinetTimeout)
	if s.remote != nil {
		st := s.remote.Stats()
		s.Remote.HandshakeFailures, s.Remote.NotAuthorized = st.HandshakeFailures, st.NotAuthorized
	}
	return s
}

// Start reads the configuration, prepares the database and starts the game service. It returns once the listener
// is bound and serving, or with an error after releasing everything it acquired.
func (a *App) Start(ctx context.Context) error {
	a.op.Lock()
	defer a.op.Unlock()

	if a.dir == nil {
		return errors.New("closed")
	}
	if a.srv != nil || a.db != nil {
		return fmt.Errorf("already %s", a.Status().State)
	}
	a.setStatus(func(s *Status) { s.State = Starting; s.LastError = "" })

	// No read runs while the database is prepared, possibly migrated, and handed to the game service.
	err := a.exclusive(true, func() error { return a.start(ctx) })
	if err != nil {
		a.log.Printf("start failed: %v", err)
		a.setStatus(func(s *Status) { s.State = Stopped; s.LastError = err.Error() })
	}
	return err
}

func (a *App) start(ctx context.Context) error {
	cfg, dbPath, configDigest, err := a.loadConfig()
	if err != nil {
		return err
	}

	if m := a.managementSignIn.Load(); m != nil && *m != cfg.SignInRequired() {
		return ErrFullRestart
	}

	db, report, err := database.Prepare(ctx, dbPath, a.dir.Join(datadir.BackupsDir), a.schemas, a.allowCreate)
	if err != nil {
		return err
	}
	switch {
	case report.Created:
		a.log.Printf("created database %s", dbPath)
	case report.Migrated:
		a.log.Printf("database %s: %s brought to schema version %d; backup %s", dbPath, report.Found,
			database.CurrentVersion, report.Backup)
	}
	a.allowCreate = false // created now, or it existed: a missing file from here on is a problem to report
	if report.Catalog != "" {
		a.log.Printf("warning: database %s: %s; songs are shown by number", dbPath, report.Catalog)
	}

	for _, w := range datadir.PrivacyWarnings(dbPath) {
		a.log.Printf("warning: %s", w)
	}
	closeDB := func(cause error) error {
		if err := db.Close(); err != nil {
			return fmt.Errorf("%w (and %v)", cause, err)
		}
		return cause
	}

	srv, remoteHandler, err := newGameServer(cfg, db.DB, a.dir.Path, dbPath, a.cabinets, a.log, a.logOut)
	if err != nil {
		return closeDB(err)
	}
	if a.wrapHandler != nil {
		srv.Handler = a.wrapHandler(srv.Handler)
		remoteHandler = a.wrapHandler(remoteHandler)
	}

	lns, err := a.listenGame(cfg)
	if err != nil {
		return closeDB(err)
	}

	var rsrv *remote.Server
	var rstatus RemoteStatus
	if cfg.Remote.Enabled {
		rsrv, rstatus, err = a.listenRemote(cfg, remoteHandler)
		if err != nil {
			for _, ln := range lns {
				ln.Close()
			}
			return closeDB(err)
		}
	}

	// Running is recorded before serving starts, so that a failure as soon as it starts is recorded after it, never
	// overwritten by it. end, which Ended returns, is closed when any listener stops serving; gameEnd when all of
	// the game service's have.
	end, gameEnd := make(chan struct{}), make(chan struct{})
	var endOnce sync.Once
	ended := func() { endOnce.Do(func() { close(end) }) }
	a.db, a.srv, a.serveEnd = db, srv, gameEnd
	bound := lns[0].Addr().String()
	told, local, toldLAN := cfg.Advertised(false).Services, "", ""
	if cfg.LAN() {
		local, toldLAN = lns[1].Addr().String(), cfg.Advertised(true).Services
	}
	a.setStatus(func(s *Status) {
		s.State = Running
		s.Address = bound
		s.ServicesHost = told
		s.LocalAddress, s.LANServicesHost = local, toldLAN
		s.Database = dbPath
		s.SchemaVersion = database.CurrentVersion
		s.StartedAt = a.now()
		s.ConfigDigest = configDigest
		s.ended = end
		s.Remote = rstatus
		s.remote = rsrv
	})
	if cfg.LAN() {
		a.log.Printf("game service listening on %s for the local network; games there are told to use %s", bound, toldLAN)
		if cfg.Server.Port != 80 {
			a.log.Printf("original cabinets first connect to port 80, not %d; see docs/LAN.md", cfg.Server.Port)
		}
		a.log.Printf("game service listening on %s for this computer; games are told to use %s", local, told)
	} else {
		a.log.Printf("game service listening on %s; games are told to use %s", bound, told)
	}

	// The listeners fail together: the first to stop serving other than by Shutdown, whose error is always
	// ErrServerClosed, is the failure; the others are closed because of it, and their errors say nothing more.
	var failure sync.Once
	var serving sync.WaitGroup
	for _, ln := range lns {
		serving.Add(1)
		go func(ln net.Listener) {
			defer serving.Done()
			if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
				failure.Do(func() {
					a.log.Printf("game service stopped serving: %v", err)
					a.setStatus(func(s *Status) { s.State = Failed; s.LastError = err.Error() })
					for _, other := range lns {
						other.Close()
					}
				})
			}
			ended()
		}(ln)
	}
	go func() {
		serving.Wait()
		close(gameEnd)
	}()
	if rsrv != nil {
		a.remote, a.remoteEnd = rsrv, make(chan struct{})
		a.log.Printf("remote connections accepted on %s, from authorized clients only", rsrv.Address())
		go func(rend chan struct{}) {
			err := rsrv.Serve()
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				a.log.Printf("remote listener stopped serving: %v", err)
				a.setStatus(func(s *Status) { s.State = Failed; s.LastError = "remote listener: " + err.Error() })
				ended() // the instance is not what it was configured to be: Ended reports it, Stop releases the rest
			}
			close(rend)
		}(a.remoteEnd)
	}
	return nil
}

// Ended returns a channel closed when the game service stops serving, whether Stop stopped it or it failed (State
// is then Failed; Stop releases what is left). nil when the service was never started.
func (a *App) Ended() <-chan struct{} {
	a.statusMu.Lock()
	defer a.statusMu.Unlock()
	return a.status.ended
}

// Stop stops accepting requests, waits for the ones in progress to finish, and closes the database. If ctx ends
// first, Stop returns an error and leaves the database open for the requests still using it; calling Stop again
// waits again.
func (a *App) Stop(ctx context.Context) error {
	a.op.Lock()
	defer a.op.Unlock()
	return a.stop(ctx)
}

func (a *App) stop(ctx context.Context) error {
	if a.srv == nil && a.db == nil {
		return nil
	}
	a.setStatus(func(s *Status) { s.State = Stopping })

	// The remote listener first: it serves through the game service's handler.
	if a.remote != nil {
		if err := a.remote.Shutdown(ctx); err != nil {
			err = fmt.Errorf("remote requests still in progress; database left open: %w", err)
			a.log.Printf("stop: %v", err)
			a.setStatus(func(s *Status) { s.LastError = err.Error() })
			return err
		}
		<-a.remoteEnd
		a.remote, a.remoteEnd = nil, nil
		a.setStatus(func(s *Status) { s.remote = nil; s.Remote.Address = "" })
	}

	if a.srv != nil {
		// ErrClosed is about a listener that had failed already; Shutdown gives it only once no request is left.
		if err := a.srv.Shutdown(ctx); err != nil && !errors.Is(err, net.ErrClosed) {
			err = fmt.Errorf("requests still in progress; database left open: %w", err)
			a.log.Printf("stop: %v", err)
			a.setStatus(func(s *Status) { s.LastError = err.Error() })
			return err
		}
		<-a.serveEnd
		a.srv, a.serveEnd = nil, nil
	}

	var closeErr error
	if a.db != nil {
		// The reads' pool, which relies on the lock a.db holds, is closed first.
		closeErr = a.exclusive(false, func() error {
			// On failure the database file stays locked until the process ends, since SQLite may still have it open.
			err := a.db.Close()
			if err != nil {
				a.log.Printf("stop: %v", err)
			}
			a.db = nil
			return err
		})
	}

	a.setStatus(func(s *Status) {
		s.State = Stopped
		s.Address, s.LocalAddress = "", ""
		s.ConfigDigest = ""
		if closeErr != nil {
			s.LastError = closeErr.Error()
		}
	})
	a.log.Printf("game service stopped")
	return closeErr
}

// Close stops the game service if it runs and releases the data folder. If requests are still in progress when ctx
// ends, nothing is released. Errors closing the database, the log or the folder lock are returned after everything
// else has been released.
func (a *App) Close(ctx context.Context) error {
	a.op.Lock()
	defer a.op.Unlock()
	if a.dir == nil {
		return nil
	}
	err := a.stop(ctx)
	if a.srv != nil {
		return err // requests still in progress
	}
	if ids, uerr := a.RemoteUnsaved(); uerr != nil {
		if serr := a.SaveRemote(); serr != nil {
			a.log.Printf("warning: remote: the revocation of %s is not saved in the credentials list (%v). See "+
				"docs/REMOTE.md, \"Changes that could not be saved\", before remote connections are used again",
				strings.Join(ids, ", "), serr)
		}
	}
	readErr := a.exclusive(true, func() error {
		a.readClosed = true
		return nil
	})
	a.log.Printf("data folder released")
	return errors.Join(err, readErr, a.release())
}

func (a *App) release() error {
	var errs []error
	if a.logFile != nil {
		if err := a.logFile.Close(); err != nil {
			errs = append(errs, fmt.Errorf("closing log: %w", err))
		}
	}
	if a.dir != nil {
		if err := a.dir.Close(); err != nil {
			errs = append(errs, fmt.Errorf("releasing data folder lock: %w", err))
		}
		a.dir = nil
	}
	return errors.Join(errs...)
}

// databasePath reads the configured database path; for maintenance when stopped.
func (a *App) databasePath() (string, error) {
	_, path, _, err := a.loadConfig()
	return path, err
}

// Backup writes a verified backup into the backups folder and returns its path. It works whether or not the game
// service is running: while it runs, requests continue and the backup is one consistent snapshot.
func (a *App) Backup(ctx context.Context) (string, error) {
	a.op.Lock()
	defer a.op.Unlock()
	if a.dir == nil {
		return "", errors.New("closed")
	}

	var path string
	var err error
	if a.db != nil {
		path, err = database.Backup(ctx, a.db.DB, a.dir.Join(datadir.BackupsDir), "manual", a.schemas)
	} else {
		var dbPath string
		if dbPath, err = a.databasePath(); err == nil {
			err = a.exclusive(false, func() (err error) {
				path, err = database.BackupFile(ctx, dbPath, a.dir.Join(datadir.BackupsDir), "manual", a.schemas)
				return err
			})
		}
	}
	if err != nil {
		return "", fmt.Errorf("backup: %w", err)
	}
	a.log.Printf("backup written: %s", path)
	return path, nil
}

// Check runs a full integrity check of the database and identifies its schema. The game service must be stopped.
func (a *App) Check(ctx context.Context) (database.CheckResult, error) {
	a.op.Lock()
	defer a.op.Unlock()
	if err := a.requireStopped(); err != nil {
		return database.CheckResult{}, err
	}
	path, err := a.databasePath()
	if err != nil {
		return database.CheckResult{}, err
	}
	var r database.CheckResult
	err = a.exclusive(false, func() (err error) {
		r, err = database.Check(ctx, path, a.schemas)
		return err
	})
	if err == nil {
		outcome := "passed"
		if r.Integrity != nil {
			outcome = r.Integrity.Error()
		}
		a.log.Printf("check of %s: integrity %s; schema %s", path, outcome, r.Classification.Kind)
	}
	return r, err
}

// Restore replaces the database with the backup at src; see database.Restore. The game service must be stopped.
// It returns the folder in the backups folder that holds the replaced database.
func (a *App) Restore(ctx context.Context, src string) (string, error) {
	a.op.Lock()
	defer a.op.Unlock()
	return a.restore(ctx, src)
}

// restore is Restore, with a.op held.
func (a *App) restore(ctx context.Context, src string) (string, error) {
	if err := a.requireStopped(); err != nil {
		return "", err
	}
	path, err := a.databasePath()
	if err != nil {
		return "", err
	}
	var kept string
	err = a.exclusive(true, func() (err error) {
		kept, err = database.Restore(ctx, src, path, a.dir.Join(datadir.BackupsDir), a.schemas)
		return err
	})
	if err != nil {
		a.log.Printf("restore from %s failed: %v", src, err)
		return "", err
	}
	if kept == "" {
		a.log.Printf("restored %s from %s", path, src)
	} else {
		a.log.Printf("restored %s from %s; the replaced database is in %s", path, src, kept)
	}
	return kept, nil
}

func (a *App) requireStopped() error {
	if a.dir == nil {
		return errors.New("closed")
	}
	if a.srv != nil || a.db != nil {
		return errors.New("stop the game service first")
	}
	return nil
}
