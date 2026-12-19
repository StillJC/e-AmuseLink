// Package database opens, creates, versions, checks, backs up and restores e-AmuseLink's SQLite database.
//
// Ownership: whatever opens or changes a database file here first locks that file itself (see lockDatabase), so two
// e-AmuseLink processes cannot use one database, whichever data folders, paths, links or hard links lead them to it.
// The lock binds e-AmuseLink only: other programs that open the file with SQLite, such as a database browser, are
// not excluded and must not write to it while e-AmuseLink runs or during a restore.
package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/StillJC/e-AmuseLink/internal/catalog"
	"github.com/StillJC/e-AmuseLink/utils"

	_ "modernc.org/sqlite"
)

// Concurrent requests share a connection pool; a writer waits this long for another to finish instead of failing.
const busyTimeoutMs = 5000

var (
	ErrMissing     = errors.New("database file missing")
	ErrCorrupt     = errors.New("database failed its integrity check")
	ErrUnsupported = errors.New("database schema not supported")
	ErrInUse       = errors.New("database in use")

	errLocked = errors.New("locked")
	errExists = errors.New("a file with that name already exists")
)

// dataSource is the connection string for the database file at path: always a file: URI, with the path
// percent-encoded, so that no character in a valid path (?, #, %) can make SQLite or the driver read part of it as
// options or open another file. mode is ro (read only), rw (read and write, never create) or rwc.
func dataSource(path, mode string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	p := filepath.ToSlash(abs)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p // C:/x becomes file:///C:/x, which SQLite reads as a Windows drive path
	}
	u := url.URL{Scheme: "file", Path: p}
	source := u.String() + "?mode=" + mode + "&_pragma=busy_timeout(" + strconv.Itoa(busyTimeoutMs) + ")"
	if mode != "ro" {
		// Transactions take the write lock when they begin (BEGIN IMMEDIATE), waiting up to the busy timeout for
		// another writer. Two deferred transactions that both read before writing could otherwise each hold the
		// other off until one fails with SQLITE_BUSY.
		source += "&_txlock=immediate"
	}
	return source, nil
}

func openFile(path, mode string) (*sql.DB, error) {
	source, err := dataSource(path, mode)
	if err != nil {
		return nil, err
	}
	return sql.Open("sqlite", source)
}

// Handle is an open database whose file this process has locked.
type Handle struct {
	DB   *sql.DB
	Path string
	lock *os.File
}

// Close closes the database, then releases the lock. If the database does not close cleanly the lock is kept until
// the process ends, since SQLite may still have the file open.
func (h *Handle) Close() error {
	if err := h.DB.Close(); err != nil {
		return fmt.Errorf("closing database %s: %w", h.Path, err)
	}
	return h.lock.Close()
}

// lockDatabase locks the database file at path for this process and checks that the file locked is the regular file
// now named path, not one a link leads to or one put there since.
func lockDatabase(path string) (*os.File, error) {
	f, err := lockFile(path)
	if errors.Is(err, errLocked) {
		return nil, fmt.Errorf("%w: %s is in use by another e-AmuseLink, possibly one with a different data folder "+
			"or reaching the same file through a link; stop it first", ErrInUse, path)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", ErrMissing, path)
	}
	if err != nil {
		return nil, err
	}
	locked, err := f.Stat()
	if err == nil {
		var named os.FileInfo
		if named, err = os.Lstat(path); err == nil && (!named.Mode().IsRegular() || !os.SameFile(locked, named)) {
			err = fmt.Errorf("%s is not a regular file", path)
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// Report says what Prepare found and did.
type Report struct {
	Found    Kind
	Created  bool
	Migrated bool   // the schema was changed or its version recorded
	Backup   string // the backup made before changing the database, if any
	// Catalog is a problem with the song catalog, "" when there is none. The database is usable either way; the
	// pages show numbers where the catalog cannot be used.
	Catalog string
}

// Prepare makes the database at path ready to serve: it creates it when missing and allowCreate is set, locks and
// checks it, and brings a recognized older schema to the current version after a verified backup into backupsDir.
// A database it does not recognize, a damaged one, or one from a newer version is refused without being changed.
func Prepare(ctx context.Context, path, backupsDir string, schemas *Schemas, allowCreate bool) (*Handle, Report, error) {
	var report Report

	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if interrupted := InterruptedRestores(backupsDir); len(interrupted) > 0 {
			return nil, report, fmt.Errorf("%w: %s does not exist because a restore was interrupted; the database it "+
				"replaced is in %s. Move it back (with any -journal or -wal file beside it), or restore a backup. A "+
				"new database is not created in its place", ErrMissing, path, strings.Join(interrupted, ", "))
		}
		if !allowCreate {
			return nil, report, fmt.Errorf("%w: %s does not exist. If this is a new installation, start once with "+
				"--create-database; if you expected an existing database there, restore it from %s or check the "+
				"configured database.datasource", ErrMissing, path, backupsDir)
		}
		if err := Create(path, schemas); err != nil {
			return nil, report, err
		}
		report.Created = true
	case err != nil:
		return nil, report, fmt.Errorf("database %s: %w", path, err)
	case !info.Mode().IsRegular():
		return nil, report, fmt.Errorf("database %s is not a regular file", path)
	}

	lock, err := lockDatabase(path)
	if err != nil {
		return nil, report, err
	}
	db, err := openFile(path, "rw")
	if err != nil {
		lock.Close()
		return nil, report, fmt.Errorf("opening database %s: %w", path, err)
	}
	h := &Handle{DB: db, Path: path, lock: lock}
	fail := func(err error) (*Handle, Report, error) {
		if cerr := h.Close(); cerr != nil {
			err = fmt.Errorf("%w (and %v)", err, cerr)
		}
		return nil, report, err
	}

	// quick_check reads every page but skips the index cross-checks of integrity_check: it finds damage at the cost
	// of one pass over the file per start. A full check runs before any change below.
	if err := check(ctx, db, "quick_check"); err != nil {
		return fail(fmt.Errorf("database %s: %w", path, err))
	}

	c, err := schemas.Classify(ctx, db)
	if err != nil {
		return fail(fmt.Errorf("reading the schema of %s: %w", path, err))
	}
	report.Found = c.Kind

	switch c.Kind {
	case KindCurrent:
		if report.Catalog, err = maintainCatalog(ctx, db); err != nil {
			return fail(fmt.Errorf("database %s: %w", path, err))
		}
		return h, report, nil
	case KindPreviousV1, KindPreviousV2, KindPreviousV3, KindLegacyCurrent, KindLegacyRelease2024:
		// handled below
	case KindEmpty:
		return fail(fmt.Errorf("%w: %s exists but has no tables. It was not made by eamold or e-AmuseLink; move it "+
			"away to let a new database be created", ErrUnsupported, path))
	case KindLegacyUnsupported:
		return fail(fmt.Errorf("%w: %s has the schema of eamold's first development builds (upstream b8366f2 to "+
			"4c5185f, June 2024), whose puzzle tables hold one row per card. It is not migrated automatically and was "+
			"not changed", ErrUnsupported, path))
	case KindNewer:
		return fail(fmt.Errorf("%w: %s has schema version %d, newer than this e-AmuseLink (version %d). Use the newer "+
			"e-AmuseLink or restore an older backup; the database was not changed", ErrUnsupported, path, c.UserVersion, CurrentVersion))
	default:
		return fail(fmt.Errorf("%w: %s does not match any schema e-AmuseLink recognizes and was not changed:\n  %s",
			ErrUnsupported, path, strings.Join(c.Differences, "\n  ")))
	}

	if err := check(ctx, db, "integrity_check"); err != nil {
		return fail(fmt.Errorf("database %s: %w", path, err))
	}
	backup, err := Backup(ctx, db, backupsDir, fmt.Sprintf("before-v%d", CurrentVersion), schemas)
	if err != nil {
		return fail(fmt.Errorf("backing up %s before changing it: %w", path, err))
	}
	report.Backup = backup

	var statements []string
	if c.Kind == KindLegacyRelease2024 {
		statements = migrationRelease2024
	}
	if c.Kind != KindPreviousV1 && c.Kind != KindPreviousV2 && c.Kind != KindPreviousV3 {
		// An unversioned eamold database has, after the step above, the version 1 schema.
		statements = append(statements[:len(statements):len(statements)], "PRAGMA user_version = 1")
	}
	if c.Kind != KindPreviousV2 && c.Kind != KindPreviousV3 {
		statements = append(statements[:len(statements):len(statements)], migrationV2...)
	}
	if c.Kind != KindPreviousV3 {
		statements = append(statements[:len(statements):len(statements)], migrationV3...)
	}
	statements = append(statements[:len(statements):len(statements)], migrationV4...)
	if err := apply(ctx, db, statements, schemas); err != nil {
		return fail(fmt.Errorf("updating %s (unchanged; backup %s): %w", path, backup, err))
	}
	report.Migrated = true
	if report.Catalog, err = maintainCatalog(ctx, db); err != nil {
		return fail(fmt.Errorf("database %s (schema updated; backup %s): %w", path, backup, err))
	}
	return h, report, nil
}

// The one change from the June 2024 release schema to version 1: the table upstream be8d773 added, exactly as it
// is in services/gf10/sql/schema.sql. A variable so that tests can substitute a faulty migration.
var migrationRelease2024 = []string{`CREATE TABLE gf10dm9_ex_progress (
    game_type INTEGER NOT NULL,
    cardid TEXT NOT NULL,
    exid INTEGER NOT NULL,

    clear INTEGER NOT NULL DEFAULT 0,
    seen INTEGER NOT NULL DEFAULT 0,

    serial INTEGER NOT NULL DEFAULT 0,

    PRIMARY KEY (game_type, cardid, exid)
)`}

// migrationV2 is the change from schema version 1 to 2, frozen as it was written: later schema versions must add
// their own migrations and never change this one, so that it always means the same thing. A variable only so that
// tests can substitute a faulty migration.
//
// Result tables gain created_at, NULL in every existing row (no time was recorded, and none is inferred). ADD COLUMN
// leaves rows, their ids and the AUTOINCREMENT sequence as they are.
//
// Profile and puzzle tables are rebuilt, because SQLite cannot drop a column constraint: each loses cardid UNIQUE, a
// remnant of eamold's first schema (upstream b8366f2) that the table's own primary key, (game_type, cardid[, number]),
// contradicts. It let a card have a profile, or one puzzle row, for guitar or drums but not both. GF11/DM10, whose
// key is (game_type, gdid), gets UNIQUE(game_type, cardid) instead; irid UNIQUE is kept, its purpose being unknown.
// Profiles also gain created_at and updated_at, NULL in existing rows. Each row is copied with its rowid and every
// column named on both sides, so that nothing depends on column order. None of these tables has an INTEGER PRIMARY
// KEY or AUTOINCREMENT: a row's gameplay identity is its primary key, which is copied with it.
var migrationV2 = []string{
	"ALTER TABLE gf8dm7_scores ADD COLUMN created_at INTEGER",
	"ALTER TABLE gf8dm7_ranked_scores ADD COLUMN created_at INTEGER",
	"ALTER TABLE gf8dm7puv_scores ADD COLUMN created_at INTEGER",
	"ALTER TABLE gf9dm8_scores ADD COLUMN created_at INTEGER",
	"ALTER TABLE gf10dm9_scores ADD COLUMN created_at INTEGER",
	"ALTER TABLE gf11dm10_scores ADD COLUMN created_at INTEGER",

	`CREATE TABLE gf8dm7puv_card_profile_v2 (
    game_type INTEGER NOT NULL,
    cardid TEXT NOT NULL,

    name TEXT NOT NULL,
    color INTEGER NOT NULL,
    recovery INTEGER NOT NULL,
    styles INTEGER NOT NULL,
    hidden INTEGER NOT NULL,
    expired INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER, -- Unix time (UTC) the profile was made; NULL for profiles made before schema version 2
    updated_at INTEGER, -- Unix time (UTC) a game last changed the profile; NULL until then

    PRIMARY KEY(game_type, cardid)
)`,
	"INSERT INTO gf8dm7puv_card_profile_v2 (rowid, game_type, cardid, name, color, recovery, styles, hidden, expired, created_at, updated_at) " +
		"SELECT rowid, game_type, cardid, name, color, recovery, styles, hidden, expired, NULL, NULL FROM gf8dm7puv_card_profile",
	"DROP TABLE gf8dm7puv_card_profile",
	"ALTER TABLE gf8dm7puv_card_profile_v2 RENAME TO gf8dm7puv_card_profile",

	`CREATE TABLE gf8dm7puv_puzzles_v2 (
    game_type INTEGER NOT NULL,
    cardid TEXT NOT NULL,

    number INTEGER NOT NULL,
    flags INTEGER NOT NULL,
    out INTEGER NOT NULL,

    PRIMARY KEY(game_type, cardid, number)
)`,
	"INSERT INTO gf8dm7puv_puzzles_v2 (rowid, game_type, cardid, number, flags, out) " +
		"SELECT rowid, game_type, cardid, number, flags, out FROM gf8dm7puv_puzzles",
	"DROP TABLE gf8dm7puv_puzzles",
	"ALTER TABLE gf8dm7puv_puzzles_v2 RENAME TO gf8dm7puv_puzzles",

	`CREATE TABLE gf9dm8_card_profile_v2 (
    game_type INTEGER NOT NULL,
    cardid TEXT NOT NULL,

    name TEXT NOT NULL,
    recovery INTEGER NOT NULL,
    styles INTEGER NOT NULL,
    hidden INTEGER NOT NULL,
    skill INTEGER NOT NULL DEFAULT 0,
    expired INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER, -- Unix time (UTC) the profile was made; NULL for profiles made before schema version 2
    updated_at INTEGER, -- Unix time (UTC) a game last changed the profile; NULL until then

    PRIMARY KEY(game_type, cardid)
)`,
	"INSERT INTO gf9dm8_card_profile_v2 (rowid, game_type, cardid, name, recovery, styles, hidden, skill, expired, created_at, updated_at) " +
		"SELECT rowid, game_type, cardid, name, recovery, styles, hidden, skill, expired, NULL, NULL FROM gf9dm8_card_profile",
	"DROP TABLE gf9dm8_card_profile",
	"ALTER TABLE gf9dm8_card_profile_v2 RENAME TO gf9dm8_card_profile",

	`CREATE TABLE gf9dm8_puzzles_v2 (
    game_type INTEGER NOT NULL,
    cardid TEXT NOT NULL,

    number INTEGER NOT NULL,
    flags INTEGER NOT NULL,
    out INTEGER NOT NULL,

    PRIMARY KEY(game_type, cardid, number)
)`,
	"INSERT INTO gf9dm8_puzzles_v2 (rowid, game_type, cardid, number, flags, out) " +
		"SELECT rowid, game_type, cardid, number, flags, out FROM gf9dm8_puzzles",
	"DROP TABLE gf9dm8_puzzles",
	"ALTER TABLE gf9dm8_puzzles_v2 RENAME TO gf9dm8_puzzles",

	`CREATE TABLE gf10dm9_card_profile_v2 (
    game_type INTEGER NOT NULL,
    cardid TEXT NOT NULL,

    name TEXT NOT NULL,
    pass VARCHAR(4) NOT NULL,
    type INTEGER NOT NULL DEFAULT 0,
    update_flag INTEGER NOT NULL DEFAULT 0,
    recovery INTEGER NOT NULL DEFAULT 0,
    skill INTEGER NOT NULL DEFAULT 0,
    expired INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER, -- Unix time (UTC) the profile was made; NULL for profiles made before schema version 2
    updated_at INTEGER, -- Unix time (UTC) a game last changed the profile; NULL until then

    PRIMARY KEY(game_type, cardid)
)`,
	"INSERT INTO gf10dm9_card_profile_v2 (rowid, game_type, cardid, name, pass, type, update_flag, recovery, skill, expired, created_at, updated_at) " +
		"SELECT rowid, game_type, cardid, name, pass, type, update_flag, recovery, skill, expired, NULL, NULL FROM gf10dm9_card_profile",
	"DROP TABLE gf10dm9_card_profile",
	"ALTER TABLE gf10dm9_card_profile_v2 RENAME TO gf10dm9_card_profile",

	`CREATE TABLE gf11dm10_card_profile_v2 (
    game_type INTEGER NOT NULL DEFAULT 0,
    gdid INTEGER NOT NULL,

    cardid TEXT NOT NULL,
    irid TEXT NOT NULL UNIQUE,
    name TEXT NOT NULL,
    pass VARCHAR(4) NOT NULL,
    type INTEGER NOT NULL DEFAULT 0,
    update_flag INTEGER NOT NULL DEFAULT 0,
    puzzle_no INTEGER NOT NULL DEFAULT 0,
    recovery INTEGER NOT NULL DEFAULT 0,
    skill INTEGER NOT NULL DEFAULT 0,
    expired INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER, -- Unix time (UTC) the profile was made; NULL for profiles made before schema version 2
    updated_at INTEGER, -- Unix time (UTC) a game last changed the profile; NULL until then

    PRIMARY KEY(game_type, gdid),
    UNIQUE(game_type, cardid)
)`,
	"INSERT INTO gf11dm10_card_profile_v2 (rowid, game_type, gdid, cardid, irid, name, pass, type, update_flag, puzzle_no, recovery, skill, expired, created_at, updated_at) " +
		"SELECT rowid, game_type, gdid, cardid, irid, name, pass, type, update_flag, puzzle_no, recovery, skill, expired, NULL, NULL FROM gf11dm10_card_profile",
	"DROP TABLE gf11dm10_card_profile",
	"ALTER TABLE gf11dm10_card_profile_v2 RENAME TO gf11dm10_card_profile",
}

// migrationV3 is the change from schema version 2 to 3, frozen as it was written (see migrationV2): it adds the
// empty catalog tables of services/catalog/sql/schema.sql. No existing table or row is touched. The catalog's
// contents are written afterwards by maintainCatalog, which is not part of the schema change. A variable only so that
// tests can substitute a faulty migration.
var migrationV3 = []string{`CREATE TABLE catalog_info (
    id INTEGER NOT NULL PRIMARY KEY CHECK (id = 1),
    data_version INTEGER NOT NULL
)`, `CREATE TABLE catalog_song (
    family TEXT NOT NULL,
    code INTEGER NOT NULL,
    title TEXT NOT NULL,
    title_complete INTEGER NOT NULL,
    PRIMARY KEY (family, code)
)`, `CREATE TABLE catalog_song_number (
    family TEXT NOT NULL,
    kind TEXT NOT NULL,
    number INTEGER NOT NULL,
    code INTEGER NOT NULL,
    PRIMARY KEY (family, kind, number)
)`, `CREATE TABLE catalog_course (
    family TEXT NOT NULL,
    number INTEGER NOT NULL,
    name TEXT NOT NULL,
    PRIMARY KEY (family, number)
)`, `CREATE TABLE catalog_course_song (
    family TEXT NOT NULL,
    number INTEGER NOT NULL,
    position INTEGER NOT NULL,
    code INTEGER NOT NULL,
    PRIMARY KEY (family, number, position)
)`}

// migrationV4 is the change from schema version 3 to 4, frozen as it was written (see migrationV2). It rebuilds the
// GF11/DM10 profile table without irid UNIQUE, which SQLite cannot drop in place; nothing else changes.
//
// GF11 and DM10 send irid only in cardregist. Both compute it there, with the same routine, from the card number and
// the PIN: always 10 characters, never empty. It is the code a player used to register on Konami's Internet Ranking
// site, not a card identity. The routine keeps only part of the card number, so distinct cards with the same PIN can
// derive the same irid, and the constraint then refused the second card's registration on every attempt. e-AmuseLink
// never looks a profile up by irid. A profile's identity stays its primary key, (game_type, gdid), and the card's
// (game_type, cardid), which is still unique.
//
// Every row is copied with its rowid and every column, created_at and updated_at included, so no record, identifier,
// relationship or time changes. The table has no INTEGER PRIMARY KEY or AUTOINCREMENT, and no other table refers to
// it by rowid. A variable only so that tests can substitute a faulty migration.
var migrationV4 = []string{
	`CREATE TABLE gf11dm10_card_profile_v4 (
    game_type INTEGER NOT NULL DEFAULT 0,
    gdid INTEGER NOT NULL,

    cardid TEXT NOT NULL,
    irid TEXT NOT NULL,
    name TEXT NOT NULL,
    pass VARCHAR(4) NOT NULL,
    type INTEGER NOT NULL DEFAULT 0,
    update_flag INTEGER NOT NULL DEFAULT 0,
    puzzle_no INTEGER NOT NULL DEFAULT 0,
    recovery INTEGER NOT NULL DEFAULT 0,
    skill INTEGER NOT NULL DEFAULT 0,
    expired INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER,
    updated_at INTEGER,

    PRIMARY KEY(game_type, gdid),
    UNIQUE(game_type, cardid)
)`,
	"INSERT INTO gf11dm10_card_profile_v4 (rowid, game_type, gdid, cardid, irid, name, pass, type, update_flag, puzzle_no, recovery, skill, expired, created_at, updated_at) " +
		"SELECT rowid, game_type, gdid, cardid, irid, name, pass, type, update_flag, puzzle_no, recovery, skill, expired, created_at, updated_at FROM gf11dm10_card_profile",
	"DROP TABLE gf11dm10_card_profile",
	"ALTER TABLE gf11dm10_card_profile_v4 RENAME TO gf11dm10_card_profile",
}

// Catalog maintenance. The catalog tables only name songs; nothing in them is needed to store or read a result.
// So a problem with the catalog never stops a database from being used: it is reported (Report.Catalog) and the
// pages show numbers. Only errors that mean the database file itself cannot be trusted or written (corruption, I/O,
// a full disk) stop the start, as they would for any other table.

// Hooks for tests: the built-in data, and the replacement of the tables' contents.
var (
	builtinCatalog = catalog.Builtin
	syncCatalogTx  = catalog.Sync
)

// storageError reports whether err means the database file or its storage is failing, rather than anything about
// the catalog: those errors are not the catalog's to absorb. Context cancellation is passed on as well.
func storageError(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var coded interface{ Code() int }
	if !errors.As(err, &coded) {
		return false
	}
	switch coded.Code() & 0xff {
	// SQLITE_PERM, NOMEM, READONLY, IOERR, CORRUPT, FULL, CANTOPEN, AUTH, NOTADB: the database cannot be stored to
	// or trusted, which no catalog fallback can work around.
	case 3, 7, 8, 10, 11, 13, 14, 23, 26:
		return true
	}
	return false
}

// errCatalogMismatch rolls back a catalog replacement whose result is not the built-in catalog.
var errCatalogMismatch = errors.New("the written catalog does not match the built-in one")

// maintainCatalog makes the catalog tables of a current-schema database hold exactly this program's built-in
// catalog. When their data version and content digest already match, nothing is written. Otherwise their contents
// are replaced in one transaction, checked again before it commits, and rolled back completely on any failure;
// only the catalog tables are touched, so no backup is made. It returns a problem to report, or an error only for a
// storage failure.
//
// The transaction runs through utils.InTx, as the game services' writes do, so that a failed COMMIT never leaves an
// open transaction on a pooled connection: it is rolled back, or the connection is discarded.
//
// Problems are fixed texts, never error details; storage errors keep theirs, as for any other table.
func maintainCatalog(ctx context.Context, db *sql.DB) (problem string, err error) {
	data, err := builtinCatalog()
	if err != nil {
		return "the catalog data built into this e-AmuseLink is invalid", nil
	}
	v, digest, err := catalog.Stored(ctx, db)
	if err != nil {
		if storageError(err) {
			return "", fmt.Errorf("reading the song catalog: %w", err)
		}
		return "the song catalog could not be read", nil
	}
	if v == data.Version && digest == data.Digest() {
		return "", nil
	}
	_, err = utils.InTx(ctx, db, func(tx *sql.Tx) (struct{}, error) {
		if err := syncCatalogTx(ctx, tx, data); err != nil {
			return struct{}{}, err
		}
		if v, digest, err := catalog.Stored(ctx, tx); err != nil {
			return struct{}{}, err
		} else if v != data.Version || digest != data.Digest() {
			return struct{}{}, errCatalogMismatch
		}
		return struct{}{}, nil
	})
	switch {
	case err == nil:
		return "", nil
	case storageError(err):
		return "", fmt.Errorf("replacing the song catalog: %w", err)
	case errors.Is(err, errCatalogMismatch):
		return "the song catalog was left unchanged: the written catalog did not match the built-in one", nil
	default:
		return "the song catalog could not be replaced and was left unchanged", nil
	}
}

// apply runs statements and records CurrentVersion in one transaction, and commits only if the database then has
// exactly the current schema, checked inside the same transaction. Otherwise nothing is changed.
func apply(ctx context.Context, db *sql.DB, statements []string, schemas *Schemas) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, s := range statements {
		if _, err := tx.ExecContext(ctx, s); err != nil {
			return err
		}
	}
	// PRAGMA does not take parameters; CurrentVersion is a constant.
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", CurrentVersion)); err != nil {
		return err
	}
	c, err := schemas.Classify(ctx, tx)
	if err != nil {
		return err
	}
	if c.Kind != KindCurrent {
		return fmt.Errorf("the result would not match the current schema, so nothing was changed: %s",
			strings.Join(c.Differences, "; "))
	}
	return tx.Commit()
}

// staging creates a new, empty file in dir whose name starts with prefix and is otherwise random. The file is this
// operation's own: nothing else could have created it, so removing it afterwards removes nothing else's. Created
// with mode 0600, which SQLite keeps when it writes the file.
func staging(dir, prefix string) (string, error) {
	f, err := os.CreateTemp(dir, prefix)
	if err != nil {
		return "", err
	}
	name := f.Name()
	if err := f.Close(); err != nil {
		os.Remove(name)
		return "", err
	}
	return name, nil
}

// removeStaging removes a staging file that was not published. A failure is reported, not hidden: the file is left
// behind and the name says what it is.
func removeStaging(name string, errp *error) {
	if err := os.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) && *errp == nil {
		*errp = fmt.Errorf("temporary file %s could not be removed: %w", name, err)
	}
}

func syncFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	err = f.Sync()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// Create makes a new database at path with the current schema and version. It is built beside path under a new
// name of its own and published only if nothing exists at path by then.
func Create(path string, schemas *Schemas) (err error) {
	building, err := staging(filepath.Dir(path), filepath.Base(path)+".new-")
	if err != nil {
		return fmt.Errorf("creating database %s: %w", path, err)
	}
	defer removeStaging(building, &err)

	db, err := openFile(building, "rw")
	if err != nil {
		return fmt.Errorf("creating database %s: %w", path, err)
	}
	// The catalog tables are filled by Prepare, which every start runs: a catalog problem must not stop a new
	// database from being made.
	err = apply(context.Background(), db, []string{schemas.current}, schemas)
	if cerr := db.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = syncFile(building)
	}
	if err == nil {
		err = publish(building, path)
		if errors.Is(err, errExists) {
			err = fmt.Errorf("%s appeared while the new database was being made; it was not replaced", path)
		}
	}
	if err == nil {
		err = syncDir(filepath.Dir(path))
	}
	if err != nil {
		return fmt.Errorf("creating database %s: %w", path, err)
	}
	return nil
}

// check runs PRAGMA quick_check or integrity_check and returns ErrCorrupt with up to five of its findings.
func check(ctx context.Context, db *sql.DB, pragma string) error {
	rows, err := db.QueryContext(ctx, "PRAGMA "+pragma+"(5)")
	if err != nil {
		// A file that is not a database at all fails here.
		return fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	defer rows.Close()

	var findings []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return fmt.Errorf("%w: %v", ErrCorrupt, err)
		}
		findings = append(findings, s)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	if len(findings) == 1 && findings[0] == "ok" {
		return nil
	}
	return fmt.Errorf("%w (%s): %s", ErrCorrupt, pragma, strings.Join(findings, "; "))
}

// CheckResult is the outcome of a full check.
type CheckResult struct {
	Classification Classification
	Integrity      error // nil when integrity_check passed
}

// Check runs a full integrity check and identifies the schema of the database at path, without changing it.
func Check(ctx context.Context, path string, schemas *Schemas) (CheckResult, error) {
	var r CheckResult
	lock, err := lockDatabase(path)
	if err != nil {
		return r, err
	}
	defer lock.Close()
	return checkLocked(ctx, path, schemas)
}

func checkLocked(ctx context.Context, path string, schemas *Schemas) (CheckResult, error) {
	var r CheckResult
	db, err := openFile(path, "ro")
	if err != nil {
		return r, err
	}
	defer db.Close()

	r.Integrity = check(ctx, db, "integrity_check")
	if r.Integrity != nil {
		return r, nil
	}
	r.Classification, err = schemas.Classify(ctx, db)
	return r, err
}

// Backup writes a consistent copy of db into dir with VACUUM INTO, which reads one snapshot of the database and so
// is safe while requests are writing. The copy is checked before it gets its final name, server-<time>-<reason>.db,
// and no existing file is replaced. It returns the backup's path.
func Backup(ctx context.Context, db *sql.DB, dir, reason string, schemas *Schemas) (final string, err error) {
	want, err := schemas.Classify(ctx, db)
	if err != nil {
		return "", err
	}

	copyName, err := staging(dir, ".backup-")
	if err != nil {
		return "", fmt.Errorf("writing backup: %w", err)
	}
	defer removeStaging(copyName, &err)
	// VACUUM INTO writes into an existing file only if it is empty, as this one is.
	if _, err := db.ExecContext(ctx, "VACUUM INTO ?", copyName); err != nil {
		return "", fmt.Errorf("writing backup: %w", err)
	}
	if err := verifyCopy(ctx, copyName, want, schemas); err != nil {
		return "", fmt.Errorf("backup failed verification: %w", err)
	}
	if err := syncFile(copyName); err != nil {
		return "", fmt.Errorf("writing backup: %w", err)
	}

	stamp := time.Now().Format("20060102-150405")
	for n := 1; n < 100; n++ {
		name := fmt.Sprintf("server-%s-%s.db", stamp, reason)
		if n > 1 {
			name = fmt.Sprintf("server-%s-%s-%d.db", stamp, reason, n)
		}
		final = filepath.Join(dir, name)
		err := publish(copyName, final)
		if err == nil {
			return final, syncDir(dir)
		}
		if !errors.Is(err, errExists) {
			return "", fmt.Errorf("writing backup: %w", err)
		}
	}
	return "", fmt.Errorf("no free backup name in %s", dir)
}

// verifyCopy opens a copy read-only and checks that it is intact and has the schema the original had.
func verifyCopy(ctx context.Context, path string, want Classification, schemas *Schemas) error {
	db, err := openFile(path, "ro")
	if err != nil {
		return err
	}
	defer db.Close()

	if err := check(ctx, db, "integrity_check"); err != nil {
		return err
	}
	got, err := schemas.Classify(ctx, db)
	if err != nil {
		return err
	}
	if got.Kind != want.Kind || got.UserVersion != want.UserVersion {
		return fmt.Errorf("copy has schema %s (version %d), original %s (version %d)", got.Kind, got.UserVersion, want.Kind, want.UserVersion)
	}
	return nil
}

// BackupFile backs up the database at path when this process does not have it open.
func BackupFile(ctx context.Context, path, dir, reason string, schemas *Schemas) (string, error) {
	lock, err := lockDatabase(path)
	if err != nil {
		return "", err
	}
	defer lock.Close()

	db, err := openFile(path, "rw")
	if err != nil {
		return "", err
	}
	defer db.Close() // before the lock, as deferred calls run in reverse
	if err := check(ctx, db, "quick_check"); err != nil {
		return "", err
	}
	return Backup(ctx, db, dir, reason, schemas)
}

// SQLite's companion files for a database; a hot journal or WAL holds changes not yet in the main file.
var sidecars = []string{"-journal", "-wal", "-shm"}

// The file in a replaced-<time> folder that marks a restore that has not finished. While one exists, a missing
// database is not created anew.
const restoreMarker = "RESTORE-INCOMPLETE.txt"

// InterruptedRestores lists the folders in backupsDir that hold a database a restore moved aside without finishing.
func InterruptedRestores(backupsDir string) []string {
	markers, _ := filepath.Glob(filepath.Join(backupsDir, "replaced-*", restoreMarker))
	for i, m := range markers {
		markers[i] = filepath.Dir(m)
	}
	return markers
}

// Test seam: called at each step of Restore that can fail after the first file moved; an error makes that step fail.
var restoreFault func(step string) error

func fault(step string) error {
	if restoreFault != nil {
		return restoreFault(step)
	}
	return nil
}

// Restore replaces the database at path with a copy of the backup at src. The database must be closed: the caller
// stops the game service first.
//
// src is checked, copied with VACUUM INTO beside path and checked again. Then the current database, with any
// journal or WAL files, is moved unchanged into a new folder under backupsDir, together with a marker saying the
// restore is under way, and the copy is put in its place. If a step fails, the files moved are moved back. Both
// database files are locked throughout, so no other e-AmuseLink can open either.
//
// It returns the folder holding the replaced database, or "" if there was none.
//
// A crash or power loss part way leaves the database files in the folder with the marker; e-AmuseLink then refuses
// to start, and does not create a new database, until they are moved back or a backup is restored. On Windows the
// renames are as durable as the file system makes them; elsewhere the folders are synced after each.
func Restore(ctx context.Context, src, path, backupsDir string, schemas *Schemas) (kept string, err error) {
	var current *os.File
	if _, err := os.Lstat(path); err == nil {
		if current, err = lockDatabase(path); err != nil {
			return "", err
		}
		defer current.Close()
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}

	if err := requireRegular(src); err != nil {
		return "", fmt.Errorf("backup to restore: %w", err)
	}
	for _, s := range sidecars[:2] {
		if _, err := os.Lstat(src + s); err == nil {
			return "", fmt.Errorf("%s has a %s file beside it, so it may be incomplete or in use; it is not restored", src, s)
		}
	}

	if current != nil {
		if srcInfo, err := os.Stat(src); err == nil {
			if curInfo, err := current.Stat(); err == nil && os.SameFile(srcInfo, curInfo) {
				return "", fmt.Errorf("%s is the database itself, not a backup", src)
			}
		}
	}

	result, err := Check(ctx, src, schemas)
	if err != nil {
		return "", fmt.Errorf("checking %s: %w", src, err)
	}
	if result.Integrity != nil {
		return "", fmt.Errorf("%s: %w", src, result.Integrity)
	}
	if !result.Classification.Kind.Migratable() {
		return "", fmt.Errorf("%w: %s has schema %s", ErrUnsupported, src, result.Classification.Kind)
	}

	dir := filepath.Dir(path)
	staged, err := staging(dir, filepath.Base(path)+".restore-")
	if err != nil {
		return "", err
	}
	defer removeStaging(staged, &err)
	if err := copyDatabase(ctx, src, staged); err != nil {
		return "", fmt.Errorf("copying %s: %w", src, err)
	}
	if err := verifyCopy(ctx, staged, result.Classification, schemas); err != nil {
		return "", fmt.Errorf("copy of %s failed verification: %w", src, err)
	}
	if err := syncFile(staged); err != nil {
		return "", err
	}
	newLock, err := lockDatabase(staged)
	if err != nil {
		return "", err
	}
	defer newLock.Close()

	var present []string
	for _, suffix := range append([]string{""}, sidecars...) {
		if _, err := os.Lstat(path + suffix); err == nil {
			present = append(present, suffix)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
	}

	type move struct{ from, to string }
	var moved []move
	var marker string
	if len(present) > 0 {
		kept = filepath.Join(backupsDir, "replaced-"+time.Now().Format("20060102-150405.000000000"))
		if err := os.Mkdir(kept, 0o700); err != nil {
			return "", fmt.Errorf("making %s: %w", kept, err)
		}
		marker = filepath.Join(kept, restoreMarker)
		text := fmt.Sprintf("A restore of %s from %s started at %s and has not finished.\r\nThe database files it "+
			"replaced are in this folder. Move them back to restore the previous state.\r\n", path, src,
			time.Now().Format(time.RFC3339))
		if err := os.WriteFile(marker, []byte(text), 0o600); err != nil {
			os.Remove(marker)
			os.Remove(kept)
			return "", fmt.Errorf("making %s: %w", marker, err)
		}
		if err := syncFile(marker); err != nil {
			os.Remove(marker)
			os.Remove(kept)
			return "", err
		}
	}

	// undo moves the original files back and, if all went back, removes the marker and the emptied folder.
	undo := func(cause error) error {
		var errs []error
		for i := len(moved) - 1; i >= 0; i-- {
			if err := os.Rename(moved[i].to, moved[i].from); err != nil {
				errs = append(errs, err)
			}
		}
		if len(errs) > 0 {
			return fmt.Errorf("%w; moving the original files back also failed, they are in %s (see %s): %v",
				cause, kept, restoreMarker, errors.Join(errs...))
		}
		syncDir(dir)
		if marker != "" {
			os.Remove(marker)
			os.Remove(kept)
		}
		return fmt.Errorf("%w; the original files are back in place and nothing changed", cause)
	}

	for _, suffix := range present {
		from := path + suffix
		to := filepath.Join(kept, filepath.Base(from))
		if err := os.Rename(from, to); err != nil {
			return "", undo(fmt.Errorf("moving %s aside: %w", from, err))
		}
		moved = append(moved, move{from, to})
		if err := fault("moved" + suffix); err != nil {
			return "", undo(err)
		}
	}
	if len(moved) > 0 {
		if err := syncDir(kept); err != nil {
			return "", undo(err)
		}
	}

	err = fault("publish")
	if err == nil {
		err = publish(staged, path)
	}
	if err != nil {
		return "", undo(fmt.Errorf("putting the restored database in place: %w", err))
	}
	if err := syncDir(dir); err != nil {
		return "", fmt.Errorf("the restore is done, but %s could not be synced: %w", dir, err)
	}
	if marker != "" {
		if err := os.Remove(marker); err != nil {
			return "", fmt.Errorf("the restore is done, but its marker %s could not be removed: %w", marker, err)
		}
	}
	return kept, nil
}

func requireRegular(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	return nil
}

func copyDatabase(ctx context.Context, src, dst string) error {
	db, err := openFile(src, "ro")
	if err != nil {
		return err
	}
	defer db.Close()
	_, err = db.ExecContext(ctx, "VACUUM INTO ?", dst)
	return err
}
