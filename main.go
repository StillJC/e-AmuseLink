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
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/StillJC/e-AmuseLink/internal/app"
	"github.com/StillJC/e-AmuseLink/internal/database"
	"github.com/StillJC/e-AmuseLink/internal/datadir"
)

// The schema of every service, applied in name order (core first) to a new database.
//
//go:embed services/*/sql/schema.sql
var schemaFiles embed.FS

const usage = `e-AmuseLink %s

Usage:
  e-AmuseLink [--data FOLDER] [--create-database]   run the game service until Ctrl+C
  e-AmuseLink backup  [--data FOLDER]               write a verified backup into FOLDER/backups
  e-AmuseLink check   [--data FOLDER]               full integrity check and schema identification
  e-AmuseLink restore [--data FOLDER] BACKUP.db     replace the database with a backup
  e-AmuseLink version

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
	if err := fs.Parse(args); err != nil {
		return 2
	}

	switch command {
	case "", "backup", "check", "restore":
	case "version":
		fmt.Println("e-AmuseLink", app.BuildVersion())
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
	if *createFlag && command != "" {
		fmt.Fprintln(os.Stderr, "--create-database applies only when running the server")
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
		code = serve(ctx, a)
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
	switch c.Kind {
	case database.KindCurrent, database.KindLegacyCurrent, database.KindLegacyRelease2024:
		return 0 // usable; a legacy schema is brought up to date, after a backup, on the next start
	}
	return 1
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
