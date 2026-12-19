package app

import "testing"

// The packaging tool's revision wins over Go's recorded VCS information, and names the build.
func TestBuildVersionFromPackagedRevision(t *testing.T) {
	saved, savedM := Revision, Modified
	defer func() { Revision, Modified = saved, savedM }()

	Revision, Modified = "cf7db0d55152ec2fcdd709036100766f2c91d69e", "false"
	if got := BuildVersion(); got != "cf7db0d55152" {
		t.Errorf("clean: %q", got)
	}
	if r, m := Source(); r != Revision || m {
		t.Errorf("Source: %q %v", r, m)
	}
	Modified = "true"
	if got := BuildVersion(); got != "cf7db0d55152+modified" {
		t.Errorf("modified: %q", got)
	}
	// Test binaries record no VCS revision.
	Revision, Modified = "", ""
	if got := BuildVersion(); got != "unknown revision" {
		t.Errorf("none: %q", got)
	}
}
