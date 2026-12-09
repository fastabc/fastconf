package fastconf

import (
	"runtime/debug"
	"sync"
)

const modulePath = "github.com/fastabc/fastconf"

var linkedVersion = sync.OnceValue(func() string {
	info, _ := debug.ReadBuildInfo()
	return versionFromBuildInfo(info)
})

// Version returns the version recorded for the FastConf module in the current
// executable. Untagged FastConf builds may report dev-<revision> (with a
// -dirty suffix when modified); a local module replacement without version
// metadata reports "dev". It does not report the host program's version.
func Version() string { return linkedVersion() }

func versionFromBuildInfo(info *debug.BuildInfo) string {
	if info == nil {
		return "dev"
	}
	if info.Main.Path == modulePath {
		if v := resolvedVersion(&info.Main); v != "dev" {
			return v
		}
		// Go's VCS build settings describe the main module, never a dependency.
		return developmentVersion(info.Settings)
	}
	for _, dep := range info.Deps {
		if dep != nil && dep.Path == modulePath {
			return resolvedVersion(dep)
		}
	}
	return "dev"
}

func resolvedVersion(mod *debug.Module) string {
	if mod.Replace != nil {
		// A local checkout or fork is not the original version requested.
		if mod.Replace.Path != modulePath {
			return "dev"
		}
		mod = mod.Replace
	}
	if mod.Version == "" || mod.Version == "(devel)" {
		return "dev"
	}
	return mod.Version
}

func developmentVersion(settings []debug.BuildSetting) string {
	var rev string
	var dirty bool
	for _, s := range settings {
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
	if dirty {
		return "dev-" + rev + "-dirty"
	}
	return "dev-" + rev
}
