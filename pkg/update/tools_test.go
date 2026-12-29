package update_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/zeroaggro/zeroaggro/pkg/update"
	"github.com/zeroaggro/zeroaggro/pkg/update/updatetest"
)

// updaterTool is a valid tools[] entry for the host updater.
func updaterTool(arch string) update.Artifact {
	return update.Artifact{
		Component: update.ComponentUpdater, OS: "linux", Arch: arch,
		URL:    "https://example.test/zeroaggro-updater_v1.2.3_linux_" + arch,
		SHA256: strings.Repeat("ef", 32),
		Size:   2048,
	}
}

// TestToolsSigned: tools[] is under the signature, round-trips, and Tool
// finds an entry by component and platform.
func TestToolsSigned(t *testing.T) {
	k := newKey(t)
	m := validManifest()
	m.Tools = []update.Artifact{updaterTool("amd64"), updaterTool("arm64")}
	got, _, err := update.Verify(sign(t, m, k), update.ChannelStable, trust(k), update.State{}, t0)
	checkErr(t, err, nil)
	if a, ok := got.Tool(update.ComponentUpdater, "linux", "arm64"); !ok || a != m.Tools[1] {
		t.Fatalf("Tool(updater, linux/arm64) = %+v, %v", a, ok)
	}
	if _, ok := got.Tool(update.ComponentUpdater, "windows", "amd64"); ok {
		t.Fatal("Tool found a platform the manifest does not have")
	}
	// The tool is not an artifact: agents and relays never see it there.
	if _, ok := got.Artifact(update.ComponentUpdater, "linux", "amd64"); ok {
		t.Fatal("the updater appears in Artifacts")
	}

	payload := marshal(t, m)
	env := signPayload(payload, k)
	env.Payload = base64.StdEncoding.EncodeToString(bytes.Replace(payload, []byte(strings.Repeat("ef", 32)), []byte(strings.Repeat("ee", 32)), 1))
	_, _, err = update.Verify(marshal(t, env), update.ChannelStable, trust(k), update.State{}, t0)
	checkErr(t, err, update.ErrInvalidSignature)
}

// TestToolsBytesUnchanged: a manifest without tools has no "tools" key, so
// its payload is the document the code before tools[] wrote (the old code
// itself checks this in TestOldClientAcceptsTools).
func TestToolsBytesUnchanged(t *testing.T) {
	m := validManifest()
	without := marshal(t, m)
	if bytes.Contains(without, []byte("tools")) {
		t.Fatalf("a manifest without tools writes the key: %s", without)
	}
	m.Tools = []update.Artifact{}
	if got := marshal(t, m); !bytes.Equal(got, without) {
		t.Fatalf("an empty tools list changes the bytes:\n got %s\nwant %s", got, without)
	}
}

// TestToolsRules: tools[] entries follow the artifact rules, are unique per
// (component, os, arch), never carry a component that has a field of its
// own, and an unknown tool component is accepted (a later tool must not
// make this code reject the manifest, the trap the field avoids).
func TestToolsRules(t *testing.T) {
	k := newKey(t)
	for _, tt := range []struct {
		name  string
		tools func() []update.Artifact
		want  error
	}{
		{"updater", func() []update.Artifact { return []update.Artifact{updaterTool("amd64")} }, nil},
		{"unknown tool", func() []update.Artifact {
			a := updaterTool("amd64")
			a.Component = "backup"
			return []update.Artifact{a, updaterTool("amd64")}
		}, nil},
		{"duplicate", func() []update.Artifact { return []update.Artifact{updaterTool("amd64"), updaterTool("amd64")} }, update.ErrInvalidManifest},
		{"agent as a tool", func() []update.Artifact {
			a := updaterTool("amd64")
			a.Component = update.ComponentAgent
			return []update.Artifact{a}
		}, update.ErrInvalidManifest},
		{"cloud as a tool", func() []update.Artifact {
			a := updaterTool("amd64")
			a.Component = update.ComponentCloud
			return []update.Artifact{a}
		}, update.ErrInvalidManifest},
		{"bad component", func() []update.Artifact {
			a := updaterTool("amd64")
			a.Component = "Updater"
			return []update.Artifact{a}
		}, update.ErrInvalidManifest},
		{"http url", func() []update.Artifact {
			a := updaterTool("amd64")
			a.URL = "http://example.test/u"
			return []update.Artifact{a}
		}, update.ErrInsecureURL},
		{"bad sha", func() []update.Artifact {
			a := updaterTool("amd64")
			a.SHA256 = strings.Repeat("EF", 32)
			return []update.Artifact{a}
		}, update.ErrInvalidManifest},
		{"zero size", func() []update.Artifact {
			a := updaterTool("amd64")
			a.Size = 0
			return []update.Artifact{a}
		}, update.ErrInvalidManifest},
		{"bad arch", func() []update.Artifact { return []update.Artifact{updaterTool("x86-64")} }, update.ErrInvalidManifest},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := validManifest()
			m.Tools = tt.tools()
			// Sign refuses what Verify refuses; check Verify on a payload
			// signed without Sign's checks.
			env := signPayload(marshal(t, m), k)
			_, _, err := update.Verify(marshal(t, env), update.ChannelStable, trust(k), update.State{}, t0)
			checkErr(t, err, tt.want)
			_, serr := update.Sign(m, k.priv)
			checkErr(t, serr, tt.want)
		})
	}
	// An updater in artifacts[] or images[] is what every deployed client
	// rejects, and this code still does.
	m := validManifest()
	a := updaterTool("amd64")
	m.Artifacts = append(m.Artifacts, a)
	_, err := update.Sign(m, k.priv)
	checkErr(t, err, update.ErrInvalidManifest)
}

// TestDownloadTool: Download takes a tools[] entry like an artifact.
func TestDownloadTool(t *testing.T) {
	feed := updatetest.New(t)
	data := bytes.Repeat([]byte("updater"), 1000)
	a := feed.AddArtifact("zeroaggro-updater_v1.2.3_linux_amd64", data)
	a.Component, a.OS, a.Arch = update.ComponentUpdater, "linux", "amd64"
	path, err := feedClient(t, feed, update.ChannelStable).Download(context.Background(), a, t.TempDir())
	checkErr(t, err, nil)
	if path == "" {
		t.Fatal("no path")
	}
}
