package logfile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRotationKeepsLogsBounded(t *testing.T) {
	dir := t.TempDir()
	w, err := Open(dir, "test", 1000, 2)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Repeat("x", 99) + "\n"
	for i := 0; i < 200; i++ {
		if _, err := w.Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	w.Close()

	entries, _ := os.ReadDir(dir)
	var names []string
	var total int64
	for _, e := range entries {
		info, _ := e.Info()
		names = append(names, e.Name())
		total += info.Size()
		if info.Size() > 1000 {
			t.Errorf("%s is %d bytes", e.Name(), info.Size())
		}
	}
	if strings.Join(names, ",") != "test.1.log,test.2.log,test.log" {
		t.Fatalf("files %v", names)
	}
	if total > 3000 {
		t.Fatalf("%d bytes kept", total)
	}
}

func TestLongWriteIsCut(t *testing.T) {
	dir := t.TempDir()
	w, err := Open(dir, "test", 1<<20, 1)
	if err != nil {
		t.Fatal(err)
	}
	n, err := w.Write([]byte(strings.Repeat("y", 100000)))
	w.Close()
	if err != nil || n != 100000 {
		t.Fatalf("%d %v", n, err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "test.log"))
	if len(b) > maxWrite+20 || !strings.HasSuffix(string(b), "[cut]\n") {
		t.Fatalf("%d bytes written", len(b))
	}
}

func TestWriteAfterClose(t *testing.T) {
	w, err := Open(t.TempDir(), "test", 1000, 1)
	if err != nil {
		t.Fatal(err)
	}
	w.Close()
	if _, err := w.Write([]byte("late\n")); err == nil {
		t.Fatal("write after close succeeded")
	}
}

// A rotation that cannot rename the old files is reported once, and messages keep being written to the current file
// instead of being lost.
func TestRotationFailureIsReportedAndLoggingContinues(t *testing.T) {
	dir := t.TempDir()
	w, err := Open(dir, "x", 100, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	var reported []error
	w.ReportErrors(func(err error) { reported = append(reported, err) })

	// x.1.log is a folder with a file in it: it can be neither removed nor replaced by a rename.
	blocker := filepath.Join(dir, "x.1.log")
	if err := os.Mkdir(blocker, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blocker, "f"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	line := strings.Repeat("a", 59) + "\n"
	for i := 0; i < 5; i++ {
		if _, err := w.Write([]byte(line)); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
	}
	if len(reported) != 1 || !strings.Contains(reported[0].Error(), "could not be rotated") {
		t.Fatalf("reported %v", reported)
	}
	b, err := os.ReadFile(filepath.Join(dir, "x.log"))
	if err != nil || len(b) != 5*len(line) {
		t.Fatalf("current file holds %d bytes (%v)", len(b), err)
	}

	// Once rotation works again, the failure state clears and a new failure would be reported again.
	os.RemoveAll(blocker)
	if _, err := w.Write([]byte(line)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(blocker); err != nil {
		t.Fatalf("rotation did not resume: %v", err)
	}
}
