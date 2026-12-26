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
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/StillJC/e-AmuseLink/internal/app"
	"github.com/StillJC/e-AmuseLink/internal/database"
	"github.com/StillJC/e-AmuseLink/internal/datadir"
	"github.com/StillJC/e-AmuseLink/internal/manage"
	"github.com/StillJC/e-AmuseLink/internal/remote"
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
  e-AmuseLink remote list [--data FOLDER]           list remote client credentials
  e-AmuseLink remote authorize [--data FOLDER] [--days N] --out FILE NAME
                                                    issue a credential for a remote client and write its
                                                    credential file to FILE, which must not exist
  e-AmuseLink remote revoke [--data FOLDER] ID      revoke a remote client credential
  e-AmuseLink version

The management page is a browser page on this computer (http://127.0.0.1:8081 unless config.yml says
otherwise). On start, e-AmuseLink prints its address here and opens it in the default browser. --no-browser
only prints it. With remote connections enabled, the page needs a one-time access link, which is printed and
opened instead. --headless runs the game service alone, without the management page, and exits
if the game service fails, for running under a service manager or a script.

The data folder defaults to "data" beside the executable. It holds config.yml, server.db, backups and logs.
An eamold folder (config.yml and server.db) can be used directly with --data; its database is backed up
before e-AmuseLink records a schema version in it. backup, check, restore and remote need the server stopped;
while it runs, remote clients are managed from the management page. See docs/REMOTE.md.
`

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	command := ""
	if len(args) > 0 && len(args[0]) > 0 && args[0][0] != '-' {
		command, args = args[0], args[1:]
	}
	remoteCommand := ""
	if command == "remote" && len(args) > 0 {
		remoteCommand, args = args[0], args[1:]
	}

	fs := flag.NewFlagSet("e-AmuseLink", flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprintf(os.Stderr, usage, app.BuildVersion()) }
	dataFlag := fs.String("data", "", "data folder")
	createFlag := fs.Bool("create-database", false, "create server.db if it is missing")
	noBrowserFlag := fs.Bool("no-browser", false, "do not open the management page in a browser")
	headlessFlag := fs.Bool("headless", false, "run the game service without the management page")
	daysFlag := fs.Int("days", remote.DefaultClientDays, "days a remote client credential lasts")
	outFlag := fs.String("out", "", "where to write the remote client credential file")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	var setFlags []string
	fs.Visit(func(f *flag.Flag) { setFlags = append(setFlags, f.Name) })

	switch command {
	case "", "backup", "check", "restore":
	case "remote":
		switch remoteCommand {
		case "list", "authorize", "revoke":
		default:
			fs.Usage()
			return 2
		}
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
	if command == "restore" || remoteCommand == "authorize" || remoteCommand == "revoke" {
		wantArgs = 1
	}
	for _, f := range setFlags {
		if (f == "days" || f == "out") && remoteCommand != "authorize" {
			fmt.Fprintln(os.Stderr, "--days and --out apply only to remote authorize")
			return 2
		}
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
	case "remote":
		code = remoteCommandRun(a, remoteCommand, fs.Arg(0), *daysFlag, *outFlag)
	}

	closeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := a.Close(closeCtx); err != nil {
		fmt.Fprintln(os.Stderr, "closing:", err)
		return 1
	}
	return code
}

// remoteCommandRun runs a remote subcommand. Output names credentials by ID and files by path; it never holds a key.
func remoteCommandRun(a *app.App, command, arg string, days int, out string) int {
	switch command {
	case "list":
		clients, err := a.RemoteClients()
		if err != nil {
			return report(err, "")
		}
		if name, fingerprint, err := a.RemoteAuthority(); err == nil {
			fmt.Printf("authority: %s, SHA-256 %s\n", name, fingerprint)
		}
		if len(clients) == 0 {
			fmt.Println("no remote client credentials")
		}
		for _, c := range clients {
			revoked := ""
			if c.Revoked != nil {
				revoked = ", revoked " + c.Revoked.Local().Format(time.DateTime)
			}
			if c.Unsaved {
				revoked += " (NOT SAVED: run remote revoke " + c.ID + " again)"
			}
			fmt.Printf("%s  %-10s  %s  issued %s, expires %s%s\n", c.ID, c.State, c.Name,
				c.Issued.Local().Format(time.DateOnly), c.Expires.Local().Format(time.DateOnly), revoked)
		}
		return 0
	case "authorize":
		if out == "" {
			fmt.Fprintln(os.Stderr, "remote authorize needs --out FILE: where to write the client's credential file")
			return 2
		}
		path, err := filepath.Abs(out)
		if err != nil {
			return report(err, "")
		}
		if _, err := os.Lstat(path); err == nil {
			return report(fmt.Errorf("%s exists; choose a new file", path), "")
		}
		c, cred, err := a.AuthorizeRemote(arg, days)
		if err != nil {
			return report(err, "")
		}
		if err := remote.WriteCredential(path, cred); err != nil {
			// The key exists nowhere else, so the credential can never be used: revoke it rather than leave it listed
			// as authorized.
			if _, rerr := a.RevokeRemote(c.ID); rerr != nil {
				err = fmt.Errorf("%w; revoking the unused credential %s also failed: %v", err, c.ID, rerr)
			}
			return report(fmt.Errorf("the credential file was not written, so credential %s is revoked: %w", c.ID, err), "")
		}
		fmt.Printf("credential %s for %q, valid until %s\n", c.ID, c.Name, c.Expires.Local().Format(time.DateOnly))
		fmt.Printf("credential file: %s\n", path)
		fmt.Println("Give the file to the client's operator privately: it holds the client's private key, and " +
			"anyone who has it can connect as this client until it expires or is revoked. Delete your copy once " +
			"it is delivered.")
		for _, w := range datadir.PrivacyWarnings(path) {
			fmt.Fprintln(os.Stderr, "warning:", w)
		}
		return 0
	case "revoke":
		revoked, err := a.RevokeRemote(arg)
		var notSaved *remote.NotSavedError
		if errors.As(err, &notSaved) {
			// This process ends now, so a revocation held only in its memory ends with it.
			if notSaved.Marked {
				fmt.Fprintf(os.Stderr, "credential %s is revoked, kept so by a marker file, but the credentials list "+
					"could not be saved: %v\nFix the problem, then run this command again to save it.\n",
					revoked.ID, notSaved.Err)
			} else {
				fmt.Fprintf(os.Stderr, "credential %s is NOT revoked: nothing could be saved (%v)\nFix the problem "+
					"and run this command again.\n", revoked.ID, notSaved.Err)
			}
			return 1
		}
		if errors.Is(err, remote.ErrAlreadyRevoked) {
			fmt.Printf("credential %s (%s) is already revoked, and saved\n", revoked.ID, revoked.Name)
			return 0
		}
		return report(err, fmt.Sprintf("credential %s (%s) revoked", revoked.ID, revoked.Name))
	}
	return 2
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

	link := m.PrintLink()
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
