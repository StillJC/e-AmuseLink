package database

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"sort"
	"strings"
)

// CurrentVersion is the schema version e-AmuseLink writes to PRAGMA user_version. Version 1 is the eamold schema
// from upstream be8d773 onward, unchanged through the ArcadeDuck integration commits. Version 2 records when
// results were stored and profiles made or changed, and keeps card identities unique per instrument rather than
// across guitar and drums (see migrationV2). Version 3 adds the song and course catalog tables (see migrationV3 and
// internal/catalog). Version 4 lets distinct GF11/DM10 cards share an IR registration ID (see migrationV4). Databases
// made by eamold itself carry user_version 0.
const CurrentVersion = 4

// Earlier eamold schemas, each the concatenation of every services/*/sql/schema.sql of one upstream commit. They are
// used only to recognize a database; see history/*.sql for their sources.
//
//go:embed history/*.sql
var history embed.FS

const (
	// Upstream 08e742d through 3485540, including the release builds tagged at 474c3d6, 351e298, ed5f763 and
	// 3485540. It lacks gf10dm9_ex_progress, which be8d773 added; nothing else differs.
	baselineRelease2024 = "history/eamold-08e742d.sql"
	// Upstream b8366f2 through 4c5185f: development builds of the first three days. Four puzzle tables had a primary
	// key without the puzzle number, so they held one row per card. Not migrated.
	baselineInitial = "history/eamold-b8366f2.sql"
	// e-AmuseLink schema version 1: the eamold schema from be8d773, with user_version 1.
	baselineV1 = "history/e-amuselink-v1.sql"
	// e-AmuseLink schema version 2 (S3.5).
	baselineV2 = "history/e-amuselink-v2.sql"
	// e-AmuseLink schema version 3 (S3.6).
	baselineV3 = "history/e-amuselink-v3.sql"
)

// Kind is what Classify found in a database.
type Kind int

const (
	KindCurrent           Kind = iota // user_version 1, matching schema
	KindEmpty                         // no tables, user_version 0
	KindLegacyCurrent                 // user_version 0, current eamold schema
	KindLegacyRelease2024             // user_version 0, eamold June 2024 release schema
	KindLegacyUnsupported             // user_version 0, eamold initial development schema
	KindNewer                         // user_version above CurrentVersion
	KindUnknown                       // anything else
	KindPreviousV1                    // user_version 1, e-AmuseLink schema version 1
	KindPreviousV2                    // user_version 2, e-AmuseLink schema version 2
	KindPreviousV3                    // user_version 3, e-AmuseLink schema version 3
)

// Migratable says whether a database of this kind can be used: it is current, or e-AmuseLink brings it up to date,
// after a backup, the next time the game service starts.
func (k Kind) Migratable() bool {
	switch k {
	case KindCurrent, KindPreviousV1, KindPreviousV2, KindPreviousV3, KindLegacyCurrent, KindLegacyRelease2024:
		return true
	}
	return false
}

func (k Kind) String() string {
	switch k {
	case KindCurrent:
		return "current"
	case KindEmpty:
		return "empty"
	case KindLegacyCurrent:
		return "eamold (current schema, unversioned)"
	case KindLegacyRelease2024:
		return "eamold June 2024 release schema (before upstream be8d773)"
	case KindLegacyUnsupported:
		return "eamold initial development schema (upstream b8366f2-4c5185f)"
	case KindPreviousV1:
		return "e-AmuseLink schema version 1"
	case KindPreviousV2:
		return "e-AmuseLink schema version 2"
	case KindPreviousV3:
		return "e-AmuseLink schema version 3"
	case KindNewer:
		return "newer than this e-AmuseLink"
	default:
		return "unrecognized"
	}
}

type Classification struct {
	Kind        Kind
	UserVersion int64
	// For KindUnknown, how the database differs from the current schema; at most maxDifferences entries.
	Differences []string
}

// Schemas holds the structures a database is compared against.
type Schemas struct {
	current     string // SQL that creates the current schema
	fingerprint map[string]shape
	release2024 map[string]shape
	initial     map[string]shape
	v1          map[string]shape
	v2          map[string]shape
	v3          map[string]shape
	v1SQL       string // SQL that creates the version 1 schema; tests make older databases with it
}

// LoadSchemas reads every services/*/sql/schema.sql in services, applied in name order as eamold always has, and
// builds the structures of the current and earlier schemas.
func LoadSchemas(services fs.FS) (*Schemas, error) {
	names, err := fs.Glob(services, "services/*/sql/schema.sql")
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("no services/*/sql/schema.sql files")
	}
	sort.Strings(names)

	var b strings.Builder
	for _, name := range names {
		text, err := fs.ReadFile(services, name)
		if err != nil {
			return nil, err
		}
		b.Write(text)
		b.WriteString(";\n")
	}

	s := &Schemas{current: b.String()}
	if s.fingerprint, err = shapeOfSQL(s.current); err != nil {
		return nil, fmt.Errorf("current schema: %w", err)
	}
	for _, h := range []struct {
		file string
		dst  *map[string]shape
	}{{baselineRelease2024, &s.release2024}, {baselineInitial, &s.initial}, {baselineV1, &s.v1}, {baselineV2, &s.v2}, {baselineV3, &s.v3}} {
		text, err := history.ReadFile(h.file)
		if err != nil {
			return nil, err
		}
		if h.file == baselineV1 {
			s.v1SQL = string(text)
		}
		if *h.dst, err = shapeOfSQL(string(text)); err != nil {
			return nil, fmt.Errorf("%s: %w", h.file, err)
		}
	}
	return s, nil
}

// querier is a database or a transaction: Classify also checks a migration's result before it commits.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Classify identifies the schema of an open database. It only reads.
func (s *Schemas) Classify(ctx context.Context, db querier) (Classification, error) {
	var c Classification
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&c.UserVersion); err != nil {
		return c, err
	}
	got, err := shapeOf(ctx, db)
	if err != nil {
		return c, err
	}

	switch {
	case c.UserVersion > CurrentVersion:
		c.Kind = KindNewer
	case c.UserVersion == CurrentVersion:
		if c.Differences = diff(s.fingerprint, got); len(c.Differences) == 0 {
			c.Kind = KindCurrent
		} else {
			c.Kind = KindUnknown
		}
	case c.UserVersion == 3:
		if c.Differences = diff(s.v3, got); len(c.Differences) == 0 {
			c.Kind = KindPreviousV3
		} else {
			c.Kind = KindUnknown
		}
	case c.UserVersion == 2:
		if c.Differences = diff(s.v2, got); len(c.Differences) == 0 {
			c.Kind = KindPreviousV2
		} else {
			c.Kind = KindUnknown
		}
	case c.UserVersion == 1:
		if c.Differences = diff(s.v1, got); len(c.Differences) == 0 {
			c.Kind = KindPreviousV1
		} else {
			c.Kind = KindUnknown
		}
	case c.UserVersion != 0:
		c.Kind = KindUnknown
		c.Differences = []string{fmt.Sprintf("user_version %d is not one e-AmuseLink or eamold uses", c.UserVersion)}
	case len(got) == 0:
		c.Kind = KindEmpty
	case len(diff(s.v1, got)) == 0:
		// eamold's own current schema is e-AmuseLink's version 1.
		c.Kind = KindLegacyCurrent
	case len(diff(s.release2024, got)) == 0:
		c.Kind = KindLegacyRelease2024
	case len(diff(s.initial, got)) == 0:
		c.Kind = KindLegacyUnsupported
	default:
		// An unversioned database was made by eamold, so it is described against eamold's schema.
		c.Kind = KindUnknown
		c.Differences = diff(s.v1, got)
	}
	return c, nil
}
