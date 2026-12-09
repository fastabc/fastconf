package fastconf

import (
	"runtime/debug"
	"testing"
)

func TestVersionFromBuildInfo(t *testing.T) {
	const release = "v1.8.0"
	host := debug.Module{Path: "example.org/application", Version: "v9.0.0"}
	fastconf := debug.Module{Path: modulePath, Version: release}
	local := fastconf
	local.Replace = &debug.Module{Path: "../fastconf"}
	fork := fastconf
	fork.Replace = &debug.Module{Path: "example.org/fastconf-fork", Version: "v1.9.0"}
	replaced := fastconf
	replaced.Replace = &debug.Module{Path: modulePath, Version: "v1.8.1"}
	revision := debug.BuildSetting{Key: "vcs.revision", Value: "240d6ef123456789"}
	modified := debug.BuildSetting{Key: "vcs.modified", Value: "true"}
	source := debug.Module{Path: modulePath, Version: "(devel)"}

	tests := []struct {
		name string
		info *debug.BuildInfo
		want string
	}{
		{"missing", nil, "dev"},
		{"empty", &debug.BuildInfo{}, "dev"},
		{"host only", &debug.BuildInfo{Main: host}, "dev"},
		{"source", &debug.BuildInfo{Main: source}, "dev"},
		{"our source revision", &debug.BuildInfo{Main: source, Settings: []debug.BuildSetting{revision}}, "dev-240d6ef12345"},
		{"our dirty source revision", &debug.BuildInfo{Main: source, Settings: []debug.BuildSetting{revision, modified}}, "dev-240d6ef12345-dirty"},
		{"FastConf executable", &debug.BuildInfo{Main: fastconf}, release},
		{"imported library", &debug.BuildInfo{Main: host, Deps: []*debug.Module{nil, &fastconf}}, release},
		{"local replacement must not report host revision", &debug.BuildInfo{Main: host, Deps: []*debug.Module{&local}, Settings: []debug.BuildSetting{revision}}, "dev"},
		{"fork replacement", &debug.BuildInfo{Main: host, Deps: []*debug.Module{&fork}}, "dev"},
		{"same module replacement", &debug.BuildInfo{Main: host, Deps: []*debug.Module{&replaced}}, "v1.8.1"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := versionFromBuildInfo(tc.info); got != tc.want {
				t.Fatalf("versionFromBuildInfo: got %q, want %q", got, tc.want)
			}
		})
	}
}
