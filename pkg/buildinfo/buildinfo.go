// Package buildinfo holds the version, commit and build time of a ZeroAggro
// binary and formats its --version line.
//
// Release builds set them with -ldflags (scripts/go-build-release.sh,
// docs/release.md):
//
//	-X github.com/zeroaggro/zeroaggro/pkg/buildinfo.Version=v1.2.3
//	-X github.com/zeroaggro/zeroaggro/pkg/buildinfo.Commit=<git sha>
//	-X github.com/zeroaggro/zeroaggro/pkg/buildinfo.BuiltAt=2026-12-20T15:30:00Z
//
// The cloud links this package through the public module, so the same flags
// apply to zeroaggro-cloud and zeroaggro-ops.
package buildinfo

import (
	"runtime"
	"strings"
	"time"
)

// Version is the release version (a v* tag), "dev" in local builds.
var Version = "dev"

// Commit is the git commit the binary was built from, "unknown" in local
// builds.
var Commit = "unknown"

// BuiltAt is when the binary was built, an RFC 3339 UTC time such as
// "2026-12-20T15:30:00Z" (the commit time in release builds, so builds stay
// reproducible); empty in local builds.
var BuiltAt = ""

// ShortCommitLen is how much of the commit Line and Info show.
const ShortCommitLen = 12

// ShortCommit is c cut to ShortCommitLen characters.
func ShortCommit(c string) string {
	if len(c) > ShortCommitLen {
		return c[:ShortCommitLen]
	}
	return c
}

// ParsedBuiltAt is BuiltAt as a UTC time; false when it is empty or not
// RFC 3339.
func ParsedBuiltAt() (time.Time, bool) {
	return parseBuiltAt(BuiltAt)
}

func parseBuiltAt(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, false
	}
	return t.UTC(), true
}

// Info is a running binary's build, as the operator dashboard shows it
// (zeroaggro-ops' /status and the cloud's Admin API GET /admin/v1/build
// share this wire shape).
type Info struct {
	Version string `json:"version"`
	// Commit is the short commit (ShortCommit).
	Commit string `json:"commit"`
	// BuiltAt is nil when the build did not set it (local builds) or set
	// something that is not RFC 3339.
	BuiltAt *time.Time `json:"built_at,omitempty"`
	// StartedAt is when this process started: the last update or restart
	// of the running service.
	StartedAt time.Time `json:"started_at"`
}

// Current is this binary's Info for a process that started at startedAt.
func Current(startedAt time.Time) Info {
	in := Info{Version: Version, Commit: ShortCommit(Commit), StartedAt: startedAt.UTC()}
	if t, ok := ParsedBuiltAt(); ok {
		in.BuiltAt = &t
	}
	return in
}

// Line is the --version output of the binary called name: its version,
// commit, platform and Go version, then details such as UIDetail.
//
//	zeroaggro-relay v1.2.3 (commit 0a1b2c3, linux/arm64, go1.27.4, ui embedded)
func Line(name string, details ...string) string {
	parts := append([]string{
		"commit " + ShortCommit(Commit),
		runtime.GOOS + "/" + runtime.GOARCH,
		runtime.Version(),
	}, details...)
	return name + " " + Version + " (" + strings.Join(parts, ", ") + ")"
}

// UIDetail is the Line detail of a binary that serves the dashboard: whether
// it embeds the build (-tags embedui) or serves the placeholder page.
func UIDetail(embedded bool) string {
	if embedded {
		return "ui embedded"
	}
	return "ui not embedded"
}
