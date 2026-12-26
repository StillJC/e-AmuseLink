# e-AmuseLink

A self-hosted e-AMUSEMENT server for first-generation GuitarFreaks and DrumMania games, for use with original
hardware or an emulator such as ArcadeDuck, on this computer or on a local network you trust. No accounts, passwords
or certificates are needed. It must not be offered to the Internet. Original hardware has not been tested yet.

This package is a portable build, identified by its source revision (see `SOURCE.txt`). e-AmuseLink has no version
number yet. Nothing needs installing: no Go, SQLite, Python, database tools or game files.

## Quick start

1. Unpack the folder anywhere you can write to (paths with spaces or non-English letters are fine).
2. Start `e-AmuseLink.exe` (Windows) or `./e-amuselink` (Linux).
3. On first start it makes a `data` folder beside the program, and opens the management page in your browser. The page
   is at `http://127.0.0.1:8081` whenever e-AmuseLink runs. Keep the window open while you play; close it with Ctrl+C, or with Shut down on
   the management page.

```
e-AmuseLink/
  e-AmuseLink.exe (or e-amuselink)
  data/              made on first start
    config.yml       settings
    server.db        players and scores
    backups/
    logs/
```

## Connecting ArcadeDuck

The default settings suit ArcadeDuck's emulated System 573 network unit: e-AmuseLink's game service listens on
`127.0.0.1:8080` and tells the game to reach it at `192.168.50.1`, the address ArcadeDuck's virtual network uses.
In ArcadeDuck, set `[ArcadeSystem573] NetworkUnitServer = 127.0.0.1:8080` (`docs/config.arcadeduck.yml` shows the
matching e-AmuseLink settings with notes). Start e-AmuseLink first, then the game.

## Cabinets and emulators on your network

On the Configuration page, choose this computer's local network address, save, and restart the game service from the
Overview. Original cabinets need port 80 and a DNS entry on your network. Read `docs/LAN.md` first; it also says what has
and has not been tested. The protocol has no protection: use a network you trust, and never forward the port from the
Internet.

## Supported games

e-AmuseLink has been tested with these Japanese releases, run in ArcadeDuck:

| Game | Versions tested | Cards |
|---|---|---|
| GuitarFreaks 8th Mix / DrumMania 7th Mix (C08 / C07, spec A) | the original Japanese release of each | none: these releases do not read cards |
| GuitarFreaks 8th Mix / DrumMania 7th Mix Power-Up Version (C08 / C07, spec B) | the Japanese release of each | yes |
| GuitarFreaks 9th Mix / DrumMania 8th Mix (C39 / C38) | the Japanese release of each | yes |
| GuitarFreaks 10th Mix / DrumMania 9th Mix (D10 / D09) | GuitarFreaks: Japanese revisions A and B; DrumMania: two Japanese releases | yes |
| GuitarFreaks 11th Mix / DrumMania 10th Mix (D39 / D40) | the Japanese release of each | yes |

Other revisions and the Asian versions have not been tested, and neither has every optional service (ee'mall, for
example) or linked guitar-and-drum play.

The guitar and drum games of a generation share tables but never their records: e-AmuseLink keeps a separate profile,
scores and settings for each card number in each game. Whether a physical card works in another game is decided by
the game itself, when it reads the card, before it contacts any server. e-AmuseLink cannot make a game accept a card
it rejects. GuitarFreaks 11th Mix and DrumMania 10th Mix, for example, have each been seen to reject a card the other
wrote. Nor does e-AmuseLink carry a profile from one generation into another: each game starts its own.

## Addresses and ports

- **Game service:** `server.host` and `server.port` in `config.yml`, or the Configuration page. The default is
  `127.0.0.1:8080`. The host may be any IPv4 loopback address, 127.0.0.1 to 127.255.255.254 (Windows and Linux
  answer on all of them), or this computer's private address on your local network, which then serves both (see
  `docs/LAN.md`). Public addresses and `0.0.0.0` are refused: the original protocol is not safe there.
- **Management page:** `management.port` (default 8081), always on 127.0.0.1. Each port must be free.
- **Remote connections (optional, off by default):** the `remote` section, for client programs on other computers
  holding a credential this server issued, over TLS. See `docs/REMOTE.md`; client implementers see
  `docs/REMOTE_CLIENT.md`.

## The management page

A page in your browser on this computer: overview, games, players, rankings, statistics, configuration, database
backups and restore, active and earlier cabinets, logs, and About. It opens without signing in: anyone using this
computer can manage the server, and other computers cannot reach the page. `--no-browser` prints its address without
opening a browser.

With remote connections enabled, or `sign_in: true` in the `management` section of `config.yml`, it asks for the
one-time link printed when e-AmuseLink starts (it works once, within five minutes; the sign-in page can print a new
one). After such a change to `config.yml`, shut e-AmuseLink down and start it again; restarting only the game service is
refused. Sign out when others use this computer: browsers share a site's cookies across its ports.

## Without the management page

`--headless` runs the game service alone: no page, no browser, and an exit if the game service cannot start, for
scripts and service managers.

```
e-AmuseLink [--data FOLDER] [--create-database] [--no-browser | --headless]   run until Ctrl+C
e-AmuseLink backup  [--data FOLDER]             write a verified backup into FOLDER/backups
e-AmuseLink check   [--data FOLDER]             full integrity check and schema identification
e-AmuseLink restore [--data FOLDER] BACKUP.db   replace the database with a backup
e-AmuseLink remote list [--data FOLDER]         list remote client credentials
e-AmuseLink remote authorize [--data FOLDER] [--days N] --out FILE NAME
                                                issue a remote client credential into FILE
e-AmuseLink remote revoke [--data FOLDER] ID    revoke a remote client credential
e-AmuseLink version                             the source revision this program was built from
```

`--data` uses another data folder (for example an eamold folder holding `config.yml` and `server.db`). Without it,
the `data` folder beside the program is used, wherever e-AmuseLink is started from. One e-AmuseLink at a time can use
a data folder.

## Upgrading

Stop e-AmuseLink, replace the program files with the new package's (keep `data`), and start it. Settings, players,
scores, logs and backups stay. If the new program uses a newer database schema, it first writes a verified backup into
`data/backups` (`server-<time>-before-v<N>.db`) and then updates the database in one step; if anything fails, the
database is left as it was. The song catalog inside the database is refreshed automatically; this never changes
players or scores.

A database from a **newer** e-AmuseLink, or one it does not recognize, is never changed, recreated or overwritten:
e-AmuseLink refuses to start and says why.

## Backups and going back to an older program

- Back up from the Database page, or with `e-AmuseLink backup` while e-AmuseLink is stopped. Backups are checked
  before they are kept. Copy `data/backups` elsewhere for safe keeping; e-AmuseLink never deletes backups.
- Restore from the Database page, or with `e-AmuseLink restore BACKUP.db` while it is stopped. The replaced database is
  kept in `backups/replaced-<time>/`. A backup of an older schema is updated on the next start; a backup from a newer
  e-AmuseLink is refused.
- **Downgrading:** an older e-AmuseLink cannot open a database a newer one has updated. Stop e-AmuseLink, put the older
  program back, and restore the backup the newer program made before updating (`…-before-v<N>.db`) with the older
  program. What was recorded since that backup is not in it; the database it replaces is kept in
  `backups/replaced-<time>/`, and the newer program can use it again. The older program refuses to open or restore a
  database from the newer one, and leaves it unchanged. Database schema versions so far: 1 and 2 (earlier test
  builds), 3 (song catalog), 4 (GF11/DM10 card registration; this build). Older programs also refuse a `config.yml`
  with a `remote` section, a `lan_services_host`, `sign_in` or `cabinet_inactive_after` line, or a local network address
  as `server.host`: remove them (or comment them out) and set the host to `127.0.0.1` before going back.

Do not open the database with other programs while e-AmuseLink runs or during a restore.

## Song and course catalog

Songs and courses are named from a catalog built into the program, from the games' own data (710 titles in the
games' own spellings, 15 GF11/DM10 courses); the game's number is shown beside each name, and a number the catalog
does not know is shown alone. No game media or download is needed. See `docs/CATALOG.md` for coverage and limits.

## Known limitations

- Original cabinets have not been tested, and ArcadeDuck connects to an e-AmuseLink on its own computer only. See
  `docs/LAN.md`.
- By default, this computer only. Remote connections, when enabled, are for client programs holding a credential (not for
  original cabinets) and have been tested on loopback only with synthetic clients; ArcadeDuck has no remote mode yet.
  The management page is never remote. Public hosting, user accounts, moderation and score validation are not part of
  this build.
- GF10/DM9 song numbers 159 to 176 mean different songs on cabinets with different ee'mall updates, so they are not
  named, and a ranking for one of them may mix different songs.
- Some GF10–GF11 titles are known only shortened (shown with "…"); GF11/DM10 ee'mall songs have no titles; artists and
  difficulty names are not known. The names have not yet been checked against live play on every game.
- macOS packages are not provided yet.

## Privacy

The data folder holds card numbers, PINs and player names. On Windows, a data folder e-AmuseLink makes is readable
only by you, SYSTEM and administrators; on Linux, by you only. Request contents are never logged. Do not share the
data folder, logs or backups. With remote connections enabled, `data/remote` holds the server's private keys: back it
up separately and privately (database backups do not include it). A client credential file holds that client's key:
deliver it privately and do not keep copies.

## License, source and credits

e-AmuseLink is licensed under the GNU Affero General Public License, version 3 only (`LICENSE`). Its source is at
<https://github.com/StillJC/e-AmuseLink>; `SOURCE.txt` names the exact revision this package was built from, and the
source archive distributed with it (`e-AmuseLink-<revision>-source.tar.gz`, with the Go modules it links in
`…-dependency-sources.tar`) is that exact source. If you run a modified e-AmuseLink that others connect to, you must
offer them its source; see `docs/LICENSING.md`.

e-AmuseLink is based on [eamold](https://github.com/987123879113/eamold) by 987123879113, released under The Unlicense
(`LICENSES/Unlicense-eamold.txt`). Third-party components and their licenses are listed in `THIRD_PARTY_NOTICES.md`.

Community: the ArcadeDuck Discord, <https://discord.gg/e3ADpmY54f>.

e-AmuseLink is not affiliated with or endorsed by Konami.
