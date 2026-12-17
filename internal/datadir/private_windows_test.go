package datadir

import (
	"path/filepath"
	"strings"
	"testing"
)

// A data folder e-AmuseLink makes is open only to the user, SYSTEM and Administrators, and does not inherit its
// parent's access; one that existed before is left as it was, and a broad grant on it is warned about.
func TestPrivateFoldersOnWindows(t *testing.T) {
	parent := t.TempDir()
	// The parent lets everyone read, as C:\Games or a shared folder might.
	shared := filepath.Join(parent, "shared")
	sid, err := currentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	if err := mkdirWithDescriptor(shared, "D:(A;OICI;FA;;;SY)(A;OICI;FR;;;WD)(A;OICI;FA;;;BA)(A;OICI;FA;;;"+sid+")"); err != nil {
		t.Fatal(err)
	}
	if who, err := exposure(shared); err != nil || who != "Everyone" {
		t.Fatalf("shared folder: %q %v", who, err)
	}

	dir := filepath.Join(shared, "data")
	d, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if len(d.Created) != 3 {
		t.Fatalf("created %v", d.Created)
	}
	if _, err := d.CreateConfig("x: 1\n"); err != nil {
		t.Fatal(err)
	}
	for _, p := range append(d.Created, d.Join(ConfigFile)) {
		if who, err := exposure(p); err != nil || who != "" {
			t.Errorf("%s readable by %q (%v)", p, who, err)
		}
	}
	if w := PrivacyWarnings(dir); len(w) != 0 {
		t.Errorf("warnings for a private folder: %q", w)
	}

	// The existing shared folder is not changed, and is warned about.
	if who, _ := exposure(shared); who != "Everyone" {
		t.Errorf("existing folder's access changed: %q", who)
	}
	w := PrivacyWarnings(shared)
	if len(w) != 1 || !strings.Contains(w[0], "Everyone") {
		t.Errorf("warnings %q", w)
	}

	// The current user can use the private folder: a second Open is refused only by the lock.
	if _, err := Open(dir); err == nil || !strings.Contains(err.Error(), "in use") {
		t.Errorf("second open: %v", err)
	}
}

func TestBroadAccess(t *testing.T) {
	cases := map[string]string{
		"D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;S-1-5-21-1-2-3-1001)": "",
		"D:AI(A;OICIID;0x1200a9;;;BU)(A;OICIID;FA;;;SY)":                       "Users",
		"D:(A;;0x100000;;;WD)":             "", // synchronize only
		"D:(D;;FA;;;WD)(A;;CC;;;AU)":       "Authenticated Users",
		"D:(A;OICIIO;GA;;;BU)(A;;FR;;;WD)": "Users, Everyone",
	}
	for sddl, want := range cases {
		if got := broadAccess(sddl); got != want {
			t.Errorf("%s: got %q, want %q", sddl, got, want)
		}
	}
}
