// Package gameplay reads the results, profiles and rankings that the game services store, for the management
// interface. It only reads: every query is a SELECT, run through app.App.Read on a read-only connection.
//
// The games do not share formats. Each generation's tables (a Family) have their own song key, chart field, player
// identity and result fields, and guitar and drum games of one generation share tables, told apart by game_type.
// Nothing here combines generations, instruments or identities: every query names one family's tables and one
// game_type, and a player is one profile row of one game.
//
// Card IDs, GD IDs, IR IDs, PCBIDs, machine serials and the stored card password (pass) are read only where a query
// needs them to join or to check an identifier, and never leave this package: pages get masked forms and opaque
// identifiers (see ids.go).
package gameplay

// Family describes one generation's tables, as the game services' schemas and handlers use them. Every string here
// is a fixed SQL identifier or literal: no query ever includes text from a request.
type Family struct {
	Key      string // table prefix
	Scores   string // the result table
	Profiles string // the profile table, "" when the generation has none

	// The column naming the player in Scores and Profiles: cardid or gdid. "" when results name no player.
	Ident string
	// The value Ident holds in a result recorded without a card ("guest" results), as a SQL literal.
	Guest string

	Song       string // the song key column
	SongLabel  string
	Chart      string // the chart column: seq or seq_mode
	ChartLabel string
	// The song key value that names no song (a course stage, or a stage the handler records without one).
	NoSong string

	MusicNum     bool // a musicnum column besides the song key (GF8/DM7 Power-Up)
	Detail       bool // clear, combo, skill and flags columns
	Perc         bool // a perc column (GF10/DM9 on)
	Course       bool // course results are stored with courseid and netid -1 (GF11/DM10)
	ProfileSkill bool // the profile stores a skill total that the handlers keep up to date

	Named     string // a table of named ranking records (GF8/DM7 base), "" for none
	Favorites string // a favourite-count table, "" for none
	Shops     string // a shop table, "" for none
	Puzzles   string // a puzzle progress table, "" for none
	PuzzleNo  string // its puzzle number column
	PuzzleSub string // its second progress column: out or hidden
	Ex        string // an EX challenge progress table (GF10/DM9), "" for none
}

var (
	famGF8 = &Family{Key: "gf8dm7", Scores: "gf8dm7_scores",
		Song: "musicid", SongLabel: "Music ID", Chart: "seq", ChartLabel: "seq", NoSong: "",
		Named: "gf8dm7_ranked_scores", Favorites: "gf8dm7_favorites", Shops: "gf8dm7_shops"}
	famGF8PUV = &Family{Key: "gf8dm7puv", Scores: "gf8dm7puv_scores", Profiles: "gf8dm7puv_card_profile",
		Ident: "cardid", Guest: "''",
		Song: "musicid", SongLabel: "Music ID", Chart: "seq", ChartLabel: "seq", NoSong: "",
		MusicNum: true, Detail: true,
		Favorites: "gf8dm7puv_favorites", Shops: "gf8dm7puv_shops",
		Puzzles: "gf8dm7puv_puzzles", PuzzleNo: "number", PuzzleSub: "out"}
	famGF9 = &Family{Key: "gf9dm8", Scores: "gf9dm8_scores", Profiles: "gf9dm8_card_profile",
		Ident: "cardid", Guest: "''",
		Song: "music_num", SongLabel: "Music number", Chart: "seq_mode", ChartLabel: "seq_mode", NoSong: "-1",
		Detail: true, ProfileSkill: true,
		Favorites: "gf9dm8_favorites", Shops: "gf9dm8_shops",
		Puzzles: "gf9dm8_puzzles", PuzzleNo: "number", PuzzleSub: "out"}
	famGF10 = &Family{Key: "gf10dm9", Scores: "gf10dm9_scores", Profiles: "gf10dm9_card_profile",
		Ident: "cardid", Guest: "''",
		Song: "netid", SongLabel: "Net ID", Chart: "seq_mode", ChartLabel: "seq_mode", NoSong: "-1",
		Detail: true, Perc: true, ProfileSkill: true,
		Shops:   "gf10dm9_shops",
		Puzzles: "gf10dm9_puzzle", PuzzleNo: "puzzle_no", PuzzleSub: "hidden", Ex: "gf10dm9_ex_progress"}
	famGF11 = &Family{Key: "gf11dm10", Scores: "gf11dm10_scores", Profiles: "gf11dm10_card_profile",
		Ident: "gdid", Guest: "-1",
		Song: "netid", SongLabel: "Net ID", Chart: "seq_mode", ChartLabel: "seq_mode", NoSong: "-1",
		Detail: true, Perc: true, Course: true, ProfileSkill: true,
		Shops:   "gf11dm10_shops",
		Puzzles: "gf11dm10_puzzle", PuzzleNo: "puzzle_no", PuzzleSub: "hidden"}
)

// Game is one game service: one family and one game_type.
type Game struct {
	Key        string // short name used in addresses: one of the fixed keys below
	Title      string
	Short      string
	Instrument string
	GameType   int64    // services/gfdm_common/constants: 0 guitar, 1 drums
	Models     []string // the service names the game registers, from its service.go
	Family     *Family
}

// HasProfiles reports whether the game keeps player profiles.
func (g *Game) HasProfiles() bool { return g.Family.Profiles != "" }

// Games are the ten game services, in the order e-AmuseLink's documentation lists them. The model IDs and game
// types are those in each service's service.go.
var Games = []*Game{
	{Key: "gf8", Title: "GuitarFreaks 8th Mix", Short: "GF8", Instrument: "Guitar", GameType: 0, Models: []string{"C08:*:A:*"}, Family: famGF8},
	{Key: "dm7", Title: "DrumMania 7th Mix", Short: "DM7", Instrument: "Drums", GameType: 1, Models: []string{"C07:*:A:*"}, Family: famGF8},
	{Key: "gf8puv", Title: "GuitarFreaks 8th Mix Power-Up Version", Short: "GF8 PUV", Instrument: "Guitar", GameType: 0, Models: []string{"C08:*:B:*"}, Family: famGF8PUV},
	{Key: "dm7puv", Title: "DrumMania 7th Mix Power-Up Version", Short: "DM7 PUV", Instrument: "Drums", GameType: 1, Models: []string{"C07:*:B:*"}, Family: famGF8PUV},
	{Key: "gf9", Title: "GuitarFreaks 9th Mix", Short: "GF9", Instrument: "Guitar", GameType: 0, Models: []string{"C39:*:*:*"}, Family: famGF9},
	{Key: "dm8", Title: "DrumMania 8th Mix", Short: "DM8", Instrument: "Drums", GameType: 1, Models: []string{"C38:*:*:*"}, Family: famGF9},
	{Key: "gf10", Title: "GuitarFreaks 10th Mix", Short: "GF10", Instrument: "Guitar", GameType: 0, Models: []string{"D10:*:*:*"}, Family: famGF10},
	{Key: "dm9", Title: "DrumMania 9th Mix", Short: "DM9", Instrument: "Drums", GameType: 1, Models: []string{"D09:*:*:*"}, Family: famGF10},
	{Key: "gf11", Title: "GuitarFreaks 11th Mix", Short: "GF11", Instrument: "Guitar", GameType: 0, Models: []string{"D39:*:*:*"}, Family: famGF11},
	{Key: "dm10", Title: "DrumMania 10th Mix", Short: "DM10", Instrument: "Drums", GameType: 1, Models: []string{"D40:*:*:*"}, Family: famGF11},
}

// GameByKey returns the game with the given key, or nil.
func GameByKey(key string) *Game {
	for _, g := range Games {
		if g.Key == key {
			return g
		}
	}
	return nil
}

func gameIndex(g *Game) int {
	for i, x := range Games {
		if x == g {
			return i
		}
	}
	return -1
}

// Features lists what the game's tables hold, for the Games page.
func (g *Game) Features() []string {
	f := g.Family
	var out []string
	if f.Profiles != "" {
		out = append(out, "Player profiles")
	}
	if f.Named != "" {
		out = append(out, "Named ranking records", "Anonymous results")
	} else if f.Profiles != "" {
		out = append(out, "Card and guest results")
	}
	if f.Detail {
		out = append(out, "Clear, combo and skill per result")
	}
	if f.Perc {
		out = append(out, "Percentage per result")
	}
	if f.ProfileSkill {
		out = append(out, "Stored skill total")
	}
	if f.Course {
		out = append(out, "Course results")
	}
	if f.Puzzles != "" {
		out = append(out, "Puzzle progress")
	}
	if f.Ex != "" {
		out = append(out, "EX challenge progress")
	}
	if f.Favorites != "" {
		out = append(out, "Favourite counts")
	}
	if f.Shops != "" {
		out = append(out, "Shop points")
	}
	return out
}
