package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

var sample = []entry{
	{name: "e-AmuseLink/e-amuselink", mode: 0o755, data: []byte("program")},
	{name: "e-AmuseLink/LICENSES/x.txt", mode: 0o644, data: []byte("license")},
	{name: "e-AmuseLink/README.md", mode: 0o644, data: []byte("readme")},
}

// The same entries give byte-identical archives, with one timestamp, fixed permissions and no owners.
func TestArchivesAreDeterministic(t *testing.T) {
	dir := t.TempDir()
	const when = 1797616199
	for _, w := range []func(string, []entry, int64) error{writeTarGz, writeZip, writeTar} {
		a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
		if err := w(a, sample, when); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
		if err := w(b, sample, when); err != nil {
			t.Fatal(err)
		}
		x, _ := os.ReadFile(a)
		y, _ := os.ReadFile(b)
		if !bytes.Equal(x, y) {
			t.Fatal("archives differ")
		}
	}

	if err := writeTarGz(filepath.Join(dir, "t.tgz"), sample, when); err != nil {
		t.Fatal(err)
	}
	f, _ := os.Open(filepath.Join(dir, "t.tgz"))
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	if !gz.ModTime.IsZero() || gz.Name != "" {
		t.Errorf("gzip header carries %v %q", gz.ModTime, gz.Name)
	}
	tr := tar.NewReader(gz)
	var names []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, h.Name)
		if h.ModTime.Unix() != when || h.Uname != "" || h.Gname != "" || h.Uid != 0 || h.Gid != 0 {
			t.Errorf("%s: %v %q %q %d %d", h.Name, h.ModTime, h.Uname, h.Gname, h.Uid, h.Gid)
		}
		if h.Name == "e-AmuseLink/e-amuselink" && h.Mode != 0o755 || h.Name == "e-AmuseLink/README.md" && h.Mode != 0o644 {
			t.Errorf("%s: mode %o", h.Name, h.Mode)
		}
	}
	want := []string{"e-AmuseLink/", "e-AmuseLink/LICENSES/", "e-AmuseLink/e-amuselink", "e-AmuseLink/LICENSES/x.txt", "e-AmuseLink/README.md"}
	if len(names) != len(want) {
		t.Fatalf("entries %v", names)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("entries %v", names)
		}
	}

	if err := writeZip(filepath.Join(dir, "t.zip"), sample, when); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.OpenReader(filepath.Join(dir, "t.zip"))
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name == "e-AmuseLink/e-amuselink" && f.Mode().Perm() != 0o755 {
			t.Errorf("zip mode %v", f.Mode())
		}
	}
}

// Names of private data are refused, in packages and in the source, whatever the package lists say.
func TestRefusedNames(t *testing.T) {
	for _, n := range []string{"data/server.db", "server.db", "config.yml", "data/config.yml", "logs/e-amuselink.log",
		"backups/x.db", "x.db-journal", "x.db-wal", "x.sqlite", "x.sqlite3", "key.pem", "tls/server.key", ".env", ".env.local",
		"id_ed25519", ".git-credentials", "magcards/player1.bin", "magcards/player1.info", "card.bin", "gf11.chd", "track.wav",
		"remote/clients.json", "clients.json.new", "clients.json.revoke-0123456789abcdef", "alex-1234.pem",
		"remote/authority.key", "bgm.ogg", "DATA.STR", "roms.zip", "game.iso", "save.mcd", "x.nvram"} {
		if refused(n, nil, true) == "" {
			t.Errorf("%s not refused", n)
		}
	}
	for _, n := range []string{"README.md", "LICENSE", "docs/CATALOG.md", "docs/LAN.md", "docs/REMOTE.md", "docs/config.arcadeduck.yml", "config.arcadeduck.yml",
		"internal/remote/authority.go", "internal/manage/web/remote.html",
		"LICENSES/third-party/go/LICENSE", "e-AmuseLink.exe", "e-amuselink", "SOURCE.txt", "go.sum", "rsrc_windows_amd64.syso",
		"internal/catalog/catalog.json", "internal/database/history/e-amuselink-v3.sql", "internal/datadir/datadir.go",
		"tools/catalog/provenance.tsv", "e-AmuseLink_logo.png", "keypad.go", "environment.go"} {
		if why := refused(n, nil, true); why != "" {
			t.Errorf("%s refused as %s", n, why)
		}
	}
	for _, p := range packaged {
		if why := refused(p.to, nil, false); why != "" {
			t.Errorf("listed file %s would be refused as %s", p.to, why)
		}
	}

	// The repository's config.yml is eamold's example, and is source. A configuration e-AmuseLink writes is not,
	// at the top of the source or anywhere else, and no config.yml is ever in a package.
	example := []byte(exampleConfig + " for a cabinet on a LAN, kept from eamold.\nserver:\n")
	if why := refused("config.yml", example, true); why != "" {
		t.Errorf("the example config.yml refused as %s", why)
	}
	if refused("config.yml", []byte("# e-AmuseLink configuration.\nserver:\n"), true) == "" {
		t.Error("a written config.yml accepted")
	}
	if refused("docs/config.yml", example, true) == "" || refused("config.yml", example, false) == "" {
		t.Error("the example exception applies beyond the source's own config.yml")
	}
	if b, err := os.ReadFile(filepath.Join("..", "..", "config.yml")); err == nil && !bytes.HasPrefix(b, []byte(exampleConfig)) {
		t.Error("the repository's config.yml no longer begins with the example header; the packager would refuse it")
	}
}

// Source holding private data stops the packaging, with the files named, before anything is exported; nothing is
// silently left out of the source archive.
func TestExportRefusesPrivateSource(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	dir := t.TempDir()
	git := gitIn(t, dir)
	git("init", "-q")
	os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "config.yml"), []byte(exampleConfig+".\n"), 0o644)
	git("add", ".")
	git("commit", "-q", "-m", "c")

	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	export := func() error {
		src, err := describeSource(dir)
		if err != nil {
			t.Fatal(err)
		}
		return exportSource(dir, src, filepath.Join(t.TempDir(), "src"), filepath.Join(t.TempDir(), "src.tar.gz"))
	}
	if err := export(); err != nil {
		t.Fatalf("clean source refused: %v", err)
	}

	// Untracked, not ignored: a database and a card image left in the working tree.
	os.MkdirAll(filepath.Join(dir, "data"), 0o755)
	os.WriteFile(filepath.Join(dir, "data", "server.db"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(dir, "card.bin"), []byte("x"), 0o644)
	out := filepath.Join(t.TempDir(), "src")
	src, _ := describeSource(dir)
	err := exportSource(dir, src, out, filepath.Join(t.TempDir(), "src.tar.gz"))
	if err == nil || !strings.Contains(err.Error(), "data/server.db") || !strings.Contains(err.Error(), "card.bin") {
		t.Fatalf("private files accepted or not named: %v", err)
	}
	if _, serr := os.Stat(out); !errors.Is(serr, os.ErrNotExist) {
		t.Error("files were exported before the refusal")
	}

	// Ignored, they are not source and do not stop the packaging.
	os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("/data/\n*.bin\n"), 0o644)
	if err := export(); err != nil {
		t.Errorf("ignored files refused: %v", err)
	}

	// Tracked by mistake: refused all the same.
	git("add", "-f", "data/server.db")
	git("commit", "-q", "-m", "mistake")
	if err := export(); err == nil {
		t.Error("a tracked database accepted")
	}
	git("rm", "-q", "--cached", "data/server.db")
	git("commit", "-q", "-m", "fix")

	// A configuration that is not the example, at the top of the source.
	os.WriteFile(filepath.Join(dir, "config.yml"), []byte("# e-AmuseLink configuration.\n"), 0o644)
	if err := export(); err == nil || !strings.Contains(err.Error(), "config.yml") {
		t.Errorf("a written config.yml accepted: %v", err)
	}
}

func gitIn(t *testing.T, dir string) func(args ...string) string {
	return func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, b)
		}
		return strings.TrimSpace(string(b))
	}
}

// Module paths are read back from the module cache's escaped form.
func TestUnescapePath(t *testing.T) {
	for in, want := range map[string]string{
		"github.com/!still!j!c/e-!amuse!link": "github.com/StillJC/e-AmuseLink",
		"golang.org/x/sys":                    "golang.org/x/sys",
	} {
		if got, err := unescapePath(in); err != nil || got != want {
			t.Errorf("%s: %q %v", in, got, err)
		}
	}
	for _, bad := range []string{"github.com/Still", "a!", "a!1", "a b"} {
		if _, err := unescapePath(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// hashZip computes go.sum's h1 hash, and license files are found at the top of a module only.
func TestModuleZip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "m.zip")
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range [][2]string{{"example.com/m@v1.0.0/b.go", "package m\n"}, {"example.com/m@v1.0.0/LICENSE", "MIT\n"},
		{"example.com/m@v1.0.0/sub/LICENSE", "other\n"}, {"example.com/m@v1.0.0/NOTICE.txt", "notice\n"}} {
		w, _ := zw.Create(f[0])
		w.Write([]byte(f[1]))
	}
	zw.Close()
	os.WriteFile(p, buf.Bytes(), 0o644)

	// Computed independently: sha256 of "<sha256(file)>  <name>\n" lines in name order, base64.
	got, err := hashZip(p)
	if err != nil {
		t.Fatal(err)
	}
	const want = "h1:oU2+W0roHbO1lknzVZurbKYxWFUwt+tWvMDX306fFuk="
	if got != want {
		t.Errorf("hash %s, want %s", got, want)
	}
	l, err := zipLicenses(p, "example.com/m", "v1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if len(l) != 2 || l[0].name != "LICENSES/third-party/example.com/m/LICENSE" || l[1].name != "LICENSES/third-party/example.com/m/NOTICE.txt" {
		t.Errorf("licenses %v", l)
	}
}

// The output folder must be outside the repository, and new or empty.
func TestPrepareOut(t *testing.T) {
	root := t.TempDir()
	if _, err := prepareOut(filepath.Join(root, "dist"), root); err == nil {
		t.Error("a folder inside the repository was accepted")
	}
	out := filepath.Join(t.TempDir(), "packages")
	if _, err := prepareOut(out, root); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(out, "old.zip"), nil, 0o644)
	if _, err := prepareOut(out, root); err == nil {
		t.Error("a folder with files was accepted")
	}
}

// A checkout whose files have CRLF line endings under core.autocrlf, as on Windows, is the commit's own content:
// not modified, with the commit's tree. A real change is modified.
func TestDescribeSourceLineEndings(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	dir := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, b)
		}
		return strings.TrimSpace(string(b))
	}
	run("init", "-q")
	run("config", "core.autocrlf", "false")
	os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n\nvar x = 1\n"), 0o644)
	run("add", "a.go")
	run("commit", "-q", "-m", "c")
	run("config", "core.autocrlf", "true")
	os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\r\n\r\nvar x = 1\r\n"), 0o644)

	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	s, err := describeSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	if s.Modified || s.Tree != run("rev-parse", "HEAD^{tree}") || strings.HasSuffix(s.ID, "-modified") {
		t.Errorf("CRLF checkout: %+v", s)
	}

	os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\r\n\r\nvar x = 2\r\n"), 0o644)
	if s, err = describeSource(dir); err != nil {
		t.Fatal(err)
	}
	if !s.Modified || !strings.HasSuffix(s.ID, "-modified") {
		t.Errorf("changed checkout: %+v", s)
	}
}

// An output folder reached through a symbolic link or junction that leads into the repository is refused, whether the
// link itself is named or a folder below it.
func TestPrepareOutAliases(t *testing.T) {
	root := t.TempDir()
	inside := filepath.Join(root, "inside")
	os.MkdirAll(filepath.Join(inside, "deeper"), 0o755)
	outer := t.TempDir()

	var links []string
	if l := filepath.Join(outer, "symlink"); os.Symlink(inside, l) == nil {
		links = append(links, l)
	} else {
		t.Log("symbolic links cannot be made here")
	}
	if l := filepath.Join(outer, "rootlink"); os.Symlink(root, l) == nil {
		links = append(links, l)
	}
	if runtime.GOOS == "windows" {
		l := filepath.Join(outer, "junction")
		if b, err := exec.Command("cmd", "/c", "mklink", "/J", l, inside).CombinedOutput(); err != nil {
			t.Fatalf("mklink /J: %v: %s", err, b)
		}
		links = append(links, l)
	}
	if len(links) == 0 {
		t.Skip("no links can be made here")
	}
	for _, l := range links {
		for _, out := range []string{l, filepath.Join(l, "new"), filepath.Join(l, "new", "deeper"), filepath.Join(l, "deeper")} {
			if _, err := prepareOut(out, root); err == nil || !strings.Contains(err.Error(), "inside the repository") {
				t.Errorf("%s accepted: %v", out, err)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(inside, "new")); !errors.Is(err, os.ErrNotExist) {
		t.Error("a folder was made in the repository")
	}
	// A link in the repository that leads outside it is not followed into the walk, and outside folders still work.
	if runtime.GOOS != "windows" {
		os.Symlink(outer, filepath.Join(root, "toouter"))
	}
	if _, err := prepareOut(filepath.Join(outer, "packages"), root); err != nil {
		t.Errorf("an outside folder refused: %v", err)
	}
}
