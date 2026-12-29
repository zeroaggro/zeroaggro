package release_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/zeroaggro/zeroaggro/internal/release"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

func TestEdgeVersion(t *testing.T) {
	f := newFixture(t) // commit 1
	c2 := f.commit("two")
	if got, want := f.edgeVersionOf(c2), "v0.1.0-edge.2.g"+c2[:7]; got != want {
		t.Fatalf("no tags: %s, want %s", got, want)
	}

	f.tag("v0.3.0", c2, "r")
	if got, want := f.edgeVersionOf(c2), "v0.3.1-edge.2.g"+c2[:7]; got != want {
		t.Fatalf("on the tag: %s, want %s", got, want)
	}
	c3 := f.commit("three")
	f.tag("v0.4.0-rc.1", c3, "pre-release")
	c4 := f.commit("four")
	if got, want := f.edgeVersionOf(c4), "v0.3.1-edge.4.g"+c4[:7]; got != want {
		t.Fatalf("pre-release ignored: %s, want %s", got, want)
	}
	f.git("tag", "v5.0.0", c3) // lightweight: sign-stable refuses it, so it doesn't count
	if got, want := f.edgeVersionOf(c4), "v0.3.1-edge.4.g"+c4[:7]; got != want {
		t.Fatalf("lightweight tag counted: %s, want %s", got, want)
	}

	// A newer stable tag on a side branch is not reachable from main.
	f.git("checkout", "--quiet", "-b", "side")
	side := f.commit("side")
	f.tag("v2.0.0", side, "side")
	f.git("checkout", "--quiet", "main")
	c5 := f.commit("five")
	if got, want := f.edgeVersionOf(c5), "v0.3.1-edge.5.g"+c5[:7]; got != want {
		t.Fatalf("side tag: %s, want %s", got, want)
	}
	if got, want := f.edgeVersionOf(side), "v2.0.1-edge.5.g"+side[:7]; got != want {
		t.Fatalf("side commit: %s, want %s", got, want)
	}

	// Highest version wins, not the newest tag; v0.10.0 > v0.9.0.
	f.tag("v0.10.0", c4, "r")
	f.tag("v0.9.0", c5, "r")
	if got, want := f.edgeVersionOf(c5), "v0.10.1-edge.5.g"+c5[:7]; got != want {
		t.Fatalf("highest: %s, want %s", got, want)
	}

	if _, err := release.EdgeVersion(ctx, f.repo, strings.Repeat("e", 40)); err == nil {
		t.Fatal("unknown commit accepted")
	}
	if _, err := release.EdgeVersion(ctx, f.repo, "HEAD"); err == nil {
		t.Fatal("a ref name accepted as a commit")
	}
	// Every edge version is a valid edge manifest version.
	if _, err := update.ParseVersion(f.edgeVersionOf(c5)); err != nil {
		t.Fatal(err)
	}
}

func TestKeyFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "current.key")
	pub, err := release.GenerateKeyFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if pub.ID != update.KeyID(pub.Key) {
		t.Fatal("key id")
	}
	if _, err := release.GenerateKeyFile(path); err == nil {
		t.Fatal("keygen overwrote an existing key")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(raw), "ZEROAGGRO-ED25519-PRIV-V1:") {
		t.Fatalf("format %q", raw)
	}
	if runtime.GOOS != "windows" {
		fi, _ := os.Stat(path)
		if fi.Mode().Perm() != 0o400 {
			t.Fatalf("mode %v, want 0400", fi.Mode().Perm())
		}
	}
	priv, err := release.ReadKeyFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := release.PublicKeyOf(priv); got.ID != pub.ID || !got.Key.Equal(pub.Key) {
		t.Fatal("read key does not match the generated one")
	}
	for _, bad := range []string{"", "ZEROAGGRO-ED25519-PRIV-V1:", "ZEROAGGRO-ED25519-PRIV-V1:AAAA", "OTHER:" + strings.Repeat("A", 44)} {
		p := filepath.Join(dir, "bad.key")
		os.Remove(p)
		if err := os.WriteFile(p, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := release.ReadKeyFile(p); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestSignWithTwoKeys(t *testing.T) {
	f := newFixture(t)
	next, err := release.GenerateKeyFile(filepath.Join(f.cfg.KeysDir, "next.key"))
	if err != nil {
		t.Fatal(err)
	}
	c := f.commit("one")
	f.readyEdge(c)
	env, err := f.signer().Sign(ctx, edgeRequest(c))
	if err != nil {
		t.Fatal(err)
	}
	// A client that only trusts the next key accepts it too.
	if _, _, err := update.Verify(env, update.ChannelEdge, []update.PublicKey{next}, update.State{}, f.clock()); err != nil {
		t.Fatal(err)
	}
	if n := len(payloadSignatures(t, env)); n != 2 {
		t.Fatalf("%d signatures, want 2", n)
	}
}

func TestKeysDirRejectsLooseModes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no unix modes on Windows")
	}
	f := newFixture(t)
	if err := os.Chmod(filepath.Join(f.cfg.KeysDir, "current.key"), 0o440); err != nil {
		t.Fatal(err)
	}
	c := f.commit("one")
	f.readyEdge(c)
	if _, err := f.signer().Sign(ctx, edgeRequest(c)); err == nil || !strings.Contains(err.Error(), "group or others") {
		t.Fatalf("got %v", err)
	}
}

func payloadSignatures(t *testing.T, env []byte) []any {
	t.Helper()
	var e map[string]any
	if err := json.Unmarshal(env, &e); err != nil {
		t.Fatal(err)
	}
	return e["signatures"].([]any)
}
