// e-AmuseLink: a self-hosted server for first-generation e-AMUSEMENT games, based on eamold.
package main

// The Windows executable's icon. Run after changing e-AmuseLink_icon.ico; the generated file is kept in the repository.
//go:generate go run ./tools/winres -ico e-AmuseLink_icon.ico -o rsrc_windows_amd64.syso

import (
	"context"
	"embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/StillJC/e-AmuseLink/internal/app"
	"github.com/StillJC/e-AmuseLink/internal/database"
	"github.com/StillJC/e-AmuseLink/internal/datadir"
	"github.com/StillJC/e-AmuseLink/internal/manage"
)

// The schema of every service, applied in name order (core first) to a new database.
//
//go:embed services/*/sql/schema.sql
var schemaFiles embed.FS

// Shown by the management page.
var (
	//go:embed e-AmuseLink_logo.png
	logo []byte
	//go:embed e-AmuseLink_icon.ico
	icon []byte
	//go:embed THIRD_PARTY_NOTICES.md
	notices string
	//go:embed LICENSE
	license string
)

const usage = `e-AmuseLink %s

Usage:
  e-AmuseLink [--data FOLDER] [--create-database] [--no-browser | --headless]
                                                    run the game service and the management page until
                                                    Ctrl+C or until shut down from the page
  e-AmuseLink backup  [--data FOLDER]               write a verified backup into FOLDER/backups
  e-AmuseLink check   [--data FOLDER]               full integrity check and schema identification
  e-AmuseLink restore [--data FOLDER] BACKUP.db     replace the database with a backup
  e-AmuseLink version

The management page is a browser page on this computer (http://127.0.0.1:8081 unless config.yml says
otherwise). On start, e-AmuseLink opens it in the default browser with a one-time access link, which it also
prints here. --no-browser only prints the link. --headless runs the game service alone, without the management
page, and exits if the game service fails, for running under a service manager or a script.

The data folder defaults to "data" beside the executable. It holds config.yml, server.db, backups and logs.
An eamold folder (config.yml and server.db) can be used directly with --data; its database is backed up
before e-AmuseLink records a schema version in it. backup, check and restore need the server stopped.
`

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	command := ""
	if len(args) > 0 && len(args[0]) > 0 && args[0][0] != '-' {
		command, args = args[0], args[1:]
	}

	fs := flag.NewFlagSet("e-AmuseLink", flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprintf(os.Stderr, usage, app.BuildVersion()) }
	dataFlag := fs.String("data", "", "data folder")
	createFlag := fs.Bool("create-database", false, "create server.db if it is missing")
	noBrowserFlag := fs.Bool("no-browser", false, "do not open the management page in a browser")
	headlessFlag := fs.Bool("headless", false, "run the game service without the management page")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	switch command {
	case "", "backup", "check", "restore":
	case "version":
		fmt.Println("e-AmuseLink", app.BuildVersion())
		if revision, modified := app.Source(); revision != "" {
			fmt.Println("source revision", revision)
			if modified {
				fmt.Println("built from source that differs from this revision")
			}
		}
		fmt.Println("built with", runtime.Version(), runtime.GOOS+"/"+runtime.GOARCH)
		return 0
	default:
		fs.Usage()
		return 2
	}
	wantArgs := 0
	if command == "restore" {
		wantArgs = 1
	}
	if fs.NArg() != wantArgs {
		fs.Usage()
		return 2
	}
	if (*createFlag || *noBrowserFlag || *headlessFlag) && command != "" {
		fmt.Fprintln(os.Stderr, "--create-database, --no-browser and --headless apply only when running the server")
		return 2
	}
	if *noBrowserFlag && *headlessFlag {
		fmt.Fprintln(os.Stderr, "--headless has no management page to open; --no-browser is not needed with it")
		return 2
	}

	dataDir := *dataFlag
	if dataDir == "" {
		var err error
		if dataDir, err = datadir.Default(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}

	schemas, err := database.LoadSchemas(schemaFiles)
	if err != nil {
		fmt.Fprintln(os.Stderr, "embedded schema:", err)
		return 1
	}

	a, err := app.Open(app.Options{DataDir: dataDir, Schemas: schemas, CreateDatabase: *createFlag, Console: os.Stderr})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	// eamold's services log through the standard and gommon loggers; their output joins the instance's log.
	defer a.RedirectProcessLogs()()

	ctx := context.Background()
	code := 0
	switch command {
	case "":
		if *headlessFlag {
			code = serve(ctx, a)
		} else {
			code = serveManaged(ctx, a, !*noBrowserFlag, os.Stderr)
		}
	case "backup":
		path, err := a.Backup(ctx)
		code = report(err, "backup written: "+path)
	case "check":
		code = check(ctx, a)
	case "restore":
		kept, err := a.Restore(ctx, fs.Arg(0))
		done := "restored"
		if kept != "" {
			done += "; the replaced database is in " + kept
		}
		code = report(err, done)
	}

	closeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := a.Close(closeCtx); err != nil {
		fmt.Fprintln(os.Stderr, "closing:", err)
		return 1
	}
	return code
}

func report(err error, success string) int {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println(success)
	return 0
}

func check(ctx context.Context, a *app.App) int {
	r, err := a.Check(ctx)
	if err != nil {
		return report(err, "")
	}
	if r.Integrity != nil {
		return report(r.Integrity, "")
	}
	c := r.Classification
	fmt.Printf("integrity: ok\nschema: %s (user_version %d)\n", c.Kind, c.UserVersion)
	for _, d := range c.Differences {
		fmt.Println("  " + d)
	}
	if c.Kind.Migratable() {
		return 0 // usable; an older schema is brought up to date, after a backup, on the next start
	}
	return 1
}

// serveManaged runs the management page and the game service until interrupted or shut down from the page. The
// management page starts first, and if it cannot, nothing else is started. A game service that fails to start or
// stops on its own is reported on the page, where it can be started again; it does not end the process.
func serveManaged(ctx context.Context, a *app.App, openBrowser bool, console io.Writer) int {
	signals, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	address, err := a.ManagementAddress()
	if err != nil {
		fmt.Fprintln(console, err)
		return 1
	}
	quit := make(chan struct{})
	var once sync.Once
	m, err := manage.New(manage.Options{
		App:      a,
		Assets:   manage.Assets{Logo: logo, Icon: icon, Notices: notices, License: license},
		Console:  console,
		Shutdown: func() { once.Do(func() { close(quit) }) },
	})
	if err != nil {
		fmt.Fprintln(console, err)
		return 1
	}
	if err := m.Listen(address); err != nil {
		fmt.Fprintln(console, err)
		return 1
	}
	served := make(chan error, 1)
	go func() { served <- m.Serve() }()

	if err := a.Start(ctx); err != nil {
		fmt.Fprintln(console, "the game service did not start; see the management page")
	}

	link := m.PrintAccessLink()
	if openBrowser {
		if err := manage.OpenBrowser(link); err != nil {
			fmt.Fprintf(console, "could not open a browser (%v); open the link above, or http://%s, yourself\n",
				err, m.Address())
		}
	}

	code := 0
	select {
	case <-signals.Done():
	case <-quit:
	case err := <-served:
		fmt.Fprintln(console, "the management page stopped:", err)
		code = 1
	}

	// Whatever ended it (Ctrl+C, the shutdown page, or the listener failing), the order is the same: the management
	// page refuses new operations and waits for one in progress (a backup or restore is never cut short), and stops;
	// then the game service stops; then main's Close releases the database's folder. The page's shutdown has already
	// stopped the game service, or it would not have asked for this.
	if err := m.Shutdown(5 * time.Second); err != nil {
		fmt.Fprintln(console, err)
		code = 1
	}

	stopCtx, cancelStop := context.WithTimeout(ctx, 10*time.Second)
	defer cancelStop()
	if err := a.Stop(stopCtx); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			fmt.Fprintln(console, "requests did not finish within 10 seconds")
		} else {
			fmt.Fprintln(console, err)
		}
		return 1
	}
	return code
}

// serve runs the game service until interrupted or until it fails, then stops it, waiting up to 10 seconds for
// requests in progress.
func serve(ctx context.Context, a *app.App) int {
	signals, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := a.Start(ctx); err != nil {
		return 1
	}

	code := 0
	select {
	case <-signals.Done():
	case <-a.Ended():
		// Already logged with its cause; the exit status tells a service manager to act.
		fmt.Fprintln(os.Stderr, "the game service stopped unexpectedly:", a.Status().LastError)
		code = 1
	}

	stopCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := a.Stop(stopCtx); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			fmt.Fprintln(os.Stderr, "requests did not finish within 10 seconds")
		} else {
			fmt.Fprintln(os.Stderr, err)
		}
		return 1
	}
	return code
}
