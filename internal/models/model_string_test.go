package models

import "testing"

func TestModelString(t *testing.T) {
	m := ModelString("D40:J:A:B:2004082500")
	if !m.Valid() || m.Model() != "D40" || m.Dest() != "J" || m.Spec() != "A" || m.Rev() != "B" {
		t.Fatalf("%q: %v %q %q %q %q", m, m.Valid(), m.Model(), m.Dest(), m.Spec(), m.Rev())
	}
	if s := ModelString("D40:*:*:*"); !s.Valid() || s.Model() != "D40" {
		t.Fatal("service pattern")
	}
	for _, bad := range []ModelString{"", "D40", "D40:J:A"} {
		if bad.Valid() || bad.Model() != "" || bad.Rev() != "" {
			t.Fatalf("%q accepted", bad)
		}
	}
}
