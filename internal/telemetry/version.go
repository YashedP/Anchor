package telemetry

import (
	"runtime/debug"
	"sync"
)

const (
	unknownVersion = "unknown"
	// shortRevision is how much of a commit's hash names a build.
	shortRevision = 12
)

// buildVersion is set by the container build (Dockerfile):
// -ldflags "-X <module>/internal/telemetry.buildVersion=...", where <module> is
// what "go list -m" prints. The linker ignores a path that does not exist.
//
//nolint:gochecknoglobals // The linker can set nothing else.
var buildVersion string

// Version names the build this process runs: what the container build was given,
// else the commit Go stamped into the binary, else "unknown". It is
// service.version on traces and metrics; the start line of a server says it too.
//
//nolint:gochecknoglobals // Read once; the value cannot change while the process runs.
var Version = sync.OnceValue(func() string {
	if buildVersion != "" {
		return shorten(buildVersion)
	}

	info, ok := debug.ReadBuildInfo()
	if !ok {
		return unknownVersion
	}

	settings := map[string]string{}
	for _, setting := range info.Settings {
		settings[setting.Key] = setting.Value
	}

	revision := shorten(settings["vcs.revision"])

	switch {
	case revision == "":
		return unknownVersion
	case settings["vcs.modified"] == "true":
		return revision + "-modified"
	default:
		return revision
	}
})

// shorten cuts a full commit hash and leaves any other name alone.
func shorten(version string) string {
	const fullHash = 40
	if len(version) == fullHash {
		return version[:shortRevision]
	}

	return version
}
