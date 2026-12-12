package cli

import (
	"runtime/debug"
	"testing"
)

func TestVersionFromBuildInfo(t *testing.T) {
	cases := []struct {
		name string
		info *debug.BuildInfo
		want string
	}{
		{"no build info", nil, "dev"},
		{"go install @tag", &debug.BuildInfo{Main: debug.Module{Version: "v0.3.0"}}, "v0.3.0"},
		{"go install @latest untagged", &debug.BuildInfo{Main: debug.Module{Version: "v0.0.0-20261212010000-5d4da4b594a3"}}, "v0.0.0-20261212010000-5d4da4b594a3"},
		{"checkout build", &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}, Settings: []debug.BuildSetting{
			{Key: "vcs.revision", Value: "5d4da4b594a31db9d3c78cdf8bad374cc1d18215"}, {Key: "vcs.modified", Value: "true"}}}, "dev+5d4da4b594a3-dirty"},
		{"devel without vcs", &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}}, "dev"},
	}
	for _, c := range cases {
		if got := versionFromBuildInfo(c.info); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
