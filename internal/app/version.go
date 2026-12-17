package app

import "runtime/debug"

// Version is set at build time with -ldflags "-X github.com/StillJC/e-AmuseLink/internal/app.Version=...".
var Version = "dev"

// BuildVersion is Version with the source revision the executable was built from, when Go recorded one.
func BuildVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return Version
	}
	var revision, modified string
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			revision = s.Value
		case "vcs.modified":
			modified = s.Value
		}
	}
	if revision == "" {
		return Version
	}
	if len(revision) > 12 {
		revision = revision[:12]
	}
	if modified == "true" {
		revision += "+modified"
	}
	return Version + " (" + revision + ")"
}
