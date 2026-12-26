// Command package builds e-AmuseLink's portable packages, their corresponding source, and checksums. It is the one
// build and packaging process for every supported platform; see docs/PACKAGING.md.
//
//	go run ./tools/package -out ../e-AmuseLink-packages
//
// It builds from an exported copy of the source (the committed revision, or the working tree's content when it has
// changes, which is then named "-modified"), never from the working folder itself, so that nothing but the source
// reaches a package: no data folder, database, log, backup, configuration or other local file. It refuses to package
// source that holds a file named like private data (see refusedNames). The output is deterministic: the same source
// and Go toolchain give byte-identical files.
package main

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	module     = "github.com/StillJC/e-AmuseLink"
	repository = "https://github.com/StillJC/e-AmuseLink"
	product    = "e-AmuseLink"
)

// target is one supported platform.
type target struct {
	goos, goarch string
	name         string // in file names
	binary       string
	zip          bool
}

var targets = []target{
	{"windows", "amd64", "windows-x64", "e-AmuseLink.exe", true},
	{"linux", "amd64", "linux-x64", "e-amuselink", false},
	{"linux", "arm64", "linux-arm64", "e-amuselink", false},
}

// packaged lists what a package holds besides the executable: source paths and their names in the package. Nothing
// else can be added.
var packaged = []struct{ from, to string }{
	{"README.dist.md", "README.md"},
	{"LICENSE", "LICENSE"},
	{"THIRD_PARTY_NOTICES.md", "THIRD_PARTY_NOTICES.md"},
	{"docs/CATALOG.md", "docs/CATALOG.md"},
	{"docs/LICENSING.md", "docs/LICENSING.md"},
	{"docs/LAN.md", "docs/LAN.md"},
	{"docs/REMOTE.md", "docs/REMOTE.md"},
	{"docs/REMOTE_CLIENT.md", "docs/REMOTE_CLIENT.md"},
	{"config.arcadeduck.yml", "docs/config.arcadeduck.yml"},
}

// refusedNames are the names of files that must never be distributed: neither in a package nor in the corresponding
// source. The packager refuses to package source that holds one, rather than leave it out of the source archive: the
// archive must be exactly the source the programs were built from. This is a check of names only. It cannot tell
// whether an ordinarily named file contains a secret.
var refusedNames = []struct {
	pattern *regexp.Regexp
	what    string
}{
	{regexp.MustCompile(`(?i)(^|/)(data|backups|logs)(/|$)`), "an e-AmuseLink data, backups or logs folder"},
	{regexp.MustCompile(`(?i)\.(db|db-journal|db-wal|db-shm|sqlite|sqlite3|sqlitedb)$`), "a database"},
	{regexp.MustCompile(`(?i)\.log$`), "a log"},
	{regexp.MustCompile(`(?i)(^|/)config\.yml$`), "an e-AmuseLink configuration"},
	{regexp.MustCompile(`(?i)\.(pem|key|p12|pfx|jks|keystore|kdbx)$|(^|/)\.env(\.|$)|(^|/)(\.netrc|_netrc|\.git-credentials)$|(^|/)id_(rsa|dsa|ecdsa|ed25519)(\.|$)`),
		"a key or credentials file"},
	{regexp.MustCompile(`(?i)(^|/)clients\.json($|\.)`), "a remote clients list"},
	{regexp.MustCompile(`(?i)(^|/)magcards(/|$)|\.(mcd|mcr|mc|srm|nv|nvram)$`), "a card, memory card or NVRAM file"},
	{regexp.MustCompile(`(?i)\.(chd|iso|cue|bin|img|ccd|mdf|mds|nrg|wav|mp3|ogg|flac|vag|vab|xa|str|zip|7z|rar)$`),
		"game media, a disc or card image, or an archive"},
}

// exampleConfig begins the repository's own config.yml, eamold's example configuration, which is part of the source.
// A configuration e-AmuseLink writes never begins with it.
const exampleConfig = "# An example e-AmuseLink configuration"

// refused says why name (a path in the source, or in a package) must not be distributed, or returns "".
func refused(name string, data []byte, inSource bool) string {
	if inSource && name == "config.yml" && bytes.HasPrefix(data, []byte(exampleConfig)) {
		return ""
	}
	for _, r := range refusedNames {
		if r.pattern.MatchString(name) {
			return r.what
		}
	}
	return ""
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "package:", err)
		os.Exit(1)
	}
}

func run() error {
	out := flag.String("out", "", "folder for the packages (must be new or empty, and outside the repository)")
	only := flag.String("targets", "", "comma-separated GOOS/GOARCH to build (default: all supported)")
	flag.Parse()
	if *out == "" || flag.NArg() != 0 {
		flag.Usage()
		return errors.New("-out is required")
	}

	root, err := repoRoot()
	if err != nil {
		return err
	}
	outDir, err := prepareOut(*out, root)
	if err != nil {
		return err
	}
	selected, err := selectTargets(*only)
	if err != nil {
		return err
	}

	src, err := describeSource(root)
	if err != nil {
		return err
	}
	work, err := os.MkdirTemp("", "e-amuselink-package-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)

	fmt.Printf("source %s (tree %s, modified %v)\n", src.Revision, src.Tree, src.Modified)
	exportDir := filepath.Join(work, "src")
	sourceName := fmt.Sprintf("%s-%s-source.tar.gz", product, src.ID)
	if err := exportSource(root, src, exportDir, filepath.Join(outDir, sourceName)); err != nil {
		return fmt.Errorf("exporting the source: %w", err)
	}

	tc, err := toolchain(exportDir)
	if err != nil {
		return err
	}
	if err := moduleCache(exportDir, work); err != nil {
		return err
	}
	defer cleanModuleCache(exportDir)
	depsName := fmt.Sprintf("%s-%s-dependency-sources.tar", product, src.ID)
	info := buildInfo{Source: src, Toolchain: tc, SourceArchive: sourceName, DependencyArchive: depsName}
	bins := map[target][]byte{}
	for _, t := range selected {
		if bins[t], err = buildBinary(exportDir, work, src, t); err != nil {
			return fmt.Errorf("%s/%s: %w", t.goos, t.goarch, err)
		}
	}
	var licenses []entry
	if info.Modules, licenses, err = writeDependencySources(exportDir, work, filepath.Join(outDir, depsName), src); err != nil {
		return fmt.Errorf("dependency sources: %w", err)
	}
	goLicenses, err := toolchainLicenses(exportDir)
	if err != nil {
		return err
	}
	licenses = append(licenses, goLicenses...)
	for _, t := range selected {
		name, err := writePackage(exportDir, outDir, src, t, bins[t], licenses, &info)
		if err != nil {
			return fmt.Errorf("%s/%s: %w", t.goos, t.goarch, err)
		}
		fmt.Println("built", name)
	}
	if err := writeManifests(outDir, info); err != nil {
		return err
	}
	fmt.Println("wrote", filepath.Join(outDir, "SHA256SUMS"))
	return nil
}

// The repository and its source.

func repoRoot() (string, error) {
	b, err := os.ReadFile("go.mod")
	if err != nil || !strings.HasPrefix(string(b), "module "+module+"\n") && !strings.HasPrefix(string(b), "module "+module+"\r\n") {
		return "", errors.New("run this from the root of the e-AmuseLink repository")
	}
	top, err := git(".", nil, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	wd, _ := os.Getwd()
	if !sameDir(strings.TrimSpace(top), wd) {
		return "", errors.New("run this from the root of the e-AmuseLink repository")
	}
	return wd, nil
}

func sameDir(a, b string) bool {
	ia, err1 := os.Stat(a)
	ib, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(ia, ib)
}

// prepareOut makes the output folder: new or empty, and outside the repository, so that packages never become part of
// the source and old files never mix with new ones. "Outside" is checked by name and by identity, so that a symbolic
// link, junction, mount or other alias of a folder in the repository is refused too.
func prepareOut(out, root string) (string, error) {
	abs, err := filepath.Abs(out)
	if err != nil {
		return "", err
	}
	inside := fmt.Errorf("%s is inside the repository; choose a folder outside it", abs)
	for d := abs; ; d = filepath.Dir(d) {
		if sameDir(d, root) {
			return "", inside
		}
		if filepath.Dir(d) == d {
			break
		}
	}
	// The deepest folder of the path that exists is where the output goes, whatever names lead to it.
	existing := abs
	for {
		if _, err := os.Stat(existing); err == nil || filepath.Dir(existing) == existing {
			break
		}
		existing = filepath.Dir(existing)
	}
	if in, err := inRepository(existing, root); err != nil {
		return "", err
	} else if in {
		return "", inside
	}
	entries, err := os.ReadDir(abs)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return abs, os.MkdirAll(abs, 0o755)
	case err != nil:
		return "", err
	case len(entries) > 0:
		return "", fmt.Errorf("%s is not empty", abs)
	}
	return abs, nil
}

// inRepository reports whether dir is the repository's folder or a folder in it, comparing the folders themselves
// rather than their names. Links and junctions in the repository are not followed: they lead elsewhere.
func inRepository(dir, root string) (bool, error) {
	target, err := os.Stat(dir)
	if err != nil {
		return false, err
	}
	found := false
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p != root && d != nil && d.IsDir() {
				return fs.SkipDir // unreadable: nothing could be written there either
			}
			return err
		}
		if !d.IsDir() || d.Type()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
			return nil
		}
		info, err := os.Stat(p)
		if err != nil {
			return err
		}
		if os.SameFile(info, target) {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return found, err
}

func selectTargets(only string) ([]target, error) {
	if only == "" {
		return targets, nil
	}
	var sel []target
	for _, want := range strings.Split(only, ",") {
		found := false
		for _, t := range targets {
			if t.goos+"/"+t.goarch == strings.TrimSpace(want) {
				sel, found = append(sel, t), true
			}
		}
		if !found {
			return nil, fmt.Errorf("unsupported target %q", want)
		}
	}
	return sel, nil
}

type source struct {
	Revision string // the Git commit
	Modified bool   // the working tree's content differs from it
	Tree     string // the Git tree packaged: the commit's, or the working tree's content
	ID       string // the revision's first 12 characters, with "-modified"
	Time     int64  // the commit's time, used for every timestamp in the archives
}

func describeSource(root string) (source, error) {
	var s source
	rev, err := git(root, nil, "rev-parse", "HEAD")
	if err != nil {
		return s, err
	}
	s.Revision = strings.TrimSpace(rev)
	t, err := git(root, nil, "log", "-1", "--format=%ct", "HEAD")
	if err != nil {
		return s, err
	}
	if s.Time, err = strconv.ParseInt(strings.TrimSpace(t), 10, 64); err != nil {
		return s, err
	}
	// The working tree's content, as a commit would record it (ignored files excluded), in a private index so the
	// real one is not touched.
	idx, err := os.CreateTemp("", "e-amuselink-index-")
	if err != nil {
		return s, err
	}
	idx.Close()
	defer os.Remove(idx.Name())
	env := []string{"GIT_INDEX_FILE=" + idx.Name()}
	if _, err := git(root, env, "read-tree", "HEAD"); err != nil {
		return s, err
	}
	if _, err := git(root, env, "add", "-A", "--", "."); err != nil {
		return s, err
	}
	tree, err := git(root, env, "write-tree")
	if err != nil {
		return s, err
	}
	s.Tree = strings.TrimSpace(tree)
	head, err := git(root, nil, "rev-parse", "HEAD^{tree}")
	if err != nil {
		return s, err
	}
	s.Modified = s.Tree != strings.TrimSpace(head)
	s.ID = s.Revision[:12]
	if s.Modified {
		s.ID += "-modified"
	}
	return s, nil
}

// git runs git with the repository's own settings, so that the working tree is recorded exactly as "git add" would
// record it: with core.autocrlf, a checkout's CRLF line endings are stored as the LF the repository holds, and an
// unchanged checkout gives the commit's own tree. (exportSource turns conversion off instead, to export files exactly
// as stored.)
func git(dir string, env []string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-c", "core.safecrlf=false"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	b, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return string(b), nil
}

// exportSource writes the source tree into dir, for building, and into a deterministic .tar.gz: the corresponding
// source of every package built from it.
func exportSource(root string, src source, dir, archive string) error {
	cmd := exec.Command("git", "-c", "core.autocrlf=false", "-c", "core.eol=lf", "archive", "--format=tar", src.Tree)
	cmd.Dir = root
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	waited := false
	defer func() {
		if !waited { // an early return: stop git rather than leave it blocked writing to a pipe no one reads
			cmd.Process.Kill()
			cmd.Wait()
		}
	}()
	type file struct {
		name string
		mode int64
		data []byte
	}
	var files []file
	tr := tar.NewReader(pipe)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		switch h.Typeflag {
		case tar.TypeReg:
			b, err := io.ReadAll(tr)
			if err != nil {
				return err
			}
			files = append(files, file{h.Name, h.Mode & 0o777, b})
		case tar.TypeDir, tar.TypeXGlobalHeader:
		default:
			return fmt.Errorf("%s: unsupported file type in the source", h.Name)
		}
	}
	// git pads the archive to a whole record after the end-of-archive marker, where the tar reader stops. Read the
	// padding too: git cannot exit while it waits to write it.
	if _, err := io.Copy(io.Discard, pipe); err != nil {
		return err
	}
	waited = true
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("git archive: %v: %s", err, stderr.String())
	}
	sort.Slice(files, func(i, j int) bool { return files[i].name < files[j].name })
	var problems []string
	for _, f := range files {
		if why := refused(f.name, f.data, true); why != "" {
			problems = append(problems, fmt.Sprintf("  %s (it looks like %s)", f.name, why))
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("the source holds files that must not be distributed, so nothing was packaged:\n%s\n"+
			"The source archive must be exactly the source the packages are built from, so these files are not left out "+
			"of it. Remove them from the working tree, or, if they belong there, make Git ignore them (.gitignore); a "+
			"tracked file must also be removed from the repository", strings.Join(problems, "\n"))
	}

	entries := make([]entry, 0, len(files))
	for _, f := range files {
		p := filepath.Join(dir, filepath.FromSlash(f.name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, f.data, 0o644); err != nil {
			return err
		}
		mode := int64(0o644)
		if f.mode&0o111 != 0 {
			mode = 0o755
		}
		entries = append(entries, entry{name: fmt.Sprintf("%s-%s-source/%s", product, src.ID, f.name), mode: mode, data: f.data})
	}
	entries = append(entries, entry{name: fmt.Sprintf("%s-%s-source/SOURCE.txt", product, src.ID), mode: 0o644,
		data: []byte(sourceNote(src))})
	return writeTarGz(archive, entries, src.Time)
}

func sourceNote(src source) string {
	var b strings.Builder
	fmt.Fprintf(&b, "e-AmuseLink source\n\nrevision: %s\n", src.Revision)
	if src.Modified {
		fmt.Fprintf(&b, "modified: yes. This is the content of a working tree that differed from that revision; it is\n"+
			"          Git tree %s, and it is not available from the repository.\n", src.Tree)
	} else {
		fmt.Fprintf(&b, "modified: no (Git tree %s)\n", src.Tree)
	}
	fmt.Fprintf(&b, "repository: %s\n\nBuild the packages from this folder with: go run ./tools/package -out FOLDER\n", repository)
	fmt.Fprintf(&b, "(a folder that is not a Git checkout cannot be packaged this way; see docs/PACKAGING.md).\n")
	return b.String()
}

// The toolchain and dependencies.

type toolchainInfo struct {
	GoVersion string // as `go version` reports it
	Settings  []string
}

func toolchain(dir string) (toolchainInfo, error) {
	v, err := goCmd(dir, nil, "version")
	if err != nil {
		return toolchainInfo{}, err
	}
	return toolchainInfo{GoVersion: strings.TrimSpace(v), Settings: append([]string{}, buildEnv...)}, nil
}

// buildEnv is the environment every build uses, besides GOOS and GOARCH.
var buildEnv = []string{"CGO_ENABLED=0", "GOAMD64=v1", "GOARM64=v8.0", "GOFLAGS=-mod=readonly", "GOWORK=off", "GOTOOLCHAIN=local"}

func goCmd(dir string, env []string, args ...string) (string, error) {
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	cmd.Env = append(append(append(os.Environ(), buildEnv...), buildModEnv...), env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	b, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("go %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return string(b), nil
}

type moduleInfo struct {
	Path, Version string
	Sum           string // h1: hash of the module's source, as go.sum records it; "" for a module only listed
}

// moduleCache gives the builds a private, empty module cache filled from the developer's own cache (or their
// GOPROXY), so that afterwards it holds exactly the modules the builds needed, and the developer's cache is not
// changed. GOSUMDB is off because go.sum, which the source holds, checks every module.
func moduleCache(dir, work string) error {
	cache, err := goCmd(dir, nil, "env", "GOMODCACHE")
	if err != nil {
		return err
	}
	proxy, err := goCmd(dir, nil, "env", "GOPROXY")
	if err != nil {
		return err
	}
	proxies := strings.TrimSpace(proxy)
	if download := filepath.Join(strings.TrimSpace(cache), "cache", "download"); dirExists(download) {
		local := filepath.ToSlash(download)
		if !strings.HasPrefix(local, "/") {
			local = "/" + local
		}
		proxies = "file://" + local + "," + proxies
	}
	buildModEnv = []string{"GOMODCACHE=" + filepath.Join(work, "modcache"), "GOSUMDB=off", "GONOSUMDB=", "GOPRIVATE=",
		"GOPROXY=" + proxies}
	return nil
}

func dirExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

// buildModEnv is set by moduleCache.
var buildModEnv []string

// cleanModuleCache removes the private module cache, whose files Go makes read-only.
func cleanModuleCache(dir string) {
	if buildModEnv != nil {
		goCmd(dir, buildModEnv, "clean", "-modcache")
	}
}

// writeDependencySources writes what the builds took from the private module cache, as a Go module proxy folder:
// with GOPROXY=file:///that/folder, the source archive builds without any download. It holds the source (.zip) of
// every module whose packages are linked into a package, checked against go.sum, and the go.mod of each module whose
// requirements the build read.
func writeDependencySources(dir, work, archive string, src source) ([]moduleInfo, []entry, error) {
	sums, err := readGoSum(filepath.Join(dir, "go.sum"))
	if err != nil {
		return nil, nil, err
	}
	var licenses []entry
	download := filepath.Join(work, "modcache", "cache", "download")
	prefix := fmt.Sprintf("%s-%s-dependency-sources/", product, src.ID)
	var entries []entry
	mods := map[string]*moduleInfo{}
	err = filepath.WalkDir(download, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(download, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		ext := path.Ext(rel)
		at := strings.LastIndex(rel, "/@v/")
		if at < 0 || (ext != ".zip" && ext != ".mod" && ext != ".info") || strings.HasPrefix(rel, "sumdb/") {
			return nil // locks, hashes of extracted zips, version lists
		}
		modPath, err := unescapePath(rel[:at])
		if err != nil {
			return err
		}
		version := strings.TrimSuffix(rel[at+4:], ext)
		m := mods[modPath+"@"+version]
		if m == nil {
			m = &moduleInfo{Path: modPath, Version: version}
			mods[modPath+"@"+version] = m
		}
		if ext == ".zip" {
			got, err := hashZip(p)
			if err != nil {
				return err
			}
			if want := sums[modPath+" "+version]; want == "" || got != want {
				return fmt.Errorf("%s@%s: source does not match go.sum", modPath, version)
			}
			m.Sum = got
			l, err := zipLicenses(p, modPath, version)
			if err != nil {
				return err
			}
			if len(l) == 0 {
				return fmt.Errorf("%s@%s: no license file found", modPath, version)
			}
			licenses = append(licenses, l...)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		entries = append(entries, entry{name: prefix + rel, mode: 0o644, data: b})
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	entries = append(entries, entry{name: prefix + "README.txt", mode: 0o644, data: []byte(
		"The source of every Go module linked into e-AmuseLink " + src.ID + " (the .zip files), and the go.mod files its\n" +
			"build reads, laid out as a Go module proxy. To build the matching source archive without any download, from\n" +
			"its folder:\n\n" +
			"    GOPROXY=file:///path/to/this/folder GOSUMDB=off GOFLAGS=-mod=readonly go build -trimpath .\n\n" +
			"(PowerShell: $env:GOPROXY = 'file:///C:/path/to/this/folder'; $env:GOSUMDB = 'off'). go.sum in the source\n" +
			"checks every module. The Go standard library is part of the Go toolchain named in BUILD-INFO.txt.\n")})
	sort.Slice(entries, func(i, j int) bool { return entries[i].name < entries[j].name })
	if err := writeTar(archive, entries, src.Time); err != nil {
		return nil, nil, err
	}
	var list []moduleInfo
	for _, m := range mods {
		list = append(list, *m)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Path+"@"+list[i].Version < list[j].Path+"@"+list[j].Version })
	return list, licenses, nil
}

// licenseFile matches the license and notice files at the top of a module.
var licenseFile = regexp.MustCompile(`(?i)^(licen[cs]e|copying|copyright|notice|patents)([-._].*)?$`)

// zipLicenses returns the license and notice files at the top of a module's source, for the packages, which must
// carry them.
func zipLicenses(p, modPath, version string) ([]entry, error) {
	z, err := zip.OpenReader(p)
	if err != nil {
		return nil, err
	}
	defer z.Close()
	top := modPath + "@" + version + "/"
	var out []entry
	for _, f := range z.File {
		name, ok := strings.CutPrefix(f.Name, top)
		if !ok || strings.Contains(name, "/") || !licenseFile.MatchString(name) {
			continue
		}
		r, err := f.Open()
		if err != nil {
			return nil, err
		}
		b, err := io.ReadAll(r)
		r.Close()
		if err != nil {
			return nil, err
		}
		out = append(out, entry{name: "LICENSES/third-party/" + modPath + "/" + name, mode: 0o644, data: b})
	}
	return out, nil
}

// toolchainLicenses returns the Go distribution's license and patent grant, for the standard library linked into
// every executable.
func toolchainLicenses(dir string) ([]entry, error) {
	root, err := goCmd(dir, nil, "env", "GOROOT")
	if err != nil {
		return nil, err
	}
	var out []entry
	for _, n := range []string{"LICENSE", "PATENTS"} {
		b, err := os.ReadFile(filepath.Join(strings.TrimSpace(root), n))
		if err != nil {
			return nil, err
		}
		out = append(out, entry{name: "LICENSES/third-party/go/" + n, mode: 0o644, data: b})
	}
	return out, nil
}

func readGoSum(p string) (map[string]string, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sums := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fs := strings.Fields(sc.Text())
		if len(fs) == 3 && !strings.HasSuffix(fs[1], "/go.mod") {
			sums[fs[0]+" "+fs[1]] = fs[2]
		}
	}
	return sums, sc.Err()
}

// hashZip computes a module zip's go.sum hash ("h1:"): SHA-256 over a line of SHA-256 and name for each file, in
// order of name.
func hashZip(p string) (string, error) {
	z, err := zip.OpenReader(p)
	if err != nil {
		return "", err
	}
	defer z.Close()
	files := append([]*zip.File{}, z.File...)
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	h := sha256.New()
	for _, f := range files {
		if strings.Contains(f.Name, "\n") {
			return "", fmt.Errorf("%s: bad file name", p)
		}
		r, err := f.Open()
		if err != nil {
			return "", err
		}
		fh := sha256.New()
		_, err = io.Copy(fh, r)
		r.Close()
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%x  %s\n", fh.Sum(nil), f.Name)
	}
	return "h1:" + base64.StdEncoding.EncodeToString(h.Sum(nil)), nil
}

// unescapePath reads a module path as the module cache and proxies write it: "!" and a lower-case letter stand for
// the upper-case letter.
func unescapePath(p string) (string, error) {
	var b strings.Builder
	bang := false
	for _, r := range p {
		switch {
		case bang:
			if r < 'a' || r > 'z' {
				return "", fmt.Errorf("unexpected module path %q", p)
			}
			b.WriteRune(r - 'a' + 'A')
			bang = false
		case r == '!':
			bang = true
		case r > 0x7e || r < 0x21 || r >= 'A' && r <= 'Z':
			return "", fmt.Errorf("unexpected module path %q", p)
		default:
			b.WriteRune(r)
		}
	}
	if bang {
		return "", fmt.Errorf("unexpected module path %q", p)
	}
	return b.String(), nil
}

// Building and packaging.

type builtPackage struct {
	Target, File, Binary string
	BinarySHA256         string
}

type buildInfo struct {
	Source            source
	Toolchain         toolchainInfo
	SourceArchive     string
	DependencyArchive string
	Modules           []moduleInfo
	Packages          []builtPackage
}

func ldflags(src source) string {
	return fmt.Sprintf("-s -w -X %s/internal/app.Revision=%s -X %s/internal/app.Modified=%v", module, src.Revision, module, src.Modified)
}

func buildBinary(exportDir, work string, src source, t target) ([]byte, error) {
	bin := filepath.Join(work, "bin-"+t.name, t.binary)
	if _, err := goCmd(exportDir, []string{"GOOS=" + t.goos, "GOARCH=" + t.goarch}, "build", "-trimpath", "-buildvcs=false",
		"-ldflags", ldflags(src), "-o", bin, "."); err != nil {
		return nil, err
	}
	return os.ReadFile(bin)
}

func writePackage(exportDir, outDir string, src source, t target, exe []byte, licenses []entry, info *buildInfo) (string, error) {
	top := product + "/"
	entries := []entry{{name: top + t.binary, mode: 0o755, data: exe}}
	for _, p := range packaged {
		b, err := os.ReadFile(filepath.Join(exportDir, filepath.FromSlash(p.from)))
		if err != nil {
			return "", err
		}
		entries = append(entries, entry{name: top + p.to, mode: 0o644, data: b})
	}
	own, err := filepath.Glob(filepath.Join(exportDir, "LICENSES", "*.txt"))
	if err != nil {
		return "", err
	}
	for _, l := range own {
		b, err := os.ReadFile(l)
		if err != nil {
			return "", err
		}
		entries = append(entries, entry{name: top + "LICENSES/" + filepath.Base(l), mode: 0o644, data: b})
	}
	for _, l := range licenses {
		entries = append(entries, entry{name: top + l.name, mode: l.mode, data: l.data})
	}
	entries = append(entries, entry{name: top + "SOURCE.txt", mode: 0o644, data: []byte(packageNote(src, t, *info))})
	sort.Slice(entries, func(i, j int) bool { return entries[i].name < entries[j].name })
	for _, e := range entries {
		if why := refused(strings.TrimPrefix(e.name, top), e.data, false); why != "" {
			return "", fmt.Errorf("refusing to package %s: it looks like %s", e.name, why)
		}
	}

	var name string
	if t.zip {
		name = fmt.Sprintf("%s-%s-%s.zip", product, src.ID, t.name)
		err = writeZip(filepath.Join(outDir, name), entries, src.Time)
	} else {
		name = fmt.Sprintf("%s-%s-%s.tar.gz", product, src.ID, t.name)
		err = writeTarGz(filepath.Join(outDir, name), entries, src.Time)
	}
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(exe)
	info.Packages = append(info.Packages, builtPackage{Target: t.goos + "/" + t.goarch, File: name, Binary: t.binary,
		BinarySHA256: hex.EncodeToString(sum[:])})
	return name, nil
}

func packageNote(src source, t target, info buildInfo) string {
	var b strings.Builder
	fmt.Fprintf(&b, "e-AmuseLink for %s/%s\n\n", t.goos, t.goarch)
	fmt.Fprintf(&b, "Source revision: %s\n", src.Revision)
	if src.Modified {
		fmt.Fprintf(&b, "Modified:        yes; built from a working tree that differed from that revision (Git tree %s).\n", src.Tree)
		fmt.Fprintf(&b, "                 That source is not in the repository; it is in %s.\n", info.SourceArchive)
	} else {
		fmt.Fprintf(&b, "Modified:        no (Git tree %s)\n", src.Tree)
		fmt.Fprintf(&b, "Source:          %s/tree/%s\n", repository, src.Revision)
	}
	fmt.Fprintf(&b, "Source archive:  %s\n", info.SourceArchive)
	fmt.Fprintf(&b, "Dependencies:    %s (the Go modules linked into this program)\n", info.DependencyArchive)
	fmt.Fprintf(&b, "Toolchain:       %s\n", info.Toolchain.GoVersion)
	fmt.Fprintf(&b, "Build:           go build -trimpath -buildvcs=false -ldflags \"%s\" (%s)\n\n", ldflags(src), strings.Join(buildEnv, " "))
	fmt.Fprintf(&b, "The program reports the same revision: run it with \"version\", or see its About page.\n")
	fmt.Fprintf(&b, "e-AmuseLink is licensed under the GNU Affero General Public License, version 3 only; see LICENSE.\n")
	return b.String()
}

func writeManifests(outDir string, info buildInfo) error {
	var b strings.Builder
	fmt.Fprintf(&b, "e-AmuseLink build information\n\n")
	fmt.Fprintf(&b, "source revision   %s\nmodified          %v\nsource tree       %s\n", info.Source.Revision, info.Source.Modified, info.Source.Tree)
	fmt.Fprintf(&b, "timestamps        %s (the revision's commit time)\n", time.Unix(info.Source.Time, 0).UTC().Format(time.RFC3339))
	fmt.Fprintf(&b, "toolchain         %s\nbuild environment %s\nbuild flags       -trimpath -buildvcs=false -ldflags \"%s\"\n",
		info.Toolchain.GoVersion, strings.Join(info.Toolchain.Settings, " "), ldflags(info.Source))
	fmt.Fprintf(&b, "packaged by       %s\n\n", runtime.Version())
	fmt.Fprintf(&b, "packages\n")
	for _, p := range info.Packages {
		fmt.Fprintf(&b, "  %-15s %s  (%s SHA-256 %s)\n", p.Target, p.File, p.Binary, p.BinarySHA256)
	}
	fmt.Fprintf(&b, "\ncorresponding source\n  %s\n  %s\n\nmodules the builds read (with a go.sum hash: its source is linked and included)\n", info.SourceArchive, info.DependencyArchive)
	for _, m := range info.Modules {
		fmt.Fprintf(&b, "  %s %s %s\n", m.Path, m.Version, m.Sum)
	}
	if err := os.WriteFile(filepath.Join(outDir, "BUILD-INFO.txt"), []byte(b.String()), 0o644); err != nil {
		return err
	}

	names, err := os.ReadDir(outDir)
	if err != nil {
		return err
	}
	var sums strings.Builder
	for _, n := range names {
		if n.Name() == "SHA256SUMS" || n.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(outDir, n.Name()))
		if err != nil {
			return err
		}
		h := sha256.Sum256(data)
		fmt.Fprintf(&sums, "%x  %s\n", h, n.Name())
	}
	return os.WriteFile(filepath.Join(outDir, "SHA256SUMS"), []byte(sums.String()), 0o644)
}

// Deterministic archives: sorted entries, the same timestamp throughout, no owner names, fixed permissions.

type entry struct {
	name string
	mode int64
	data []byte
}

func dirsOf(entries []entry) []string {
	seen := map[string]bool{}
	for _, e := range entries {
		for d := path.Dir(e.name); d != "." && d != "/"; d = path.Dir(d) {
			seen[d+"/"] = true
		}
	}
	var dirs []string
	for d := range seen {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	return dirs
}

func tarTo(w io.Writer, entries []entry, mtime int64) error {
	tw := tar.NewWriter(w)
	when := time.Unix(mtime, 0).UTC()
	for _, d := range dirsOf(entries) {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: d, Mode: 0o755, ModTime: when, Format: tar.FormatPAX}); err != nil {
			return err
		}
	}
	for _, e := range entries {
		h := &tar.Header{Typeflag: tar.TypeReg, Name: e.name, Mode: e.mode, Size: int64(len(e.data)), ModTime: when, Format: tar.FormatPAX}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if _, err := tw.Write(e.data); err != nil {
			return err
		}
	}
	return tw.Close()
}

func writeTar(p string, entries []entry, mtime int64) error {
	var buf bytes.Buffer
	if err := tarTo(&buf, entries, mtime); err != nil {
		return err
	}
	return os.WriteFile(p, buf.Bytes(), 0o644)
}

func writeTarGz(p string, entries []entry, mtime int64) error {
	var buf bytes.Buffer
	gz, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return err
	}
	if err := tarTo(gz, entries, mtime); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	return os.WriteFile(p, buf.Bytes(), 0o644)
}

func writeZip(p string, entries []entry, mtime int64) error {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	when := time.Unix(mtime, 0).UTC()
	for _, d := range dirsOf(entries) {
		h := &zip.FileHeader{Name: d, Method: zip.Store, Modified: when}
		h.SetMode(os.ModeDir | 0o755)
		if _, err := zw.CreateHeader(h); err != nil {
			return err
		}
	}
	for _, e := range entries {
		h := &zip.FileHeader{Name: e.name, Method: zip.Deflate, Modified: when}
		h.SetMode(os.FileMode(e.mode))
		w, err := zw.CreateHeader(h)
		if err != nil {
			return err
		}
		if _, err := w.Write(e.data); err != nil {
			return err
		}
	}
	if err := zw.Close(); err != nil {
		return err
	}
	return os.WriteFile(p, buf.Bytes(), 0o644)
}
