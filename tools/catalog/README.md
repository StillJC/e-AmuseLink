# Catalog development tools

These tools produce e-AmuseLink's built-in song catalog, [internal/catalog/catalog.json](../../internal/catalog/catalog.json).
They are for development only. e-AmuseLink never runs them, users never need them, and they need game media that
this repository does not contain and must never contain: no disc image, extracted game file, program, artwork, audio,
chart or other asset is committed, only the facts listed in the catalog and the hashes and offsets recorded here.
See [docs/CATALOG.md](../../docs/CATALOG.md) for what the catalog is and how e-AmuseLink uses it.

| File | What it is |
|---|---|
| `extract.py` | Reads one disc image and writes the facts the catalog needs as `<disc>.json` (kept outside the repository). |
| `assemble.py` | Builds `catalog.json`, `provenance.tsv` and `sources.json` from those files and eamold's `updates_work` lists. |
| `mips.py` | A minimal MIPS R3000 disassembler, used to read how the programs produce each stored value. |
| `provenance.tsv` | For every title: family, song code, whether it is complete, how it was obtained, and from which discs. |
| `sources.json` | Every disc used (MAME set, CHD SHA-1, GAME.DAT SHA-256) and where in each program the data was found; the `net_id` lists used, with SHA-256. |
| `test_tools.py` | Tests on synthetic images and extractions. |

## Requirements

Python 3.10 or later (standard library only), MAME's `chdman`, and the CHD disc images of the MAME sets listed in
`sources.json`: `gtrfrk8m`, `pcnfrk7m`, `gtrfrk9m`, `pcnfrk8m`, `gtfrk10m`, `pcnfrk9m`, `gtfrk11m` and `pcnfrk10m`.
The disc images must be the ones whose SHA-1 `sources.json` records.

## Regenerating the catalog

```
python extract.py --chdman PATH/chdman --chd PATH/gtfrk10m/d10jaa02.chd --out-dir EXTRACTIONS
    (once per disc in sources.json; each image is unpacked to a temporary folder, read and deleted)
python assemble.py --extractions EXTRACTIONS --updates ../../updates_work --version N \
    --out ../../internal/catalog/catalog.json --provenance provenance.tsv --sources sources.json
python -m unittest discover -s .
```

The output is deterministic: the same discs and lists give the same three files, byte for byte. With data version 1,
the extractions of the discs in `sources.json` reproduce the committed `catalog.json` exactly. A change of content
needs a higher `--version`, and the Go tests (`go test ./internal/catalog/`) must pass.

## Method

### Discs

Every revision MAME has was read: for each game the program disc (`GAME.DAT`) of each revision (JAA, JAB), the
Power-Up program discs of GF8/DM7, and the HDD song discs (holding `MIxxxx.BIN` song files and `HD_DATA.BIN`).
Drum-background discs (`c07jba02`, `c07jda02`, `c38jba02`, `d09jba02`, `d40jba02`) hold no program; they are listed in
`sources.json` for completeness. The program discs of a family are listed in `PROGRAMS` in `assemble.py`; a number is
mapped only where all of them agree.

### Where the data is

`GAME.DAT` holds the program's data files, listed in a file directory of (offset, size, type, hash) entries
(`file_directory` in `sources.json`). Within those files:

- **Music table:** fixed records of 92 bytes (80 in GF8/DM7 Power-Up) in ascending song-code order, the code stored
  twice (`music_table`: file offset, record size, code position). GF8/DM7 and GF9/DM8 store whole titles as strings
  after the table; GF10 to GF11 keep at most 15 characters of each in a 16-byte field at record offset `0x4c`.
- **`net_id` list** (GF10/DM9 and GF11/DM10): a version byte, a count, then that many song codes in ascending order.
  An ee'mall download replaces it with a longer list; eamold's `updates_work/Dxx/net_id.json` hold the latest.
- **Course table** (GF11/DM10): records of four song codes, six level values and two length-prefixed strings (the
  course name and a key). Courses are used only for GF11/DM10, whose results store `courseid`; tables found in other
  programs are recorded in `sources.json` but not used.
- **HDD songs:** each `MIxxxx.BIN` begins with the song code and holds 15 characters of the title at `0x4c`.

### What each stored number means

Found by reading the code that builds each request, with `mips.py`:

- GF8/DM7 and Power-Up `musicid`: the song code. Power-Up `musicnum`: the row in the Power-Up music table.
- GF9/DM8 `music_num`: the row in the music table, found by a binary search on the song code.
- GF10/DM9 and GF11/DM10 `netid`: the song's position in the `net_id` list held by the cabinet (GF11's binary search over
  the list and the stage-data writer that stores the result were both read).
- GF11/DM10 `courseid`: the course's position in the course table.

Positions beyond the part shared by the program's `net_id` list and the latest download's are recorded as ambiguous
(GF10/DM9 159 to 176) and never named.

### Titles

- A family's own whole title wins.
- A title shorter than 15 bytes (Shift-JIS) is whole.
- A 15-byte one is completed only by another family's whole title that starts with exactly those 15 bytes, if there
  is exactly one such title. Otherwise it is kept and marked as possibly cut short.
- Where a family's guitar and drum programs disagree, its own title is not used. The nearest older family's whole
  title is used instead if there is one; otherwise the song has no title, and its number is not mapped.

`provenance.tsv` records which rule gave each title and from which discs. Titles from sources other than the discs
(for example transcribed from title images, or supplied by the project owner) must be added there with their source
before they are used.
