# Building and packaging

e-AmuseLink has one build configuration and one packaging process for every supported platform. There are no
separate development and release builds: a release, when one is authorized, distributes packages made exactly this
way, without rebuilding them.

```
go run ./tools/package -out ../e-AmuseLink-packages
```

Run it from the repository root, in PowerShell 5.1 or later, or any POSIX shell. `-out` must be a new or empty folder
outside the repository. `-targets windows/amd64,linux/amd64` limits the platforms. It needs Go and Git, and either the
modules in the local module cache or access to the Go module proxy. It never changes `go.mod`, `go.sum`, the Git index
or the module cache.

## What it makes

| File | Content |
|---|---|
| `e-AmuseLink-<id>-windows-x64.zip` | `e-AmuseLink/e-AmuseLink.exe` (with its icon) and the files below |
| `e-AmuseLink-<id>-linux-x64.tar.gz`, `…-linux-arm64.tar.gz` | `e-AmuseLink/e-amuselink` and the files below |
| `e-AmuseLink-<id>-source.tar.gz` | the exact source tree the packages were built from |
| `e-AmuseLink-<id>-dependency-sources.tar` | the source of every Go module linked into the packages, as a Go module proxy folder |
| `BUILD-INFO.txt` | revision, tree, toolchain, environment, flags, executable hashes, modules and their `go.sum` hashes |
| `SHA256SUMS` | SHA-256 of every other file, in `sha256sum -c` format |

Every package holds only these files besides the executable:
- `README.md`, the user guide (`README.dist.md`);
- `LICENSE` and `LICENSES/`, including `LICENSES/third-party/`: the license and notice files of each linked module,
  taken from its source, and those of the Go distribution;
- `THIRD_PARTY_NOTICES.md`;
- `docs/CATALOG.md`, `docs/LICENSING.md`, `docs/LAN.md`, `docs/REMOTE.md`, `docs/REMOTE_CLIENT.md`
  and `docs/config.arcadeduck.yml`;
- `SOURCE.txt`.

The built-in song catalog is part of the executable. The catalog development tools (`tools/catalog`) are not
packaged.

## Identity

`<id>` is the first 12 characters of the Git commit (`HEAD`), followed by `-modified` when the working tree's content
differs from that commit. The executable reports the same revision (`e-AmuseLink version`, the About page), with
`+modified` in that case. A modified build's source is the working tree's content: tracked files and untracked files
that are not ignored, as `git add -A` would record them. It is in the source archive, and is identified there by its
Git tree id; the repository does not have it. There is no version number until a public release is authorized.

## Build settings

The packager records the working tree as `git add -A` would, with the repository's own line-ending settings, so an
unchanged checkout (CRLF under `core.autocrlf` included) is the commit itself. It exports that tree with `git archive`
(line-ending conversion off, so files are exactly as stored) and builds from that export, never from the working
folder. Nothing outside the source tree can reach a package: no data folder, database, log, backup or local
configuration. Package contents come from a fixed list.

## Private data

Packaging stops, naming the files, when the source tree holds a file named like data that must never be distributed:
an e-AmuseLink data, backups or logs folder, a database or log, a `config.yml`, a key or credentials file, ArcadeDuck
magnetic cards (`magcards/`), memory card or NVRAM files, or game media, disc images and archives. This applies to
tracked files and to untracked files that Git does not ignore, which a "modified" build includes. Such a file is
never quietly left out: the source archive must be exactly the source the packages were built from. Remove the file,
or make Git ignore it.

The one exception is the repository's own `config.yml`, eamold's example configuration, recognized by its first line.
A configuration e-AmuseLink writes begins differently, and is refused.

This is a check of file names, so it has limits. It cannot find a secret inside an ordinarily named file, such as a
password pasted into a Go file or a document, or private data saved under an unexpected name. Review what is committed.

The output folder must be new or empty and outside the repository. A symbolic link, junction or other alias that
leads into the repository is refused too: the folder the path actually reaches is compared with the repository's
folders.

Each executable is built with:

- `go build -trimpath -buildvcs=false -ldflags "-s -w -X …/internal/app.Revision=<commit> -X …/internal/app.Modified=<true|false>"`;
- `CGO_ENABLED=0 GOAMD64=v1 GOARM64=v8.0 GOFLAGS=-mod=readonly GOWORK=off GOTOOLCHAIN=local`;
- a private, empty module cache, filled from the developer's module cache (or `GOPROXY`), with `GOSUMDB=off`.
  `go.sum` checks every module. What the builds read from that cache becomes the dependency-sources archive.

Archives are deterministic:
- entries are sorted;
- every timestamp is the commit's time;
- there are no owner names;
- permissions are fixed (0755 for executables and folders, 0644 for everything else);
- gzip headers carry no time or name.

## Reproducibility

Packaging the same source twice with the same Go toolchain gives byte-identical files, whichever shell runs the
command. This was checked on Windows from Git Bash and from PowerShell 5.1. Known limits:

- **Different Go toolchains** give different executables. `BUILD-INFO.txt` records the toolchain. Use the same Go
  version to reproduce a package. The distribution packages are built with Go 1.27.5; CI packages with the same
  version and runs the tests with it and with the oldest supported version, go.mod's (1.22.3), on Linux and Windows.
- **The packaging host's operating system** does not enter the executables (`-trimpath`, no cgo, fixed `GOAMD64` and
  `GOARM64`). Packaging the same source on Linux has not been checked yet.
- **A modified working tree** is reproducible from the source archive's tree, not from a commit.
- **Compression** of the archives uses Go's `compress/flate` and `compress/gzip`, which can change between Go releases.
  The executables inside can still be compared.

## Corresponding source

The source archive and the dependency-sources archive together are the corresponding source of the packages. To build
from them without any download, unpack both, then, in the source folder:

```
GOPROXY=file:///path/to/dependency-sources GOSUMDB=off GOFLAGS=-mod=readonly go build -trimpath .
```

In PowerShell, set `$env:GOPROXY = 'file:///C:/path/to/dependency-sources'` and `$env:GOSUMDB = 'off'` first. To
reproduce the packages themselves, commit that source to a Git repository and run the packager there.

## Supported platforms

| Package | Status |
|---|---|
| Windows x64 | packaged and runtime-tested on Windows |
| Linux x64 | packaged and runtime-tested on Linux (WSL 2) |
| Linux ARM64 | packaged (cross-compiled); runtime-tested only where an ARM64 Linux system is available |
| macOS | not packaged until it can be tested on macOS |

## Continuous integration

GitHub Actions runs `go vet` and `go test` on Linux and Windows, then the packaging command, and keeps the packages as
workflow artifacts. It never publishes, tags, pushes or deploys.
