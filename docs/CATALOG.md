# Song and course catalog

e-AmuseLink names the songs and courses behind the numbers the games store with each result. The names come from a
catalog built into the program: users need no game discs, HDD images, extraction tools or downloads, and
e-AmuseLink makes no network request for it. The stored numbers themselves are never changed; names are only shown
beside them.

## What it contains

[internal/catalog/catalog.json](../internal/catalog/catalog.json) (data version 1) lists facts only:

- **Song titles**, per game generation (family), by the song's 4-digit code.
- **Number meanings**: for each family and stored column, which song code each stored number stands for, and which
  numbers are known to be ambiguous.
- **Course names** for GF11/DM10, by the number stored in `courseid`, with their four songs.

It contains no audio, charts, artwork, video, program code or other game asset, and no artist or difficulty names.

### Coverage

Mapped numbers and complete titles are counted separately: a number can be mapped to a song whose title is only
known shortened.

| Family | Column | Numbers mapped | of which with a complete title | Not mapped |
|---|---|---|---|---|
| `gf8dm7` (GF8, DM7) | `musicid` | 108 | 108 | none sent |
| `gf8dm7puv` (GF8, DM7 Power-Up) | `musicid` | 119 | 119 | none sent |
| `gf8dm7puv` | `musicnum` | 119 | 119 | none sent |
| `gf9dm8` (GF9, DM8) | `music_num` | 123 | 123 | none sent |
| `gf10dm9` (GF10, DM9) | `netid` | 159 | 143 | 159–176 (ambiguous) |
| `gf11dm10` (GF11, DM10) | `netid` | 201 of 219 | 169 | positions of codes 951–968 (no title known) |
| `gf11dm10` | `courseid` | 15 courses | 15 | none sent |

Titles: 710 entries (gf8dm7 108, gf8dm7puv 119, gf9dm8 123, gf10dm9 159, gf11dm10 201). 48 of them are possibly
shortened: 16 in GF10/DM9 and 32 in GF11/DM10, for 32 distinct song codes (16 codes are shortened in both).

## How it reaches the database

Five tables (`services/catalog/sql/schema.sql`) hold the catalog. They hold no player data, and no game table refers
to them:

| Table | Content |
|---|---|
| `catalog_info` | the catalog data version (one row) |
| `catalog_song` | `family`, `code`, `title`, `title_complete` |
| `catalog_song_number` | `family`, `kind` (the column: `musicid`, `musicnum`, `music_num` or `netid`), `number`, `code` |
| `catalog_course` | `family`, `number`, `name` |
| `catalog_course_song` | `family`, `number`, `position`, `code` |

- Database **schema version 3** adds the tables. A version 1 or 2 database, or an eamold database, is backed up and
  migrated as before; the version 3 step only creates the empty tables, and changes no other table or row.
- On every start of the game service, e-AmuseLink reads the catalog tables and compares their data version and a
  digest of their whole content with the program's built-in catalog.
  - If both match, nothing is written.
  - Otherwise (a new database, a migrated one, another data version, or rows missing, added or changed at the same
    version) the catalog tables are emptied and refilled in one transaction. The result is read back and compared
    again before it commits; any failure rolls the whole replacement back. Only the catalog tables are touched, so
    no backup is made; profiles, results, score ids and autoincrement sequences are unchanged.
- **Older and newer e-AmuseLink.** The catalog in the database always becomes the running program's. An older
  e-AmuseLink started on a database last used by a newer one writes its own, older catalog (schema version 3 is
  the same); the newer one writes its catalog back on its next start. Game data is unaffected either way. A newer
  *schema* version is refused as before.

### When the catalog cannot be used

The catalog only names things, so a problem with it never stops a healthy database from being used or a result from
being stored:

- **Invalid built-in data** (it is validated when first used: every number and course must name a song titled in
  its family, nothing listed twice, titles clean text): the catalog tables are left as they are, a warning is
  logged, and every page shows numbers.
- **A replacement that fails** for a reason other than the storage itself (for example another program holding a
  lock): it is rolled back, a warning is logged, and the pages show numbers until a later start succeeds.
- **Storage failures** while reading or writing the catalog (a damaged database file, an I/O error, a full disk)
  are not absorbed: the start fails, as it would for any other table, and the database is not changed.
- **The pages** use the catalog only when the database's catalog tables hold exactly the program's catalog (same
  data version and content digest, checked once per database generation). A partly written, older, newer or
  altered catalog is never shown; the pages show numbers and say why on the Games and About pages, and the log
  says so once. Errors reading the database reach the page as before.

## What each stored number means

The games' own code was read to see how each value they send is produced. The song **code** is the number in a
song's file names; it identifies the same song in every game and revision.

| Family | Column | Meaning |
|---|---|---|
| `gf8dm7`, `gf8dm7puv` | `musicid` | the song code |
| `gf8dm7puv` | `musicnum` | the song's row in the Power-Up music table (shown as its own column; not used for naming) |
| `gf9dm8` | `music_num` | the song's row in the music table, found by a binary search on the code |
| `gf10dm9`, `gf11dm10` | `netid` | the song's position in the `net_id` list the cabinet holds |
| `gf11dm10` | `courseid` | the course's position in the course table (`-1` for a song result) |

### Ambiguous numbers

The `net_id` list is part of the program, and an ee'mall download can replace it with a longer one; eamold's
`updates_work` folder holds the latest such lists. All of them are sorted, and each contains the one before, so a
position names the same song in every list only within the part they all share.

- GF11/DM10: the program's list (219 songs) and the latest download's are identical, so every position is known.
- GF10/DM9: the latest download (177 songs) adds codes 951 to 968 after the program's 159. Positions 0 to 158 are
  the same in every list and are named. **Positions 159 to 176 depend on which download a cabinet received.** They
  are not named, even though e-AmuseLink's own update data defines them, because a cabinet may hold an earlier
  download. Rankings and statistics group results by the stored number, so **a ranking for one of these numbers
  may mix results of different songs** from cabinets with different update histories; the pages mark these numbers
  as differing by cabinet. Naming them needs a way to tell a cabinet's `net_id` version, which e-AmuseLink does not
  record, and any such change needs a separate architectural review.

### Revisions

e-AmuseLink does not record which revision of a game a cabinet runs, so a number is named only where every
revision agrees. These were compared and found identical in every respect the catalog uses (music tables, titles,
`net_id` lists, courses):

- GF8 and DM7; GF8 and DM7 Power-Up; GF9 and DM8.
- GF10 JAA, JAB and the HDD disc's program; DM9 JAA, JAB and the HDD disc's program; GF10 and DM9.
- GF11 and DM10, each with its HDD disc's program; the HDD discs' song lists match their song files.

## Titles

Each generation stores titles in its own spelling: GF8 has `STAR NO KOIBITO` where GF9 has `sutaa no koibito`. Each
family therefore keeps its own titles, as its program stores them:

- GF8, DM7 and GF9, DM8 store whole titles.
- GF10, DM9, GF11 and DM10 store at most 15 characters of each title (in the music table and in the HDD songs'
  files). A shorter stored title is whole. A 15-character one is completed only when another generation's whole
  title begins with exactly those 15 characters (75 entries); otherwise it is kept as stored, marked as possibly
  cut short, and the pages show it with "…".
- Where the guitar and drum games of one generation disagree on a title, the generation's title is left out.
- A song a generation stores no usable title for takes the whole title of the nearest older generation. In this
  data that applies once: code 750 in GF10/DM9, whose two stored 15-character forms disagree.

The provenance of every title (which disc and table it came from, and how it was completed) is recorded in
[tools/catalog/provenance.tsv](../tools/catalog/provenance.tsv).

## Not known

- Titles of GF11/DM10 codes 951 to 968 (songs from the ee'mall download): their `netid` positions are known, but no
  source examined holds their titles, so they are shown as numbers.
- GF10/DM9 `netid` 159 to 176 (above).
- The full titles of the 48 possibly shortened entries. Some may be whole titles of exactly 15 characters.
- Artists, which the programs store only in images.
- Difficulty and play-style names for `seq` and `seq_mode`, and what each course level value means.
- Courses of GF8 and GF9: those games' results have no course column.

**Not yet verified in live play.** The meanings above come from the games' code and data, and the tests use
synthetic records. No result recorded from a real cabinet or emulator session has yet been checked against the
catalog for every family.

## Capture plan

Short, targeted captures that would settle what is left. Each needs only the stored result row, not a payload.

1. **Live check of the mappings:** on each of GF8, GF8 PUV, GF9, GF10 and GF11 (guitar or drums), play one known song
   and, on GF11, one course; check that the result row's number shows the song or course that was played.
2. **GF10/DM9 `netid` 159–176:** on a cabinet whose `net_id` version is known, play two of the download songs; this
   confirms the positions for that version but cannot make the numbers unambiguous for other cabinets.
3. **Difficulty labels:** play one song on each difficulty and play style the game offers and record the `seq` or
   `seq_mode` value stored.
4. **Titles and artists:** transcription from the games' title images during development (no image is shipped), or
   names supplied by the project owner, recorded with their source in the provenance file.

## Changing the catalog

The data is produced by the development tools in [tools/catalog](../tools/catalog/README.md) from the games'
program and HDD data; they are not part of e-AmuseLink and users never need them. Generation is deterministic: the
same inputs give the same `catalog.json`, byte for byte. A data-only change (new titles, newly resolved numbers)
increases `data_version` and needs no schema change; the next start replaces the catalog in every database. The
package tests check the data's consistency. Only a change to the tables themselves needs a new schema version.
