package app

import (
	"runtime/debug"
	"strings"
)

// A build is identified by the source revision it was built from. e-AmuseLink has no version number yet: one is
// assigned only when a public release is authorized.

// Revision and Modified are set by the packaging tool (go run ./tools/package) with
// -ldflags "-X github.com/StillJC/e-AmuseLink/internal/app.Revision=... -X ...Modified=true|false", because it builds
// from an exported copy of the source, which has no Git metadata. A go build in a Git checkout leaves them empty,
// and the revision Go records from the checkout is used instead.
var (
	Revision string // the full Git commit id
	Modified string // "true" when the source differed from Revision
)

// Source returns the Git commit the executable was built from, "" when no revision was recorded, and whether the
// source differed from that commit.
func Source() (revision string, modified bool) {
	if Revision != "" {
		return Revision, Modified == "true"
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "", false
	}
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			revision = s.Value
		case "vcs.modified":
			modified = s.Value == "true"
		}
	}
	return revision, modified
}

// BuildVersion names the build: the first 12 characters of its source revision, followed by "+modified" when the
// source differed from it, or "unknown revision" when none was recorded.
func BuildVersion() string {
	revision, modified := Source()
	revision = strings.TrimSpace(revision)
	if revision == "" {
		return "unknown revision"
	}
	if len(revision) > 12 {
		revision = revision[:12]
	}
	if modified {
		revision += "+modified"
	}
	return revision
}
