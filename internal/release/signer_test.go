package release_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/release"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

func TestSignEdge(t *testing.T) {
	f := newFixture(t)
	c := f.commit("feat: something")
	v := f.readyEdge(c)
	if want := "v0.1.0-edge.2.g" + c[:7]; v != want {
		t.Fatalf("edge version %s, want %s", v, want)
	}

	env, err := f.signer().Sign(ctx, edgeRequest(c))
	if err != nil {
		t.Fatal(err)
	}
	m, _ := f.verify(env, update.ChannelEdge, update.State{})
	if m.Version != v || m.Commit != c || m.Channel != update.ChannelEdge {
		t.Fatalf("manifest %s %s %s", m.Channel, m.Version, m.Commit)
	}
	if m.Protocol != (update.ProtocolCompat{Version: 2, MinSupported: 1}) {
		t.Fatalf("protocol %+v (test-file constant must be ignored)", m.Protocol)
	}
	if m.SecurityForced || m.MinUpdateFrom != "" {
		t.Fatalf("no trailers, got %v %q", m.SecurityForced, m.MinUpdateFrom)
	}
	if m.ReleaseNotesURL != "https://git.example/"+testRepo+"/commit/"+c {
		t.Fatalf("release notes %s", m.ReleaseNotesURL)
	}
	if !m.IssuedAt.Equal(f.clock()) || m.ExpiresAt.Sub(m.IssuedAt) != 30*24*time.Hour {
		t.Fatalf("issued %s expires %s", m.IssuedAt, m.ExpiresAt)
	}
	if m.Serial != uint64(f.clock().Unix()) {
		t.Fatalf("serial %d, want unix seconds %d", m.Serial, f.clock().Unix())
	}
	if len(m.Artifacts) != 6 {
		t.Fatalf("%d artifacts, want 6", len(m.Artifacts))
	}
	for _, a := range m.Artifacts {
		file := release.ArtifactFileName(a.Component, v, a.OS, a.Arch)
		served := f.file(artifactPath(update.ChannelEdge, v, file))
		if a.URL != f.srv.URL+artifactPath(update.ChannelEdge, v, file) {
			t.Errorf("url %s", a.URL)
		}
		if a.SHA256 != sha256Hex(served) || a.Size != int64(len(served)) {
			t.Errorf("%s: sha256/size %s/%d do not match the served bytes", file, a.SHA256, a.Size)
		}
		if (a.OS == "windows") != strings.HasSuffix(file, ".exe") {
			t.Errorf("file name %s", file)
		}
	}
	relay, ok := m.Image(update.ComponentRelay)
	if !ok || relay.Repository != f.host+"/finalfactory/zeroaggro-relay" || relay.Tag != v ||
		relay.Digest != "sha256:"+sha256Hex(f.manifestBody("finalfactory/zeroaggro-relay", v)) ||
		strings.Join(relay.Platforms, ",") != "linux/amd64,linux/arm64" {
		t.Fatalf("relay image %+v", relay)
	}
	cloud, ok := m.Image(update.ComponentCloud)
	if !ok || cloud.Repository != "" || cloud.Digest != "sha256:"+sha256Hex(f.manifestBody("private/zeroaggro-cloud", v)) ||
		strings.Join(cloud.Platforms, ",") != "linux/amd64" {
		t.Fatalf("cloud image %+v (repository must be omitted)", cloud)
	}
	if _, ok := payloadOf(t, env)["images"].([]any)[1].(map[string]any)["repository"]; ok {
		t.Fatal("the cloud image's repository key is in the payload")
	}
	if _, ok := payloadOf(t, env)["tools"]; ok || m.Tools != nil {
		t.Fatal("no tools configured, but the payload has a tools key")
	}
	if _, err := os.Stat(filepath.Join(f.cfg.StateDir, "edge.json")); err != nil {
		t.Fatalf("state not written: %v", err)
	}
}

func TestSignStable(t *testing.T) {
	f := newFixture(t)
	c := f.commit("feat: release me")
	f.tag("v1.2.0", c, "zeroaggro v1.2.0\n\nNotes.\n\nSecurity-Forced: true\nMin-Update-From: v1.1.0\n")
	f.ci(c, "success")
	f.publish(update.ChannelStable, "v1.2.0")

	env, err := f.signer().Sign(ctx, stableRequest("v1.2.0"))
	if err != nil {
		t.Fatal(err)
	}
	m, _ := f.verify(env, update.ChannelStable, update.State{})
	if m.Version != "v1.2.0" || m.Commit != c {
		t.Fatalf("manifest %s %s", m.Version, m.Commit)
	}
	if !m.SecurityForced || m.MinUpdateFrom != "v1.1.0" {
		t.Fatalf("trailers not carried: %v %q", m.SecurityForced, m.MinUpdateFrom)
	}
	if m.ReleaseNotesURL != "https://git.example/"+testRepo+"/releases/tag/v1.2.0" {
		t.Fatalf("release notes %s", m.ReleaseNotesURL)
	}
	a, _ := m.Artifact(update.ComponentAgent, "linux", "amd64")
	if !strings.HasPrefix(a.URL, f.srv.URL+"/stable/v1.2.0/zeroaggro-agent_v1.2.0_linux_amd64") {
		t.Fatalf("stable artifact url %s", a.URL)
	}
}

func TestSignEdgeTrailersFromCommitMessage(t *testing.T) {
	f := newFixture(t)
	c := f.commit("fix: hole\n\nSecurity-Forced: true\n\nReviewed-on: https://git.example/pr/1")
	f.readyEdge(c)
	env, err := f.signer().Sign(ctx, edgeRequest(c))
	if err != nil {
		t.Fatal(err)
	}
	if m, _ := f.verify(env, update.ChannelEdge, update.State{}); !m.SecurityForced {
		t.Fatal("Security-Forced from the commit message was dropped")
	}
}

func TestSignRefuses(t *testing.T) {
	cases := []struct {
		name  string
		setup func(f *fixture) release.Request
		want  string
	}{
		{"commit not on main", func(f *fixture) release.Request {
			f.git("checkout", "--quiet", "-b", "side")
			c := f.commit("side work")
			f.git("checkout", "--quiet", "main")
			f.readyEdge(c)
			return edgeRequest(c)
		}, "not on main"},
		{"unknown commit", func(f *fixture) release.Request {
			return edgeRequest(strings.Repeat("ab", 20))
		}, "not on main"},
		{"tag not on main", func(f *fixture) release.Request {
			f.git("checkout", "--quiet", "-b", "side")
			c := f.commit("side work")
			f.git("checkout", "--quiet", "main")
			f.tag("v1.0.0", c, "side release")
			f.ci(c, "success")
			f.publish(update.ChannelStable, "v1.0.0")
			return stableRequest("v1.0.0")
		}, "not on main"},
		{"lightweight tag", func(f *fixture) release.Request {
			c := f.commit("x")
			f.git("tag", "v1.0.0", c)
			f.ci(c, "success")
			f.publish(update.ChannelStable, "v1.0.0")
			return stableRequest("v1.0.0")
		}, "lightweight"},
		{"missing tag", func(f *fixture) release.Request { return stableRequest("v9.9.9") }, "not found"},
		{"pre-release tag", func(f *fixture) release.Request {
			c := f.commit("x")
			f.tag("v1.0.0-rc.1", c, "rc")
			return stableRequest("v1.0.0-rc.1")
		}, "without pre-release"},
		{"ci pending", func(f *fixture) release.Request {
			c := f.commit("x")
			f.readyEdge(c)
			f.ci(c, "pending")
			return edgeRequest(c)
		}, `"pending", not success`},
		{"ci failed", func(f *fixture) release.Request {
			c := f.commit("x")
			f.readyEdge(c)
			f.ci(c, "failure")
			return edgeRequest(c)
		}, `"failure", not success`},
		{"ci missing", func(f *fixture) release.Request {
			c := f.commit("x")
			f.readyEdge(c)
			f.mu.Lock()
			delete(f.statuses, c)
			f.mu.Unlock()
			return edgeRequest(c)
		}, "no \"ci / gate\" status"},
		{"ci lookalike context", func(f *fixture) release.Request {
			c := f.commit("x")
			f.readyEdge(c)
			f.mu.Lock()
			f.statuses[c] = []map[string]string{{"context": "ci / gateway (push)", "status": "success"}}
			f.mu.Unlock()
			return edgeRequest(c)
		}, "no \"ci / gate\" status"},
		{"missing artifact", func(f *fixture) release.Request {
			c := f.commit("x")
			v := f.readyEdge(c)
			f.setFile(artifactPath(update.ChannelEdge, v, release.ArtifactFileName("relay", v, "windows", "amd64")), nil)
			return edgeRequest(c)
		}, "artifact missing"},
		{"empty artifact", func(f *fixture) release.Request {
			c := f.commit("x")
			v := f.readyEdge(c)
			f.setFile(artifactPath(update.ChannelEdge, v, release.ArtifactFileName("agent", v, "linux", "arm64")), []byte{})
			return edgeRequest(c)
		}, "is empty"},
		{"missing image", func(f *fixture) release.Request {
			c := f.commit("x")
			v := f.readyEdge(c)
			f.mu.Lock()
			delete(f.manifests, "/v2/private/zeroaggro-cloud/manifests/"+v)
			f.mu.Unlock()
			return edgeRequest(c)
		}, "missing"},
		{"missing image platform", func(f *fixture) release.Request {
			c := f.commit("x")
			v := f.readyEdge(c)
			f.setIndex("finalfactory/zeroaggro-relay", v, []string{"linux/amd64", "unknown/unknown"})
			return edgeRequest(c)
		}, "lacks platform linux/arm64"},
		{"single manifest wrong platform", func(f *fixture) release.Request {
			c := f.commit("x")
			v := f.readyEdge(c)
			f.setSingle("private/zeroaggro-cloud", v, "linux", "arm64")
			return edgeRequest(c)
		}, "lacks platform linux/amd64"},
		{"digest header mismatch", func(f *fixture) release.Request {
			c := f.commit("x")
			v := f.readyEdge(c)
			f.mu.Lock()
			f.digestHeader["/v2/finalfactory/zeroaggro-relay/manifests/"+v] = "sha256:" + strings.Repeat("0", 64)
			f.mu.Unlock()
			return edgeRequest(c)
		}, "does not match the manifest bytes"},
		{"malformed trailer", func(f *fixture) release.Request {
			c := f.commit("x\n\nSecurity-Forced: yes")
			f.readyEdge(c)
			return edgeRequest(c)
		}, "Security-Forced must be true or false"},
		{"min update from newer than version", func(f *fixture) release.Request {
			c := f.commit("x\n\nMin-Update-From: v5.0.0")
			f.readyEdge(c)
			return edgeRequest(c)
		}, "min_update_from"},
		{"no protocol constants", func(f *fixture) release.Request {
			f.write("public/pkg/protocol/batch.go", "package protocol\n\nconst Version = 2\n")
			c := f.commit("x")
			f.readyEdge(c)
			return edgeRequest(c)
		}, "not both found"},
		{"protocol constant not a literal", func(f *fixture) release.Request {
			f.write("public/pkg/protocol/batch.go", "package protocol\n\nconst Version = 1 + 1\n\nconst MinSupportedVersion = 1\n")
			c := f.commit("x")
			f.readyEdge(c)
			return edgeRequest(c)
		}, "not an integer literal"},
		{"protocol constant twice", func(f *fixture) release.Request {
			f.write("public/pkg/protocol/other.go", "//go:build windows\n\npackage protocol\n\nconst Version = 3\n")
			c := f.commit("x")
			f.readyEdge(c)
			return edgeRequest(c)
		}, "more than once"},
		{"no keys", func(f *fixture) release.Request {
			c := f.commit("x")
			f.readyEdge(c)
			f.cfg.KeysDir = f.t.TempDir()
			return edgeRequest(c)
		}, "1 to 4 *.key files"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			req := tc.setup(f)
			env, err := f.signer().Sign(ctx, req)
			if err == nil {
				t.Fatalf("signed: %s", env)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q, want it to contain %q", err, tc.want)
			}
			if errors.Is(err, release.ErrSuperseded) {
				t.Fatalf("refusal must not look like a skip: %v", err)
			}
			if _, serr := os.Stat(filepath.Join(f.cfg.StateDir, string(req.Channel)+".json")); serr == nil {
				t.Fatal("a refused request wrote state")
			}
		})
	}
}

func TestSignHashesWhatItDownloads(t *testing.T) {
	f := newFixture(t)
	c := f.commit("x")
	v := f.readyEdge(c)
	s := f.signer()
	env1, err := s.Sign(ctx, edgeRequest(c))
	if err != nil {
		t.Fatal(err)
	}
	file := release.ArtifactFileName("agent", v, "linux", "amd64")
	f.built[file] = []byte("rebuilt agent bytes")
	f.setFile(artifactPath(update.ChannelEdge, v, file), f.built[file])
	f.advance(time.Minute)
	env2, err := s.Sign(ctx, edgeRequest(c))
	if err != nil {
		t.Fatal(err)
	}
	m1, st := f.verify(env1, update.ChannelEdge, update.State{})
	m2, _ := f.verify(env2, update.ChannelEdge, st)
	a1, _ := m1.Artifact("agent", "linux", "amd64")
	a2, _ := m2.Artifact("agent", "linux", "amd64")
	if a2.SHA256 != sha256Hex([]byte("rebuilt agent bytes")) || a2.SHA256 == a1.SHA256 || a2.Size != int64(len("rebuilt agent bytes")) {
		t.Fatalf("re-sign hashed %s/%d, want the newly served bytes", a2.SHA256, a2.Size)
	}
}

func TestSignOrder(t *testing.T) {
	t.Run("older version is superseded", func(t *testing.T) {
		f := newFixture(t)
		c1 := f.commit("one")
		c2 := f.commit("two")
		f.readyEdge(c1)
		f.readyEdge(c2)
		s := f.signer()
		if _, err := s.Sign(ctx, edgeRequest(c2)); err != nil {
			t.Fatal(err)
		}
		_, err := s.Sign(ctx, edgeRequest(c1))
		if !errors.Is(err, release.ErrSuperseded) {
			t.Fatalf("got %v, want ErrSuperseded", err)
		}
	})
	t.Run("re-run of the same commit gets a higher serial", func(t *testing.T) {
		f := newFixture(t)
		c := f.commit("one")
		f.readyEdge(c)
		s := f.signer()
		env1, err := s.Sign(ctx, edgeRequest(c))
		if err != nil {
			t.Fatal(err)
		}
		env2, err := s.Sign(ctx, edgeRequest(c)) // same clock second
		if err != nil {
			t.Fatal(err)
		}
		m1, st := f.verify(env1, update.ChannelEdge, update.State{})
		m2, _ := f.verify(env2, update.ChannelEdge, st)
		if m2.Serial != m1.Serial+1 || m2.Version != m1.Version {
			t.Fatalf("serials %d then %d", m1.Serial, m2.Serial)
		}
	})
	t.Run("same version for another commit is refused", func(t *testing.T) {
		f := newFixture(t)
		c1 := f.commit("one")
		f.tag("v1.0.0", c1, "release")
		f.ci(c1, "success")
		f.publish(update.ChannelStable, "v1.0.0")
		s := f.signer()
		if _, err := s.Sign(ctx, stableRequest("v1.0.0")); err != nil {
			t.Fatal(err)
		}
		c2 := f.commit("two")
		f.git("tag", "-d", "v1.0.0")
		f.tag("v1.0.0", c2, "moved release")
		f.ci(c2, "success")
		_, err := s.Sign(ctx, stableRequest("v1.0.0"))
		if err == nil || errors.Is(err, release.ErrSuperseded) || !strings.Contains(err.Error(), "already signed for commit") {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("older commit with a newer edge version is refused", func(t *testing.T) {
		// A stable tag on an older commit raises the edge version of every
		// commit after it, also of commits older than the last signed one.
		f := newFixture(t)
		c1 := f.commit("one")
		c2 := f.commit("two")
		c3 := f.commit("three: the fix")
		signed := f.readyEdge(c3)
		s := f.signer()
		if _, err := s.Sign(ctx, edgeRequest(c3)); err != nil {
			t.Fatal(err)
		}
		f.tag("v0.5.0", c1, "release")
		v := f.readyEdge(c2)
		if mustVersion(t, v).Compare(mustVersion(t, signed)) <= 0 {
			t.Fatalf("setup: %s is not newer than %s", v, signed)
		}
		_, err := s.Sign(ctx, edgeRequest(c2))
		if err == nil || errors.Is(err, release.ErrSuperseded) || !strings.Contains(err.Error(), "does not descend") {
			t.Fatalf("got %v, want a rollback refusal", err)
		}
	})
	t.Run("commit off the last signed line is refused", func(t *testing.T) {
		// side is merged into main later, so its commits are on main but
		// do not contain the signed commit.
		f := newFixture(t)
		base := f.git("rev-parse", "HEAD")
		c2 := f.commit("main two")
		f.readyEdge(c2)
		s := f.signer()
		if _, err := s.Sign(ctx, edgeRequest(c2)); err != nil {
			t.Fatal(err)
		}
		f.git("checkout", "--quiet", "-b", "side", base)
		f.commit("side one")
		side := f.commit("side two")
		f.git("checkout", "--quiet", "main")
		f.git("merge", "--quiet", "--no-ff", "-s", "ours", "-m", "merge side", "side") // both touch counter.txt
		f.readyEdge(side)
		_, err := s.Sign(ctx, edgeRequest(side))
		if err == nil || errors.Is(err, release.ErrSuperseded) || !strings.Contains(err.Error(), "does not descend") {
			t.Fatalf("got %v, want a rollback refusal", err)
		}
	})
	t.Run("newer stable tag on an older commit is refused", func(t *testing.T) {
		f := newFixture(t)
		c1 := f.commit("one")
		c2 := f.commit("two")
		f.tag("v1.0.0", c2, "r1")
		f.tag("v1.1.0", c1, "r2 on an older commit")
		for _, c := range []string{c1, c2} {
			f.ci(c, "success")
		}
		f.publish(update.ChannelStable, "v1.0.0")
		f.publish(update.ChannelStable, "v1.1.0")
		s := f.signer()
		if _, err := s.Sign(ctx, stableRequest("v1.0.0")); err != nil {
			t.Fatal(err)
		}
		_, err := s.Sign(ctx, stableRequest("v1.1.0"))
		if err == nil || errors.Is(err, release.ErrSuperseded) || !strings.Contains(err.Error(), "does not descend") {
			t.Fatalf("got %v, want a rollback refusal", err)
		}
	})
	t.Run("newer stable after older", func(t *testing.T) {
		f := newFixture(t)
		c1 := f.commit("one")
		f.tag("v1.0.0", c1, "r1")
		c2 := f.commit("two")
		f.tag("v1.1.0", c2, "r2")
		for _, c := range []string{c1, c2} {
			f.ci(c, "success")
		}
		f.publish(update.ChannelStable, "v1.0.0")
		f.publish(update.ChannelStable, "v1.1.0")
		s := f.signer()
		if _, err := s.Sign(ctx, stableRequest("v1.1.0")); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Sign(ctx, stableRequest("v1.0.0")); !errors.Is(err, release.ErrSuperseded) {
			t.Fatalf("got %v, want ErrSuperseded", err)
		}
	})
}

// liveFeed signs m with key and serves it as the live feed.
func (f *fixture) liveFeed(m update.Manifest, key ed25519.PrivateKey) {
	f.t.Helper()
	env, err := update.Sign(m, key)
	if err != nil {
		f.t.Fatal(err)
	}
	f.setFile("/feed/"+string(m.Channel)+".json", env)
}

func (f *fixture) signerKey() ed25519.PrivateKey {
	f.t.Helper()
	k, err := release.ReadKeyFile(filepath.Join(f.cfg.KeysDir, "current.key"))
	if err != nil {
		f.t.Fatal(err)
	}
	return k
}

func feedManifest(f *fixture, version, commit string, serial uint64, issued time.Time) update.Manifest {
	return update.Manifest{
		ManifestVersion: 1,
		Channel:         update.ChannelEdge,
		Serial:          serial,
		IssuedAt:        issued,
		ExpiresAt:       issued.Add(30 * 24 * time.Hour),
		Version:         version,
		Commit:          commit,
		Protocol:        update.ProtocolCompat{Version: 1, MinSupported: 1},
		Artifacts: []update.Artifact{{
			Component: "agent", OS: "linux", Arch: "amd64",
			URL: "https://example.invalid/a", SHA256: strings.Repeat("a", 64), Size: 1,
		}},
	}
}

func TestSignAdoptsLiveFeed(t *testing.T) {
	t.Run("serial floor", func(t *testing.T) {
		f := newFixture(t)
		old := f.commit("zero")
		c := f.commit("one")
		f.readyEdge(c)
		floor := uint64(f.clock().Unix()) + 5000 // a signer whose clock ran ahead
		f.liveFeed(feedManifest(f, "v0.0.1-edge.1.g"+old[:7], old, floor, f.clock().Add(-time.Hour)), f.signerKey())
		env, err := f.signer().Sign(ctx, edgeRequest(c))
		if err != nil {
			t.Fatal(err)
		}
		if m, _ := f.verify(env, update.ChannelEdge, update.State{}); m.Serial != floor+1 {
			t.Fatalf("serial %d, want %d (adopted floor + 1)", m.Serial, floor+1)
		}
	})
	t.Run("live feed commit missing from the mirror", func(t *testing.T) {
		f := newFixture(t)
		c := f.commit("one")
		f.readyEdge(c)
		gone := strings.Repeat("0", 33) + "1234567" // e.g. main was rewritten
		f.liveFeed(feedManifest(f, "v0.0.1-edge.1.g"+gone[:7], gone, 1, f.clock().Add(-time.Hour)), f.signerKey())
		_, err := f.signer().Sign(ctx, edgeRequest(c))
		if err == nil || errors.Is(err, release.ErrSuperseded) || !strings.Contains(err.Error(), "not in the mirror") {
			t.Fatalf("got %v, want a refusal (last signed commit unknown)", err)
		}
	})
	t.Run("expired live feed still sets the floor", func(t *testing.T) {
		f := newFixture(t)
		c := f.commit("one")
		v := f.readyEdge(c)
		// The live feed already names a newer edge version, signed 60 days ago.
		newer := strings.Repeat("f", 40)
		f.liveFeed(feedManifest(f, "v0.1.0-edge.999.g"+newer[:7], newer, 7, f.clock().Add(-60*24*time.Hour)), f.signerKey())
		_, err := f.signer().Sign(ctx, edgeRequest(c))
		if !errors.Is(err, release.ErrSuperseded) {
			t.Fatalf("got %v, want ErrSuperseded below the live feed's version (this build is %s)", err, v)
		}
	})
	t.Run("forged live feed", func(t *testing.T) {
		f := newFixture(t)
		c := f.commit("one")
		f.readyEdge(c)
		_, other, _ := ed25519.GenerateKey(rand.Reader)
		old := strings.Repeat("1", 40)
		f.liveFeed(feedManifest(f, "v0.0.1-edge.1.g"+old[:7], old, 1, f.clock()), other)
		_, err := f.signer().Sign(ctx, edgeRequest(c))
		if err == nil || !errors.Is(err, update.ErrInvalidSignature) {
			t.Fatalf("got %v, want a refusal (forged live feed)", err)
		}
	})
	t.Run("feed unreadable", func(t *testing.T) {
		f := newFixture(t)
		c := f.commit("one")
		f.readyEdge(c)
		f.setFile("/feed/edge.json", []byte("not json"))
		if _, err := f.signer().Sign(ctx, edgeRequest(c)); err == nil {
			t.Fatal("signed over an unreadable live feed")
		}
	})
}

func TestRefresh(t *testing.T) {
	f := newFixture(t)
	c := f.commit("one")
	f.readyEdge(c)
	s := f.signer()
	env1, err := s.Sign(ctx, edgeRequest(c))
	if err != nil {
		t.Fatal(err)
	}
	m1, clientState := f.verify(env1, update.ChannelEdge, update.State{})

	f.advance(7 * 24 * time.Hour)
	// Refresh needs neither git, CI, downloads nor a rebuild.
	rebuilds := f.rebuilder.calls
	defer func() {
		if f.rebuilder.calls != rebuilds {
			t.Error("refresh rebuilt the release")
		}
	}()
	f.mu.Lock()
	f.statuses = map[string][]map[string]string{}
	f.files = map[string][]byte{}
	f.mu.Unlock()
	env2, err := s.Refresh(ctx, update.ChannelEdge)
	if err != nil {
		t.Fatal(err)
	}
	m2, _ := f.verify(env2, update.ChannelEdge, clientState)
	if m2.Serial <= m1.Serial || m2.Version != m1.Version || m2.Commit != m1.Commit {
		t.Fatalf("refresh: %d %s %s after %d %s %s", m2.Serial, m2.Version, m2.Commit, m1.Serial, m1.Version, m1.Commit)
	}
	if !m2.IssuedAt.Equal(f.clock()) || !m2.ExpiresAt.Equal(f.clock().Add(30*24*time.Hour)) {
		t.Fatalf("refresh window %s..%s", m2.IssuedAt, m2.ExpiresAt)
	}
	if len(m2.Artifacts) != len(m1.Artifacts) || m2.Artifacts[0] != m1.Artifacts[0] {
		t.Fatal("refresh changed the artifacts")
	}

	if _, err := s.Refresh(ctx, update.ChannelStable); !errors.Is(err, release.ErrNothingToRefresh) {
		t.Fatalf("stable refresh: %v, want ErrNothingToRefresh", err)
	}
}

func TestRefreshAdoptsLiveFeed(t *testing.T) {
	f := newFixture(t)
	commit := strings.Repeat("2", 40)
	live := feedManifest(f, "v0.2.0-edge.10.g"+commit[:7], commit, 100, f.clock().Add(-24*time.Hour))
	f.liveFeed(live, f.signerKey())
	env, err := f.signer().Refresh(ctx, update.ChannelEdge)
	if err != nil {
		t.Fatal(err)
	}
	m, _ := f.verify(env, update.ChannelEdge, update.State{})
	if m.Version != live.Version || m.Serial <= live.Serial {
		t.Fatalf("refreshed %s serial %d", m.Version, m.Serial)
	}
}

func TestSignRejectsBadState(t *testing.T) {
	f := newFixture(t)
	c := f.commit("one")
	f.readyEdge(c)
	if err := os.WriteFile(filepath.Join(f.cfg.StateDir, "edge.json"), []byte(`{"manifest":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.signer().Sign(ctx, edgeRequest(c)); err == nil || !strings.Contains(err.Error(), "inconsistent") {
		t.Fatalf("got %v", err)
	}
}

func TestSignClockBehindState(t *testing.T) {
	f := newFixture(t)
	c := f.commit("one")
	f.readyEdge(c)
	s := f.signer()
	if _, err := s.Sign(ctx, edgeRequest(c)); err != nil {
		t.Fatal(err)
	}
	f.advance(-time.Hour)
	if _, err := s.Sign(ctx, edgeRequest(c)); err == nil || !strings.Contains(err.Error(), "clock") {
		t.Fatalf("got %v", err)
	}
}

func TestWithoutGiteaCredential(t *testing.T) {
	f := newFixture(t)
	f.cfg.GiteaUser, f.cfg.GiteaTokenFile = "", ""
	c := f.commit("one")
	f.readyEdge(c)
	// The fake is a private repository: the status API answers 404.
	_, err := f.signer().Sign(ctx, edgeRequest(c))
	if err == nil || !strings.Contains(err.Error(), "ci status") || !strings.Contains(err.Error(), "404") {
		t.Fatalf("got %v", err)
	}
}

func TestRegistryAnonymousToken(t *testing.T) {
	f := newFixture(t)
	c := f.commit("one")
	f.readyEdge(c)
	// The credential goes only to a token realm on the registry's own host:
	// with the realm elsewhere, the request is anonymous and refused.
	f.mu.Lock()
	f.foreignRealm = true
	f.mu.Unlock()
	_, err := f.signer().Sign(ctx, edgeRequest(c))
	if err == nil || !strings.Contains(err.Error(), "token") {
		t.Fatalf("got %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.gets["/token"] == 0 {
		t.Fatal("token endpoint not asked")
	}
}

func TestRequestValidate(t *testing.T) {
	c := strings.Repeat("a", 40)
	good := []release.Request{edgeRequest(c), stableRequest("v0.0.0"), stableRequest("v12.3.45")}
	for _, r := range good {
		if err := r.Validate(); err != nil {
			t.Errorf("%+v: %v", r, err)
		}
	}
	bad := []release.Request{
		{Channel: update.ChannelEdge, Commit: strings.ToUpper(c)},
		{Channel: update.ChannelEdge, Commit: c[:39]},
		{Channel: update.ChannelEdge, Commit: c, Tag: "v1.0.0"},
		{Channel: update.ChannelEdge},
		stableRequest("v1.0"), stableRequest("1.0.0"), stableRequest("v01.0.0"), stableRequest("v1.0.0-rc.1"),
		stableRequest("v1.0.0+build"), stableRequest("v1.0.0\n"),
		{Channel: update.ChannelStable, Tag: "v1.0.0", Commit: c},
		{Channel: "beta", Commit: c},
	}
	for _, r := range bad {
		if err := r.Validate(); err == nil {
			t.Errorf("%+v accepted", r)
		}
	}
}

func mustVersion(t *testing.T, s string) update.Version {
	t.Helper()
	v, err := update.ParseVersion(s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestStateBehindLiveFeed(t *testing.T) {
	setup := func(t *testing.T) (*fixture, *release.Signer, update.Manifest) {
		f := newFixture(t)
		c := f.commit("one")
		f.readyEdge(c)
		s := f.signer()
		env, err := s.Sign(ctx, edgeRequest(c))
		if err != nil {
			t.Fatal(err)
		}
		m, _ := f.verify(env, update.ChannelEdge, update.State{})
		return f, s, m
	}
	t.Run("restored state is refused", func(t *testing.T) {
		f, s, m := setup(t)
		// Later runs published serial+10; the state on disk is the old one.
		newer := strings.Repeat("e", 40)
		f.liveFeed(feedManifest(f, "v0.1.0-edge.99.g"+newer[:7], newer, m.Serial+10, f.clock()), f.signerKey())
		f.advance(time.Minute)
		_, err := s.Refresh(ctx, update.ChannelEdge)
		if err == nil || !strings.Contains(err.Error(), "behind the live feed") {
			t.Fatalf("got %v, want a refusal (state behind the live feed)", err)
		}
	})
	t.Run("live feed at the state's serial", func(t *testing.T) {
		f, s, m := setup(t)
		f.liveFeed(m, f.signerKey())
		f.advance(time.Minute)
		if _, err := s.Refresh(ctx, update.ChannelEdge); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("forged live feed does not stop a run with state", func(t *testing.T) {
		f, s, m := setup(t)
		_, other, _ := ed25519.GenerateKey(rand.Reader)
		f.liveFeed(feedManifest(f, m.Version, m.Commit, m.Serial+10, f.clock()), other)
		f.advance(time.Minute)
		if _, err := s.Refresh(ctx, update.ChannelEdge); err != nil {
			t.Fatal(err)
		}
	})
}
