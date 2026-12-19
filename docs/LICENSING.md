# Licensing

## e-AmuseLink

e-AmuseLink is licensed under the **GNU Affero General Public License, version 3 only** (SPDX `AGPL-3.0-only`). The full license text is in [LICENSE](../LICENSE). "Or any later version" is not offered.

## Original eamold code

e-AmuseLink is based on [eamold](https://github.com/987123879113/eamold) by 987123879113, released under The Unlicense, a public-domain dedication. Its text is kept unchanged in [LICENSES/Unlicense-eamold.txt](../LICENSES/Unlicense-eamold.txt), and eamold's complete history, from upstream commit `b8366f2` to `be8d773`, is part of this repository's history.

eamold's code as published upstream stays under The Unlicense: anyone may take it from the upstream repository, or from this repository's history at or before upstream `be8d773`, on those terms. e-AmuseLink's own changes and additions, and e-AmuseLink as a whole as distributed, are under AGPL-3.0-only. Source files are not given new license headers; the repository history shows which changes came from where.

## Third-party components

The Go modules linked into e-AmuseLink are listed with their licenses in [THIRD_PARTY_NOTICES.md](../THIRD_PARTY_NOTICES.md). All are under licenses that may be combined with AGPL-3.0 (MIT, BSD, Apache-2.0). A binary distribution must carry their license texts.

## Corresponding Source

AGPL-3.0 section 13 requires a modified version that users interact with over a network to offer those users its Corresponding Source. For e-AmuseLink the users interacting over the network include **the players and operators of every cabinet or emulator connected to the server**, not only the person running it.

The policy:

- The project's source is public at <https://github.com/StillJC/e-AmuseLink>. Every release names the exact source revision it was built from, and that revision is published before or with the release.
- `e-AmuseLink version` prints the source revision of the running executable, and says when it was built from source that differs from that revision.
- Every package is published with its corresponding source: `e-AmuseLink-<revision>-source.tar.gz`, the exact source tree it was built from (including uncommitted changes, for a build marked "modified", which the repository does not have), and `…-dependency-sources.tar`, the source of every Go module linked into it, checked against `go.sum`. `SOURCE.txt` in each package names both. See [PACKAGING.md](PACKAGING.md).
- The original game protocol has no way to show a source offer to players, so the offer is made where people do see e-AmuseLink: the README, release notes, and the management page's About page, which links to the source of the running version (the repository at its revision, for a build from a clean checkout). A future public website or community server must link to the source of the exact version it runs.
- Anyone who runs a **modified** e-AmuseLink for others must publish the source of their modified version the same way.
- Corresponding Source never includes anyone's private data: databases, configuration files, logs, card images, cabinet identities, credentials or keys. Nor does it include game software or game data, which this project does not distribute.

## Song and course catalog

The built-in catalog ([CATALOG.md](CATALOG.md)) lists song titles, course names and the numbers the games use for
them, as facts that identify the songs. It contains no game software, audio, charts, artwork or other game asset.

## Trademarks and affiliation

e-AmuseLink is an independent project, not affiliated with, endorsed by, or sponsored by Konami. Game, service and model names are used only to identify the games the server is compatible with.
