package main

import (
	"strings"
	"testing"

	"github.com/zeroaggro/zeroaggro/pkg/buildinfo"
)

// The test binary is built without -tags embedui, so the relay reports the
// placeholder; the release workflow checks the embedui build's line.
func TestVersionLineReportsTheUI(t *testing.T) {
	defer func(v, c string) { buildinfo.Version, buildinfo.Commit = v, c }(buildinfo.Version, buildinfo.Commit)
	buildinfo.Version, buildinfo.Commit = "v1.2.3", "0123456789abcdef"
	got := versionLine()
	if !strings.HasPrefix(got, "zeroaggro-relay v1.2.3 (commit 0123456789ab, ") {
		t.Errorf("versionLine = %q: want the relay name, version and short commit first", got)
	}
	if !strings.HasSuffix(got, ", ui not embedded)") {
		t.Errorf("versionLine = %q: want it to end with the UI state of a build without embedui", got)
	}
}
