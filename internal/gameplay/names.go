package gameplay

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/StillJC/e-AmuseLink/internal/catalog"
)

// Song and course names from the catalog (see internal/catalog). Names are used only when the database's catalog
// tables hold exactly this program's built-in catalog (same data version and content digest); the names then come
// from the built-in data, which those tables were just shown to equal. Otherwise every number is shown alone: a
// partly written, older, newer or altered catalog is never shown. A number the catalog does not map has no name.

// builtinCatalog is the built-in data; a variable so that tests can substitute faulty data.
var builtinCatalog = catalog.Builtin

// CatalogStatus describes the song catalog the pages use.
type CatalogStatus struct {
	InUse    bool
	Version  int64 // the built-in data version, 0 when the built-in data is invalid
	Coverage catalog.Coverage
	Problem  string // why the catalog is not in use; controlled text
}

type familyNumber struct {
	family, kind string
	number       int64
}

type familyCode struct {
	family string
	code   int64
}

type catalogNames struct {
	gen       uint64
	status    CatalogStatus
	songs     map[familyCode]catalog.Song
	numbers   map[familyNumber]int64
	courses   map[familyCode]string
	ambiguous map[[2]string][][2]int64 // by family and column, from the built-in data
}

// names returns the catalog for database generation gen, checked once per generation. Errors are those of reading
// the database; a catalog that cannot be used is not an error.
func (s *Service) names(ctx context.Context, gen uint64) (*catalogNames, error) {
	s.mu.Lock()
	n := s.catalog
	s.mu.Unlock()
	if n != nil && n.gen == gen {
		return n, nil
	}
	n = &catalogNames{gen: gen}
	data, err := builtinCatalog()
	if err != nil {
		n.status.Problem = "the catalog data built into this e-AmuseLink is invalid"
	} else {
		n.status.Version, n.status.Coverage = data.Version, data.Coverage()
		n.ambiguous = map[[2]string][][2]int64{}
		for _, l := range data.Numbers {
			if len(l.Ambiguous) > 0 {
				n.ambiguous[[2]string{l.Family, l.Kind}] = l.Ambiguous
			}
		}
		var version int64
		var digest string
		if _, err := s.read(ctx, gen, func(ctx context.Context, c *sql.Conn, _ uint64) error {
			var err error
			version, digest, err = catalog.Stored(ctx, c)
			return err
		}); err != nil {
			return nil, err
		}
		switch {
		case version == data.Version && digest == data.Digest():
			n.use(data)
		case version == 0:
			n.status.Problem = "the database holds no complete song catalog"
		default:
			n.status.Problem = fmt.Sprintf("the database's song catalog (data version %d) is not the one built into "+
				"this e-AmuseLink (data version %d); it is replaced the next time the game service starts", version, data.Version)
		}
	}
	if !n.status.InUse && s.Log != nil {
		s.Log("song catalog not in use: %s; songs are shown by number", n.status.Problem)
	}
	s.mu.Lock()
	s.catalog = n
	s.mu.Unlock()
	return n, nil
}

func (n *catalogNames) use(d *catalog.Data) {
	n.status.InUse = true
	n.songs = map[familyCode]catalog.Song{}
	n.numbers = map[familyNumber]int64{}
	n.courses = map[familyCode]string{}
	for _, s := range d.Songs {
		n.songs[familyCode{s.Family, s.Code}] = s
	}
	for _, l := range d.Numbers {
		for _, m := range l.Map {
			n.numbers[familyNumber{l.Family, l.Kind, m[0]}] = m[1]
		}
	}
	for _, c := range d.Courses {
		n.courses[familyCode{c.Family, c.Number}] = c.Name
	}
}

// Catalog reports the song catalog's state for the current database.
func (s *Service) Catalog(ctx context.Context) (CatalogStatus, error) {
	var gen uint64
	if _, err := s.read(ctx, 0, func(_ context.Context, _ *sql.Conn, g uint64) error { gen = g; return nil }); err != nil {
		return CatalogStatus{}, err
	}
	n, err := s.names(ctx, gen)
	if err != nil {
		return CatalogStatus{}, err
	}
	return n.status, nil
}

// Name is what a page shows for a song or course: Title is "" when the catalog does not name the number.
type Name struct {
	Title     string
	Complete  bool // false when the only title known fills a game's 15-character field, and may be cut short
	Course    bool // a course rather than a song
	Ambiguous bool // the number stands for different songs on cabinets with different update histories
}

func (n *catalogNames) ambiguousNumber(f *Family, number int64) bool {
	for _, r := range n.ambiguous[[2]string{f.Key, f.Song}] {
		if number >= r[0] && number <= r[1] {
			return true
		}
	}
	return false
}

func (n *catalogNames) name(f *Family, song, course int64) Name {
	if f.Course && course != -1 {
		return Name{Title: n.courses[familyCode{f.Key, course}], Complete: true, Course: true}
	}
	nm := Name{Ambiguous: n.ambiguousNumber(f, song)}
	if code, ok := n.numbers[familyNumber{f.Key, f.Song, song}]; ok {
		s := n.songs[familyCode{f.Key, code}]
		nm.Title, nm.Complete = s.Title, s.Complete
	}
	return nm
}

func (n *catalogNames) results(f *Family, rs []Result) {
	for i := range rs {
		rs[i].Name = n.name(f, rs[i].Song, rs[i].Course)
	}
}

func (n *catalogNames) charts(f *Family, cs []Chart) {
	for i := range cs {
		cs[i].Name = n.name(f, cs[i].Song, cs[i].Course)
	}
}
