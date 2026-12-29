package buildinfo

import (
	"encoding/json"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestLine(t *testing.T) {
	defer func(v, c string) { Version, Commit = v, c }(Version, Commit)
	Version, Commit = "v1.2.3", "0123456789abcdef0123"
	plat := runtime.GOOS + "/" + runtime.GOARCH + ", " + runtime.Version()
	for _, tc := range []struct {
		name    string
		details []string
		want    string
	}{
		{"no details", nil, "zeroaggro-agent v1.2.3 (commit 0123456789ab, " + plat + ")"},
		{"ui embedded", []string{UIDetail(true)}, "zeroaggro-agent v1.2.3 (commit 0123456789ab, " + plat + ", ui embedded)"},
		{"ui not embedded", []string{UIDetail(false)}, "zeroaggro-agent v1.2.3 (commit 0123456789ab, " + plat + ", ui not embedded)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Line("zeroaggro-agent", tc.details...); got != tc.want {
				t.Errorf("Line = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLineDefaults(t *testing.T) {
	want := "zeroaggro-relay dev (commit unknown, " + runtime.GOOS + "/" + runtime.GOARCH + ", " + runtime.Version() + ")"
	if got := Line("zeroaggro-relay"); got != want {
		t.Errorf("Line = %q, want %q", got, want)
	}
}

// The build time is not part of the --version line: release workflows
// check its prefix, and the time would make it differ between builds of
// one commit on different days.
func TestLineIgnoresBuiltAt(t *testing.T) {
	defer func(v, c, b string) { Version, Commit, BuiltAt = v, c, b }(Version, Commit, BuiltAt)
	Version, Commit, BuiltAt = "v1.2.3", "0123456789abcdef0123", "2026-12-20T15:30:00Z"
	want := "zeroaggro-ops v1.2.3 (commit 0123456789ab, " + runtime.GOOS + "/" + runtime.GOARCH + ", " + runtime.Version() + ")"
	if got := Line("zeroaggro-ops"); got != want {
		t.Errorf("Line = %q, want %q", got, want)
	}
}

func TestParsedBuiltAt(t *testing.T) {
	defer func(b string) { BuiltAt = b }(BuiltAt)
	for _, tc := range []struct {
		in   string
		want time.Time
		ok   bool
	}{
		{"", time.Time{}, false},
		{"2026-12-20T15:30:00Z", time.Date(2026, 12, 20, 15, 30, 0, 0, time.UTC), true},
		// An offset is accepted and normalized to UTC.
		{"2026-12-20T16:30:00+01:00", time.Date(2026, 12, 20, 15, 30, 0, 0, time.UTC), true},
		{"2026-12-20", time.Time{}, false},
		{"1766244600", time.Time{}, false},
		{"not a time", time.Time{}, false},
	} {
		BuiltAt = tc.in
		got, ok := ParsedBuiltAt()
		if ok != tc.ok || !got.Equal(tc.want) || (ok && got.Location() != time.UTC) {
			t.Errorf("ParsedBuiltAt(%q) = %v, %v; want %v, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestShortCommit(t *testing.T) {
	for in, want := range map[string]string{
		"":                     "",
		"unknown":              "unknown",
		"0123456789ab":         "0123456789ab",
		"0123456789abcdef0123": "0123456789ab",
	} {
		if got := ShortCommit(in); got != want {
			t.Errorf("ShortCommit(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCurrent(t *testing.T) {
	defer func(v, c, b string) { Version, Commit, BuiltAt = v, c, b }(Version, Commit, BuiltAt)
	start := time.Date(2026, 12, 20, 17, 10, 0, 0, time.FixedZone("CET", 3600))

	Version, Commit, BuiltAt = "v1.2.3", "0123456789abcdef0123", "2026-12-20T15:30:00Z"
	in := Current(start)
	built := time.Date(2026, 12, 20, 15, 30, 0, 0, time.UTC)
	if in.Version != "v1.2.3" || in.Commit != "0123456789ab" || in.BuiltAt == nil || !in.BuiltAt.Equal(built) ||
		!in.StartedAt.Equal(start) || in.StartedAt.Location() != time.UTC {
		t.Errorf("Current = %+v", in)
	}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"version":"v1.2.3","commit":"0123456789ab","built_at":"2026-12-20T15:30:00Z","started_at":"2026-12-20T16:10:00Z"}`; string(b) != want {
		t.Errorf("JSON = %s, want %s", b, want)
	}

	// A local build: no build time, and the field is left out.
	Version, Commit, BuiltAt = "dev", "unknown", ""
	in = Current(start)
	if in.BuiltAt != nil {
		t.Errorf("BuiltAt = %v, want nil", in.BuiltAt)
	}
	if b, _ := json.Marshal(in); strings.Contains(string(b), "built_at") {
		t.Errorf("JSON = %s, want no built_at", b)
	}
	// An unparseable value is treated like none.
	BuiltAt = "yesterday"
	if in := Current(start); in.BuiltAt != nil {
		t.Errorf("BuiltAt = %v for an unparseable value, want nil", in.BuiltAt)
	}
}
