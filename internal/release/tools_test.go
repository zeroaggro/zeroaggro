package release_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/release"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

func updaterTools() []release.ToolConfig {
	return []release.ToolConfig{{Component: update.ComponentUpdater, Platforms: []string{"linux/amd64", "linux/arm64"}}}
}

// TestSignTools: configured tools land in tools[], hashed from the served
// bytes under the channel's artifact template, and never in artifacts[].
func TestSignTools(t *testing.T) {
	f := newFixture(t)
	f.cfg.Tools = updaterTools()
	c := f.commit("feat: updater")
	v := f.readyEdge(c)
	s := f.signer()
	env, err := s.Sign(ctx, edgeRequest(c))
	if err != nil {
		t.Fatal(err)
	}
	m, clientState := f.verify(env, update.ChannelEdge, update.State{})
	if len(m.Artifacts) != 6 {
		t.Fatalf("%d artifacts, want 6 (tools must not change them)", len(m.Artifacts))
	}
	for _, a := range m.Artifacts {
		if a.Component == update.ComponentUpdater {
			t.Fatalf("the updater is in artifacts[]: %+v", a)
		}
	}
	if len(m.Tools) != 2 {
		t.Fatalf("%d tools, want 2", len(m.Tools))
	}
	for _, arch := range []string{"amd64", "arm64"} {
		tool, ok := m.Tool(update.ComponentUpdater, "linux", arch)
		if !ok {
			t.Fatalf("no updater for linux/%s", arch)
		}
		file := release.ArtifactFileName(update.ComponentUpdater, v, "linux", arch)
		served := f.file(artifactPath(update.ChannelEdge, v, file))
		if tool.URL != f.srv.URL+artifactPath(update.ChannelEdge, v, file) ||
			tool.SHA256 != sha256Hex(served) || tool.Size != int64(len(served)) {
			t.Fatalf("tool %+v does not match the served %s", tool, file)
		}
	}
	if _, ok := payloadOf(t, env)["tools"].([]any); !ok {
		t.Fatal("no tools array in the payload")
	}

	// Refresh keeps the tools byte for byte.
	f.advance(time.Hour)
	env2, err := s.Refresh(ctx, update.ChannelEdge)
	if err != nil {
		t.Fatal(err)
	}
	m2, _ := f.verify(env2, update.ChannelEdge, clientState)
	if len(m2.Tools) != len(m.Tools) || m2.Tools[0] != m.Tools[0] || m2.Tools[1] != m.Tools[1] {
		t.Fatalf("refresh changed the tools: %+v", m2.Tools)
	}
}

// TestSignToolMissing: a configured tool that is not published fails the
// signing; nothing is stored.
func TestSignToolMissing(t *testing.T) {
	f := newFixture(t)
	f.cfg.Tools = updaterTools()
	c := f.commit("feat: updater")
	v := f.readyEdge(c)
	f.setFile(artifactPath(update.ChannelEdge, v, release.ArtifactFileName(update.ComponentUpdater, v, "linux", "arm64")), nil)
	if _, err := f.signer().Sign(ctx, edgeRequest(c)); err == nil || !strings.Contains(err.Error(), "zeroaggro-updater_") {
		t.Fatalf("err %v, want a missing updater artifact", err)
	}
	if _, err := os.Stat(filepath.Join(f.cfg.StateDir, "edge.json")); !os.IsNotExist(err) {
		t.Fatalf("state written after a failed signing: %v", err)
	}
}

func TestToolsConfig(t *testing.T) {
	cases := []struct {
		name  string
		tools []release.ToolConfig
		want  string
	}{
		{"agent", []release.ToolConfig{{Component: "agent", Platforms: []string{"linux/amd64"}}}, "is not updater"},
		{"unknown", []release.ToolConfig{{Component: "backup", Platforms: []string{"linux/amd64"}}}, "is not updater"},
		{"twice", append(updaterTools(), updaterTools()...), "appears twice"},
		{"no platforms", []release.ToolConfig{{Component: "updater"}}, "must not be empty"},
		{"windows", []release.ToolConfig{{Component: "updater", Platforms: []string{"windows/amd64"}}}, "is not linux"},
		{"bad platform", []release.ToolConfig{{Component: "updater", Platforms: []string{"linux"}}}, "is not os/arch"},
		{"duplicate platform", []release.ToolConfig{{Component: "updater", Platforms: []string{"linux/amd64", "linux/amd64"}}}, "appears twice"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.cfg.Tools = tc.tools
			_, err := release.New(f.cfg, release.Options{})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v, want %q", err, tc.want)
			}
		})
	}
}
