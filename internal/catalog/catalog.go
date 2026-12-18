// Package catalog holds e-AmuseLink's built-in song and course catalog: the factual names behind the numbers the
// games send, so that pages can show a song's title beside the musicid or netid stored with a result.
//
// The data (catalog.json) was compiled during development from the games' own program data and checked against
// the games' code (tools/catalog; docs/CATALOG.md describes how each number is assigned). It contains names and
// numbers only: no artwork, audio, chart or program data. Users need no game media: the data is part of the program
// and is written into the database's catalog_* tables, which hold no player data and which nothing refers to.
//
// The catalog only names things. Anything wrong with it (invalid built-in data, a damaged or different copy in the
// database) makes the pages show the stored numbers alone; it never stops a database from being used or a result
// from being stored.
package catalog

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

//go:embed catalog.json
var embedded []byte

// Data is a catalog. Values from Parse and Builtin are validated and must not be changed.
type Data struct {
	Version int64    `json:"data_version"`
	Songs   []Song   `json:"songs"`
	Numbers []Number `json:"numbers"`
	Courses []Course `json:"courses"`

	digest string
}

// Song is one song's title in one family's games, by the song's code.
type Song struct {
	Family   string `json:"family"`
	Code     int64  `json:"code"`
	Title    string `json:"title"`
	Complete bool   `json:"complete"` // false when the only known title fills a 15-character field: it may be cut short
}

// Number lists what the values of one song column mean in one family's tables: pairs of [number, code].
// Ambiguous lists ranges [first, last] of values the games send whose meaning differs between cabinets (see
// docs/CATALOG.md); they are never mapped. Ambiguous is part of the program only, not of the database tables.
type Number struct {
	Family    string     `json:"family"`
	Kind      string     `json:"kind"`
	Map       [][2]int64 `json:"map"`
	Ambiguous [][2]int64 `json:"ambiguous,omitempty"`
}

// Course is one course of one family, by the number stored in courseid.
type Course struct {
	Family string  `json:"family"`
	Number int64   `json:"number"`
	Name   string  `json:"name"`
	Songs  []int64 `json:"songs"`
}

// Builtin returns the catalog built into this program, parsed and validated once. An error means the built-in
// data cannot be used; callers show numbers instead.
var Builtin = sync.OnceValues(func() (*Data, error) { return Parse(embedded) })

// Parse reads and validates catalog data.
func Parse(b []byte) (*Data, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var d Data
	if err := dec.Decode(&d); err != nil {
		return nil, fmt.Errorf("catalog data: %w", err)
	}
	// The document must be followed by nothing but white space: Decode stops after one value, and More would
	// accept a stray closing bracket.
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("catalog data: unexpected content after the catalog")
	}
	if err := d.validate(); err != nil {
		return nil, fmt.Errorf("catalog data: %w", err)
	}
	d.digest = digestOf(d.rows())
	return &d, nil
}

func cleanText(s string) bool {
	if s == "" || s != strings.TrimSpace(s) || !utf8.ValidString(s) || len(s) > 200 {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

type songKey struct {
	family string
	code   int64
}

func (d *Data) validate() error {
	if d.Version < 1 {
		return fmt.Errorf("data version %d", d.Version)
	}
	songs := map[songKey]bool{}
	for _, s := range d.Songs {
		k := songKey{s.Family, s.Code}
		switch {
		case !cleanText(s.Family) || s.Code < 0:
			return fmt.Errorf("song %q %d: no family or a negative code", s.Family, s.Code)
		case songs[k]:
			return fmt.Errorf("song %s %d listed twice", s.Family, s.Code)
		case !cleanText(s.Title):
			return fmt.Errorf("song %s %d: title is not clean text", s.Family, s.Code)
		}
		songs[k] = true
	}
	lists := map[[2]string]bool{}
	for _, n := range d.Numbers {
		k := [2]string{n.Family, n.Kind}
		if !cleanText(n.Family) || !cleanText(n.Kind) || lists[k] {
			return fmt.Errorf("number list %q %q listed twice or unnamed", n.Family, n.Kind)
		}
		lists[k] = true
		seen := map[int64]bool{}
		for _, m := range n.Map {
			if m[0] < 0 || seen[m[0]] {
				return fmt.Errorf("%s %s: number %d negative or listed twice", n.Family, n.Kind, m[0])
			}
			seen[m[0]] = true
			if !songs[songKey{n.Family, m[1]}] {
				return fmt.Errorf("%s %s: number %d names song %d, which has no title in %s", n.Family, n.Kind, m[0], m[1], n.Family)
			}
		}
		for _, r := range n.Ambiguous {
			if r[0] < 0 || r[1] < r[0] {
				return fmt.Errorf("%s %s: ambiguous range %v", n.Family, n.Kind, r)
			}
			for v := range seen {
				if v >= r[0] && v <= r[1] {
					return fmt.Errorf("%s %s: number %d is both mapped and ambiguous", n.Family, n.Kind, v)
				}
			}
		}
	}
	courses := map[songKey]bool{}
	for _, c := range d.Courses {
		k := songKey{c.Family, c.Number}
		switch {
		case !cleanText(c.Family) || c.Number < 0 || courses[k]:
			return fmt.Errorf("course %q %d listed twice, unnamed or negative", c.Family, c.Number)
		case !cleanText(c.Name):
			return fmt.Errorf("course %s %d: name is not clean text", c.Family, c.Number)
		}
		courses[k] = true
		for _, code := range c.Songs {
			if !songs[songKey{c.Family, code}] {
				return fmt.Errorf("course %s %d: song %d has no title in %s", c.Family, c.Number, code, c.Family)
			}
		}
	}
	return nil
}

// Digest identifies the catalog's content as the database tables hold it (Ambiguous is not stored).
func (d *Data) Digest() string { return d.digest }

// Canonical rows: one text line per table row, each table's rows in primary-key order, values typed (i: integer,
// s: quoted text). The same rendering is used for the built-in data and for what the database holds, so equal
// digests mean equal table contents.
func intVal(v int64) string   { return "i" + strconv.FormatInt(v, 10) }
func textVal(v string) string { return "s" + strconv.Quote(v) }

func (d *Data) rows() []string {
	var out []string
	out = append(out, "info "+intVal(1)+" "+intVal(d.Version))
	songs := append([]Song(nil), d.Songs...)
	sort.Slice(songs, func(i, j int) bool {
		if songs[i].Family != songs[j].Family {
			return songs[i].Family < songs[j].Family
		}
		return songs[i].Code < songs[j].Code
	})
	for _, s := range songs {
		out = append(out, "song "+textVal(s.Family)+" "+intVal(s.Code)+" "+textVal(s.Title)+" "+intVal(int64(boolInt(s.Complete))))
	}
	type num struct {
		family, kind string
		number, code int64
	}
	var nums []num
	for _, n := range d.Numbers {
		for _, m := range n.Map {
			nums = append(nums, num{n.Family, n.Kind, m[0], m[1]})
		}
	}
	sort.Slice(nums, func(i, j int) bool {
		a, b := nums[i], nums[j]
		if a.family != b.family {
			return a.family < b.family
		}
		if a.kind != b.kind {
			return a.kind < b.kind
		}
		return a.number < b.number
	})
	for _, n := range nums {
		out = append(out, "number "+textVal(n.family)+" "+textVal(n.kind)+" "+intVal(n.number)+" "+intVal(n.code))
	}
	courses := append([]Course(nil), d.Courses...)
	sort.Slice(courses, func(i, j int) bool {
		if courses[i].Family != courses[j].Family {
			return courses[i].Family < courses[j].Family
		}
		return courses[i].Number < courses[j].Number
	})
	for _, c := range courses {
		out = append(out, "course "+textVal(c.Family)+" "+intVal(c.Number)+" "+textVal(c.Name))
	}
	for _, c := range courses {
		for i, code := range c.Songs {
			out = append(out, "course_song "+textVal(c.Family)+" "+intVal(c.Number)+" "+intVal(int64(i+1))+" "+intVal(code))
		}
	}
	return out
}

func digestOf(rows []string) string {
	h := sha256.New()
	for _, r := range rows {
		h.Write([]byte(r))
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Querier runs queries: a *sql.DB, *sql.Conn or *sql.Tx.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// Execer runs statements: a *sql.Tx, *sql.Conn or *sql.DB.
type Execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// storedQueries read every catalog row in the order rows() uses. Each value is rendered by its stored type, so a
// value of another type gives another digest instead of an error.
var storedQueries = []struct{ prefix, query string }{
	{"info", "SELECT id, data_version FROM catalog_info ORDER BY id"},
	{"song", "SELECT family, code, title, title_complete FROM catalog_song ORDER BY family, code"},
	{"number", "SELECT family, kind, number, code FROM catalog_song_number ORDER BY family, kind, number"},
	{"course", "SELECT family, number, name FROM catalog_course ORDER BY family, number"},
	{"course_song", "SELECT family, number, position, code FROM catalog_course_song ORDER BY family, number, position"},
}

// Stored returns the data version and the content digest of the catalog the database holds. The version is 0 when
// none is recorded or it is not an integer. Errors are only those of reading the database itself.
func Stored(ctx context.Context, q Querier) (version int64, digest string, err error) {
	var all []string
	for _, sq := range storedQueries {
		lines, v, err := storedRows(ctx, q, sq.prefix, sq.query)
		if err != nil {
			return 0, "", err
		}
		if sq.prefix == "info" {
			version = v
		}
		all = append(all, lines...)
	}
	return version, digestOf(all), nil
}

func storedRows(ctx context.Context, q Querier, prefix, query string) (lines []string, version int64, err error) {
	rows, err := q.QueryContext(ctx, query)
	if err != nil {
		return nil, 0, err
	}
	defer func() {
		if cerr := rows.Close(); err == nil {
			err = cerr
		}
	}()
	cols, err := rows.Columns()
	if err != nil {
		return nil, 0, err
	}
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, 0, err
		}
		line := prefix
		for _, v := range vals {
			line += " " + render(v)
		}
		if prefix == "info" && len(vals) == 2 {
			if v, ok := vals[1].(int64); ok {
				version = v
			}
		}
		lines = append(lines, line)
	}
	return lines, version, rows.Err()
}

func render(v any) string {
	switch v := v.(type) {
	case int64:
		return intVal(v)
	case string:
		return textVal(v)
	case []byte:
		return "b" + strconv.Quote(string(v))
	case nil:
		return "null"
	default:
		return fmt.Sprintf("x%T:%v", v, v)
	}
}

// Sync replaces the contents of the catalog tables with d, using tx; the caller commits or rolls back. It touches
// no other table.
func Sync(ctx context.Context, tx Execer, d *Data) error {
	for _, t := range []string{"catalog_course_song", "catalog_course", "catalog_song_number", "catalog_song", "catalog_info"} {
		// Fixed table names; no request text reaches this statement.
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+t); err != nil {
			return fmt.Errorf("catalog: clearing %s: %w", t, err)
		}
	}
	for _, s := range d.Songs {
		if _, err := tx.ExecContext(ctx, "INSERT INTO catalog_song (family, code, title, title_complete) VALUES (?, ?, ?, ?)",
			s.Family, s.Code, s.Title, boolInt(s.Complete)); err != nil {
			return fmt.Errorf("catalog: song %s %d: %w", s.Family, s.Code, err)
		}
	}
	for _, n := range d.Numbers {
		for _, m := range n.Map {
			if _, err := tx.ExecContext(ctx, "INSERT INTO catalog_song_number (family, kind, number, code) VALUES (?, ?, ?, ?)",
				n.Family, n.Kind, m[0], m[1]); err != nil {
				return fmt.Errorf("catalog: %s %s %d: %w", n.Family, n.Kind, m[0], err)
			}
		}
	}
	for _, c := range d.Courses {
		if _, err := tx.ExecContext(ctx, "INSERT INTO catalog_course (family, number, name) VALUES (?, ?, ?)",
			c.Family, c.Number, c.Name); err != nil {
			return fmt.Errorf("catalog: course %s %d: %w", c.Family, c.Number, err)
		}
		for i, code := range c.Songs {
			if _, err := tx.ExecContext(ctx, "INSERT INTO catalog_course_song (family, number, position, code) VALUES (?, ?, ?, ?)",
				c.Family, c.Number, i+1, code); err != nil {
				return fmt.Errorf("catalog: course %s %d song %d: %w", c.Family, c.Number, i+1, err)
			}
		}
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO catalog_info (id, data_version) VALUES (1, ?)", d.Version); err != nil {
		return fmt.Errorf("catalog: recording the data version: %w", err)
	}
	return nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Coverage summarizes a catalog for display.
type Coverage struct {
	Titles    int // titles over all families
	Shortened int // of which possibly cut short
	Numbers   int // stored song numbers with a meaning
	Courses   int
}

func (d *Data) Coverage() Coverage {
	c := Coverage{Titles: len(d.Songs), Courses: len(d.Courses)}
	for _, s := range d.Songs {
		if !s.Complete {
			c.Shortened++
		}
	}
	for _, n := range d.Numbers {
		c.Numbers += len(n.Map)
	}
	return c
}
