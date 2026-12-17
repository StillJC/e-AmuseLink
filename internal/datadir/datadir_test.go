package datadir

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestSecondOpenIsRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); err == nil || !strings.Contains(err.Error(), "in use") {
		t.Fatalf("second open: %v", err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d2, err := Open(path)
	if err != nil {
		t.Fatalf("after close: %v", err)
	}
	d2.Close()
}

// Another spelling of the same folder is the same lock file, so it is refused too.
func TestEquivalentPathIsRefused(t *testing.T) {
	base := t.TempDir()
	path := filepath.Join(base, "data")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	others := []string{path + string(filepath.Separator) + ".", filepath.Join(base, "x", "..", "data")}
	if runtime.GOOS == "windows" {
		others = append(others, strings.ToUpper(path))
	}
	for _, other := range others {
		if _, err := Open(other); err == nil {
			t.Fatalf("%s opened while %s is locked", other, path)
		}
	}
}

func TestMissingParentIsNotCreated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "unplugged-drive", "data")
	if _, err := Open(path); err == nil || !strings.Contains(err.Error(), "parent") {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Fatal("parent created")
	}
}

// A lock file left behind does not lock anything.
func TestLeftoverLockFileIsIgnored(t *testing.T) {
	path := t.TempDir()
	if err := os.WriteFile(filepath.Join(path, lockFile), []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
}

// The lock holds across processes and ends when the holding process is killed.
func TestLockAcrossProcessesAndProcessDeath(t *testing.T) {
	if dir := os.Getenv("DATADIR_LOCK_HELPER"); dir != "" {
		d, err := Open(dir)
		if err != nil {
			os.Stdout.WriteString("error " + err.Error() + "\n")
			os.Exit(1)
		}
		os.Stdout.WriteString("locked\n")
		time.Sleep(time.Minute)
		d.Close()
		os.Exit(0)
	}

	path := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestLockAcrossProcessesAndProcessDeath$")
	cmd.Env = append(os.Environ(), "DATADIR_LOCK_HELPER="+path)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, _ := bufio.NewReader(out).ReadString('\n')
	if strings.TrimSpace(line) != "locked" {
		cmd.Process.Kill()
		t.Fatalf("helper: %q", line)
	}

	if _, err := Open(path); err == nil {
		t.Fatal("opened while another process holds the lock")
	}

	cmd.Process.Kill()
	cmd.Wait()

	d, err := Open(path)
	if err != nil {
		t.Fatalf("after the holder died: %v", err)
	}
	d.Close()
}

func TestCreateConfigNeverReplaces(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	created, err := d.CreateConfig("first")
	if err != nil || !created {
		t.Fatalf("%v %v", created, err)
	}
	created, err = d.CreateConfig("second")
	if err != nil || created {
		t.Fatalf("%v %v", created, err)
	}
	if b, _ := os.ReadFile(d.Join(ConfigFile)); string(b) != "first" {
		t.Fatalf("config is %q", b)
	}
}

func TestContains(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	for path, want := range map[string]bool{
		d.Join("server.db"):            true,
		d.Join("sub", "new", "x.db"):   true,
		d.Join("..", "outside.db"):     false,
		filepath.Dir(d.Path):           false,
		d.Join("sub", "..", "..", "x"): false,
	} {
		if got, err := d.Contains(path); err != nil || got != want {
			t.Errorf("Contains(%s) = %v, %v; want %v", path, got, err, want)
		}
	}

	outside := t.TempDir()
	link := d.Join("link")
	if err := os.Symlink(outside, link); err != nil {
		t.Logf("symbolic link not testable here: %v", err)
		return
	}
	if got, err := d.Contains(filepath.Join(link, "server.db")); err != nil || got {
		t.Errorf("path through a link leading outside: %v, %v", got, err)
	}
}
