package cli

import "runtime/debug"

// Version is the noglass version reported by --version, the agent and serve.
// Release builds via `make` set it with -ldflags; otherwise init() fills it
// from the module build info so `go install …@v0.3.0` (how dotfiles install
// noglass) reports v0.3.0 instead of a placeholder.
var Version = ""

func init() {
	if Version == "" {
		info, _ := debug.ReadBuildInfo()
		Version = versionFromBuildInfo(info)
	}
}

// versionFromBuildInfo prefers the module version (set by `go install
// module@version`), then the VCS revision of a local checkout build.
func versionFromBuildInfo(info *debug.BuildInfo) string {
	if info == nil {
		return "dev"
	}
	if v := info.Main.Version; v != "" && v != "(devel)" {
		return v
	}
	var rev string
	dirty := false
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if rev == "" {
		return "dev"
	}
	if len(rev) > 12 {
		rev = rev[:12]
	}
	v := "dev+" + rev
	if dirty {
		v += "-dirty"
	}
	return v
}
