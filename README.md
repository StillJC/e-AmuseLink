<p align="center">
  <img alt="e-AmuseLink" src="e-AmuseLink_logo.png" width="360">
</p>

<p align="center">
  <a href="https://discord.gg/e3ADpmY54f">
    <img alt="Discord" src="https://img.shields.io/discord/1524596045097599099?style=for-the-badge&logo=discord&label=Discord">
  </a>
</p>

**e-AmuseLink** is an open-source, self-hosted network service implementation for first-generation Konami e-AMUSEMENT arcade games. Intended for both original arcade hardware and emulation environments, the project aims to restore and preserve original network functionality independently of Konami's discontinued network services.

e-AmuseLink is licensed under the GNU Affero General Public License v3.0 only (SPDX: `AGPL-3.0-only`).

This license ensures that distributed modifications and modified versions operated as network services remain available in source form under the applicable license requirements. See [docs/LICENSING.md](docs/LICENSING.md).

The project acknowledges the original [eamold](https://github.com/987123879113/eamold) project, released under The Unlicense.

e-AmuseLink is an independent arcade preservation project and is not affiliated with, endorsed by, or sponsored by Konami. No proprietary game software or copyrighted game assets are included.

## Status

Early development. The server runs the eamold game services for GuitarFreaks 8th–11th Mix and DrumMania 7th–10th Mix, with a management page in your browser. Unpack it, run it, and the page opens: there are no accounts, passwords or certificates. By default it serves emulators on this computer; choose this computer's local network address to serve cabinets and emulators on a trusted local network too ([docs/LAN.md](docs/LAN.md); not yet tested with original cabinets). The original game protocol has no usable protection and must never be exposed to the Internet; for that, other computers' client programs can connect over TLS with a credential issued by the server; see [docs/REMOTE.md](docs/REMOTE.md) and, for client implementers, [docs/REMOTE_CLIENT.md](docs/REMOTE_CLIENT.md). The management page is never offered to the network.

## Running

```
e-AmuseLink [--data FOLDER] [--create-database]   run the game service and the management page, and open it
            [--no-browser]                        the same, but only print the management page's address
            [--headless]                          run the game service only, as before the management page
e-AmuseLink backup  [--data FOLDER]               write a verified backup into FOLDER/backups
e-AmuseLink check   [--data FOLDER]               full integrity check and schema identification
e-AmuseLink restore [--data FOLDER] BACKUP.db     replace the database with a backup
e-AmuseLink remote list [--data FOLDER]           list remote client credentials
e-AmuseLink remote authorize [--data FOLDER] [--days N] --out FILE NAME
                                                  issue a remote client credential into FILE
e-AmuseLink remote revoke [--data FOLDER] ID      revoke a remote client credential
e-AmuseLink version
```

The Windows executable is `e-AmuseLink.exe`; on Linux it is `e-amuselink`. Packages are portable: unpack and run; [README.dist.md](README.dist.md), included in each package as its README, is the user guide (quick start, ArcadeDuck, upgrading, backup and restore, downgrading). Running it with no command starts the game service on `127.0.0.1:8080` and the management page on `http://127.0.0.1:8081`, and opens that page in your default browser; Ctrl+C, or Shut down on the page, ends both.

**Scripts and services:** run with `--headless` to keep the behaviour of earlier versions: no management page, no browser, and an exit if the game service cannot start. Without it, e-AmuseLink now also binds the management port, opens a browser, and keeps running when the game service fails to start, so that the page can show why.

On first run e-AmuseLink makes a `data` folder beside the executable with:

- `config.yml`: settings. The defaults suit the ArcadeDuck emulator: the game service listens on `127.0.0.1:8080` and tells games to use `192.168.50.1`, the address ArcadeDuck's emulated network unit reaches it at. The game service may instead listen on another IPv4 loopback address, 127.0.0.1 to 127.255.255.254 (set on the Configuration page or as `server.host`); Windows and Linux answer on all of them, macOS only on 127.0.0.1 unless more are added. Set to this computer's private address on the local network, it serves that network and `127.0.0.1` both; see [docs/LAN.md](docs/LAN.md). Public addresses, `0.0.0.0`, IPv6 and names are refused.
- `server.db`: the SQLite database of profiles and scores.
- `backups/`: backups made on request and before any change to the database's schema.
- `logs/`: rotating logs, at most 24 MiB. Request contents, card numbers, PINs and names are never logged: requests are logged by their game model and call names, and failures by their kind.

`--data` selects another folder. One e-AmuseLink at a time can use a data folder, and one at a time can use a database file, however it is reached (another data folder, a link). e-AmuseLink cannot stop other programs from opening the database: do not open it with other SQLite tools while e-AmuseLink runs or during `restore`.

On Windows, a data folder e-AmuseLink makes is readable only by you, SYSTEM and administrators. It does not change the access of a folder that already exists, but warns in the log when others can read it. On Linux and macOS its files are made readable by you only.

`restore` keeps the replaced database in `backups/replaced-<time>/`. If a restore is interrupted, by a crash or power loss, e-AmuseLink will not start, and will not create a new database, until the files in that folder are moved back or a backup is restored; the folder holds a note saying so.

### The management page

The page shows the game service's state, address, uptime and request counts, and has **Start**, **Stop** and **Restart** for the game service; stopping it leaves the page running. **Shut down** (with a confirmation) stops the game service and then e-AmuseLink. If requests are still in progress ten seconds after a stop, the game service accepts no new ones and keeps the database open for them; the page says so, and **Stop** can be used again to wait for them once more.

- **Configuration:** the game service's address (this computer only, or one of its local network addresses) and port, the management page's port and, under Advanced, the addresses games are told to use, the keepalive and ee'mall addresses. Saving changes only those values in `config.yml`, keeping its comments and layout, and refuses to save over a file changed by something else since the page was loaded. Game settings take effect when the game service is next started; the management port when e-AmuseLink is next started.
- **Database:** integrity check (with the game service stopped), backups on request, and restore of a backup from the `backups` folder, which needs the game service stopped (the page never stops it for you) and a confirmation for that exact file. There are no uploads, downloads, SQL, deletion or reset.
- **Cabinets:** the cabinets and emulators that sent requests since e-AmuseLink started, by game generation, updated every three seconds: game, model and revision, shortened PCBID, whether it is on this computer, on the local network (and its address there) or came through a remote client (and which), when it was first and last seen, and its request counts. A cabinet is **active** while its last request is less than seven minutes old, and **inactive** after that until it sends another; when the game service is stopped, every cabinet is inactive, and after a start each is active again from its next request. Cabinets of a remote client whose credential is revoked or expired are inactive at once. This is not a list of connections: the original protocol has none, so a cabinet that was switched off stays active until that time has passed. GuitarFreaks 11th Mix and DrumMania 10th Mix send a request at least every three minutes, in attract mode too; the other games' intervals have not been measured. To use another time, set `management.cabinet_inactive_after` in `config.yml`, in seconds from 60 to 86400 (it is used when e-AmuseLink next starts, and programs older than this setting do not start while it is in the file). Nothing here is saved, and at most 256 cabinets are remembered, 64 from this computer, any one local network address or any one remote client.
- **Remote:** when remote connections are enabled, the listener's state and refusal counts, and the client credentials with their activity since start; issue a credential (downloaded by the browser, never kept by the server) or revoke one. See [docs/REMOTE.md](docs/REMOTE.md).
- **Logs:** the latest 500 log lines, with a filter. **About:** version, license, source, credits and links.
- **Games, Players, Rankings and Statistics:** read-only views of what the game services stored, one game at a time: each game's profiles and result counts; player profiles with their latest recorded results, personal bests and puzzle or EX progress; rankings for one chart (best result per card player, or every result); and counts and distributions. They work whether or not the game service runs, and never change the database. Counts are stored records, not play sessions. The games send no times, so e-AmuseLink records when it stores each result and when a game made or last changed a profile, and shows recent activity from those; results stored before database schema version 2 have no time and are never given one. Songs and courses are named from a catalog built into e-AmuseLink (see [docs/CATALOG.md](docs/CATALOG.md)), with the game's own number beside the name; a number the catalog does not know is shown alone. No game media or download is needed for this. Difficulty names are not known, so charts are shown by the game's own numbers. Card numbers are shortened, and links to players stop working when e-AmuseLink restarts or the database is replaced. The Overview shows a summary.

**Opening it.** When it starts, e-AmuseLink prints the page's address, `http://127.0.0.1:8081`, and opens it in your browser. There is nothing to sign in to, and the address stays the same: open it again any time while e-AmuseLink runs.

**Security and its limits.** The management page listens on 127.0.0.1 only and is never offered to other machines, whatever address the game service has; its port must be free, or e-AmuseLink does not start. **Anyone using this computer, and any program on it, can manage the server.** Web pages of other sites cannot: requests must be addressed to `127.0.0.1:port` (`localhost` is sent there), changes must come from the page itself and carry its form token, and what a browser loads on behalf of another site is refused. The page uses plain HTTP on this computer.

**Sign-in, for remote deployments.** With remote connections enabled, the page needs signing in to: e-AmuseLink prints a one-time access link instead of the plain address and opens it in your browser. The link signs in one browser once, within five minutes; the sign-in page can print a new one on the console. `management.sign_in: true` in `config.yml` turns this on for any installation, such as a computer other people have accounts on, and `false` turns it off (programs older than this setting do not start while it is in the file). Whether the page asks is decided when e-AmuseLink starts: after a change to `remote.enabled` or `management.sign_in` that changes it, the game service cannot be started or restarted until e-AmuseLink itself is shut down and started again. A game service that is running keeps running, with its old settings, and the Overview says what to do. It does not protect against programs run by your own account, which can read the console and the data folder. Browsers send a site's cookies to every port of the same host, so another web server on 127.0.0.1, run by anyone using this computer, would receive the session cookie when your browser visits it; sign out when you are done. Sessions end on sign-out, after two hours unused (an open Overview or Cabinets page counts as use), after twelve hours, and when e-AmuseLink exits. HTTPS by itself would not change this, since cookies are not kept apart by port.

### Known limitations

- **Original cabinets** have not been tested. The local network listener was tested with synthetic requests between two systems, not with a cabinet; what a cabinet's network should need (a DNS entry, port 80) is in [docs/LAN.md](docs/LAN.md). ArcadeDuck connects to its own computer only, so an ArcadeDuck on another computer cannot use it directly yet.
- **Remote connections** are for client programs holding a credential, not for original cabinets, and have been tested on loopback only (Windows, Linux) with synthetic clients; ArcadeDuck has no remote mode yet. A credential does not prove scores genuine, and there are no user accounts or moderation: this is not a public hosting setup. See [docs/REMOTE.md](docs/REMOTE.md).

- **GF10/DM9 song numbers 159 to 176.** These `netid` values mean different songs on cabinets that received different ee'mall updates, so e-AmuseLink does not name them, and a ranking for one of them may mix results of different songs. See [docs/CATALOG.md](docs/CATALOG.md).
- **Names and difficulty.** Song and course names come from the games' own data and have not yet been checked against live play on every game; some GF10–GF11 titles are only known shortened, and difficulty names are not known (see [docs/CATALOG.md](docs/CATALOG.md)).

### Moving from eamold

An eamold folder holding `config.yml` and `server.db` can be used directly with `--data`. e-AmuseLink recognizes the database schema of current eamold and of eamold's June 2024 releases, backs the database up, and then brings it to the current schema version (adding the one table the 2024 releases lack, and the time columns of schema version 2). A database from an earlier e-AmuseLink is brought up to date the same way, after a backup. Every existing record is kept. A database it does not recognize is left untouched and e-AmuseLink explains why. `server.logging` is no longer used: request and response payloads are never written to disk.

Settings eamold accepted that e-AmuseLink refuses: listening on anything other than IPv4 loopback or a private IPv4 address of this computer, and databases outside the data folder or in memory. An eamold `config.yml` has no `management` section; e-AmuseLink then uses `127.0.0.1:8081`. Earlier e-AmuseLink versions refuse a `config.yml` that has one.

## Building

Requires Go 1.22 or later. No C compiler is needed.

Portable packages (Windows x64 ZIP, Linux x64 and ARM64 tar.gz), their corresponding source and SHA-256 checksums are
made by one command, the same on every system, from the repository root, into a folder outside the repository:

```
go run ./tools/package -out ../e-AmuseLink-packages
```

See [docs/PACKAGING.md](docs/PACKAGING.md). For development, `go build .` builds the program alone; it reports the
revision of the checkout it was built in, with `+modified` when the checkout had changes.

The Windows icon comes from `rsrc_windows_amd64.syso`, generated from `e-AmuseLink_icon.ico` with `go generate`. The SQL in `services/*/db` is generated from the schema and query files by [sqlc](https://sqlc.dev/); the generated code is committed, so building needs only Go.

GitHub Actions tests every push and pull request, makes the packages with the same command, and keeps them as workflow artifacts. It publishes nothing: there are no automatic releases, tags or deployments.

## Credits

e-AmuseLink is based on [eamold](https://github.com/987123879113/eamold) by 987123879113, whose full history is kept in this repository. The original eamold README, with its protocol and design notes, is in [docs/eamold-README.md](docs/eamold-README.md); its Unlicense text is in [LICENSES/Unlicense-eamold.txt](LICENSES/Unlicense-eamold.txt). Third-party components are listed in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).

## Community

Join the ArcadeDuck Discord: [https://discord.gg/e3ADpmY54f](https://discord.gg/e3ADpmY54f)
