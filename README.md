<p align="center">
  <img alt="e-AmuseLink" src="e-AmuseLink_logo.png" width="360">
</p>

<p align="center">
  <a href="https://discord.gg/e3ADpmY54f">
    <img alt="Discord" src="https://img.shields.io/discord/1524596045097599099?style=for-the-badge&logo=discord&label=Discord">
  </a>
</p>

**e-AmuseLink** is an open-source, self-hosted network service implementation for first-generation Konami e-AMUSEMENT arcade games. Designed for both original arcade hardware and emulation environments, the project aims to restore and preserve original network functionality independently of Konami's discontinued network services.

e-AmuseLink is licensed under the GNU Affero General Public License v3.0 only (SPDX: `AGPL-3.0-only`).

This license ensures that distributed modifications and modified versions operated as network services remain available in source form under the applicable license requirements. See [docs/LICENSING.md](docs/LICENSING.md).

The project acknowledges the original [eamold](https://github.com/987123879113/eamold) project, released under The Unlicense.

e-AmuseLink is an independent arcade preservation project and is not affiliated with, endorsed by, or sponsored by Konami. No proprietary game software or copyrighted game assets are included.

## Status

Early development. The server runs the eamold game services for GuitarFreaks 8th–11th Mix and DrumMania 7th–10th Mix on this computer only. There is no management interface yet, and the original game protocol is not safe to offer on a network, so e-AmuseLink accepts connections from this computer only.

## Running

```
e-AmuseLink [--data FOLDER] [--create-database]   run the game service until Ctrl+C
e-AmuseLink backup  [--data FOLDER]               write a verified backup into FOLDER/backups
e-AmuseLink check   [--data FOLDER]               full integrity check and schema identification
e-AmuseLink restore [--data FOLDER] BACKUP.db     replace the database with a backup
e-AmuseLink version
```

The Windows executable is `e-AmuseLink.exe`; on Linux it is `e-amuselink`.

On first run e-AmuseLink makes a `data` folder beside the executable with:

- `config.yml`: settings. The defaults suit the ArcadeDuck emulator: the game service listens on `127.0.0.1:8080` and tells games to use `192.168.50.1`, the address ArcadeDuck's emulated network unit reaches it at.
- `server.db`: the SQLite database of profiles and scores.
- `backups/`: backups made on request and before any change to the database's schema.
- `logs/`: rotating logs, at most 24 MiB. Request contents, card numbers, PINs and names are never logged: requests are logged by their game model and call names, and failures by their kind.

`--data` selects another folder. One e-AmuseLink at a time can use a data folder, and one at a time can use a database file, however it is reached (another data folder, a link). e-AmuseLink cannot stop other programs from opening the database: do not open it with other SQLite tools while e-AmuseLink runs or during `restore`.

On Windows, a data folder e-AmuseLink makes is readable only by you, SYSTEM and administrators. It does not change the access of a folder that already exists, but warns in the log when others can read it. On Linux and macOS its files are made readable by you only.

`restore` keeps the replaced database in `backups/replaced-<time>/`. If a restore is interrupted, by a crash or power loss, e-AmuseLink will not start, and will not create a new database, until the files in that folder are moved back or a backup is restored; the folder holds a note saying so.

### Moving from eamold

An eamold folder holding `config.yml` and `server.db` can be used directly with `--data`. e-AmuseLink recognizes the database schema of current eamold and of eamold's June 2024 releases, backs the database up, and then records a schema version in it (adding the one table the 2024 releases lack). A database it does not recognize is left untouched and e-AmuseLink explains why. `server.logging` is no longer used: request and response payloads are never written to disk.

Settings eamold accepted that e-AmuseLink refuses: listening on anything other than IPv4 loopback, and databases outside the data folder or in memory.

## Building

Requires Go 1.22 or later. No C compiler is needed.

```
go build -o e-AmuseLink.exe .
```

The Windows icon comes from `rsrc_windows_amd64.syso`, generated from `e-AmuseLink_icon.ico` with `go generate`. The SQL in `services/*/db` is generated from the schema and query files by [sqlc](https://sqlc.dev/); the generated code is committed, so building needs only Go.

GitHub Actions tests and builds every push and pull request and keeps the builds as workflow artifacts. It publishes nothing: there are no automatic releases.

## Credits

e-AmuseLink is based on [eamold](https://github.com/987123879113/eamold) by 987123879113, whose full history is kept in this repository. The original eamold README, with its protocol and design notes, is in [docs/eamold-README.md](docs/eamold-README.md); its Unlicense text is in [LICENSES/Unlicense-eamold.txt](LICENSES/Unlicense-eamold.txt). Third-party components are listed in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).

## Community

Join the ArcadeDuck Discord: [https://discord.gg/e3ADpmY54f](https://discord.gg/e3ADpmY54f)
