package app

import (
	"strings"
	"testing"

	"github.com/StillJC/e-AmuseLink/internal/models"
)

// The tracker keeps a source ID only in the PCBID form games send, and a model only in its protocol form, so a
// request cannot make it hold arbitrary text; it never holds more than maxCabinets entries.
func TestCabinetIdentitiesAreBounded(t *testing.T) {
	tr := newCabinetTracker()
	long := strings.Repeat("A", 1<<20)
	tr.RequestHandled(models.ModelString("C39:J:A:A:2004000000"), "0140010203040506070B", "", "services.get", true)
	tr.RequestHandled(models.ModelString("C39:J:A:A:"+long), long, "", "services.get", true)
	tr.RequestHandled(models.ModelString("C39:J:A:A"), "TAROYAMADA-86420", "", "services.get", true)
	tr.RequestHandled(models.ModelString(long+":J:A:A"), "0140010203040506070b", "", "services.get", false)

	got := map[string]Cabinet{}
	for _, c := range tr.snapshot() {
		got[c.Model+" "+c.SourceID] = c
		if len(c.Model) > len("unrecognized model") || len(c.SourceID) > 20 {
			t.Errorf("unbounded entry %.40q %.40q", c.Model, c.SourceID)
		}
	}
	if c, ok := got["C39:J:A:A 0140010203040506070B"]; !ok || c.Requests != 1 {
		t.Errorf("PCBID entry %+v", got)
	}
	// Requests with other source IDs count toward one entry per model, without the ID.
	if c, ok := got["C39:J:A:A "]; !ok || c.Requests != 2 {
		t.Errorf("non-PCBID entry %+v", got)
	}
	if c, ok := got["unrecognized model "]; !ok || c.Failures != 1 {
		t.Errorf("unrecognized model entry %+v", got)
	}

	for i := 0; i < 3*maxCabinets; i++ {
		tr.RequestHandled(models.ModelString("C39:J:A:A"), "0140"+strings.Repeat("0", 12)+strings.ToUpper(hex4(i)), "", "x", true)
	}
	if n := len(tr.snapshot()); n != maxCabinets {
		t.Errorf("%d cabinets kept", n)
	}
}

func hex4(i int) string {
	const digits = "0123456789abcdef"
	return string([]byte{digits[i>>12&15], digits[i>>8&15], digits[i>>4&15], digits[i&15]})
}
