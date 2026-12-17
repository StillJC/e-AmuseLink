# e-AmuseLink

A self-hosted e-AMUSEMENT server for first-generation GuitarFreaks and DrumMania games, for use with original
hardware or an emulator such as ArcadeDuck. This is a test build, not a release.

## Running

Start `e-AmuseLink.exe` (Windows) or `e-amuselink` (Linux, macOS). On first start it makes a `data` folder beside the
program holding its settings (`config.yml`), the database of players and scores (`server.db`), backups and logs.
The default settings suit ArcadeDuck: the server listens on `127.0.0.1:8080`, on this computer only. Stop it with
Ctrl+C.

```
e-AmuseLink [--data FOLDER] [--create-database]   run the game service until Ctrl+C
e-AmuseLink backup  [--data FOLDER]               write a verified backup into FOLDER/backups
e-AmuseLink check   [--data FOLDER]               full integrity check and schema identification
e-AmuseLink restore [--data FOLDER] BACKUP.db     replace the database with a backup
e-AmuseLink version
```

Nothing else needs installing: no Go, SQLite or database tools.

## Updating

Stop e-AmuseLink, replace the program, and start it again with the same `data` folder. The database is updated by
e-AmuseLink itself when needed, after it writes a verified backup into `data/backups`. A database it does not
recognize, or one from a newer e-AmuseLink, is left unchanged and the program says why.

Do not change the database with other tools, and do not open it with other programs while e-AmuseLink runs or
during `restore`.

## Moving from eamold

Start e-AmuseLink with `--data` pointing at the folder holding eamold's `config.yml` and `server.db`. Database
migration tools such as Atlas are not needed and should not be used on it.

## Privacy

The data folder holds card numbers, PINs and player names. On Windows, a data folder e-AmuseLink makes is readable
only by you, SYSTEM and administrators; e-AmuseLink warns when an existing data folder is readable by others.
Request contents are never logged.

## License and source

e-AmuseLink is licensed under the GNU Affero General Public License v3.0 only; see `LICENSE`. The source of this
build is the revision in `SOURCE-REVISION.txt` at <https://github.com/StillJC/e-AmuseLink>. If you run a modified
e-AmuseLink that others connect to, you must offer them its source; see `docs/LICENSING.md` in the source.
Third-party components and their licenses are listed in `THIRD_PARTY_NOTICES.md`; e-AmuseLink is based on eamold,
released under The Unlicense (`LICENSES/Unlicense-eamold.txt`).

e-AmuseLink is not affiliated with or endorsed by Konami.
