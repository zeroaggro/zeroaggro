package update_test

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// oldRef is the last commit whose pkg/update predates tools[]: the code
// every deployed agent and updater runs. Pinned by its full SHA: a short
// one may become ambiguous as history grows.
const oldRef = "0433a7f6db3b72bd045360c547bf8d10c5053d3f"

// oldChecker is a program built against oldRef's pkg/update. Its commands:
//
//	verify ENVELOPE KEY_B64 NOW  Verify on the stable channel; prints the
//	                             version, the artifact and image counts and
//	                             what Evaluate decides for an agent on v1.0.0
//	marshal MANIFEST_JSON        decode into the old Manifest and encode it
//	                             again, the bytes the old signer would sign
const oldChecker = `package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/update"
)

func main() {
	switch os.Args[1] {
	case "verify":
		env, err := os.ReadFile(os.Args[2])
		must(err)
		raw, err := base64.StdEncoding.DecodeString(os.Args[3])
		must(err)
		pub := ed25519.PublicKey(raw)
		now, err := time.Parse(time.RFC3339, os.Args[4])
		must(err)
		m, _, err := update.Verify(env, update.ChannelStable, []update.PublicKey{{ID: update.KeyID(pub), Key: pub}}, update.State{}, now)
		must(err)
		d, err := update.Evaluate("v1.0.0", m, update.PolicyAuto)
		must(err)
		_, art := m.Artifact(update.ComponentAgent, "linux", "amd64")
		fmt.Printf("ok %s artifacts=%d images=%d agent=%v decision=%s\n", m.Version, len(m.Artifacts), len(m.Images), art, d.Action)
	case "marshal":
		b, err := os.ReadFile(os.Args[2])
		must(err)
		var m update.Manifest
		must(json.Unmarshal(b, &m))
		out, err := json.Marshal(m)
		must(err)
		os.Stdout.Write(out)
	}
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
`

// TestOldClientAcceptsTools proves the compatibility contract of tools[]
// against the real code of the previous release, not a copy of it: oldRef's
// pkg/update verifies a manifest that carries tools[], keeps its artifacts
// and images and decides as before, and a manifest without tools[] encodes
// to the same bytes in both versions.
//
// It needs git and the history to hold oldRef; a shallow or exported
// checkout skips it (the release rehearsal runs the same check with old
// binaries, deploy/rehearsal/updater-rehearse.sh part "self"). CI sets
// ZEROAGGRO_REQUIRE_OLD_CLIENT=1, which turns every skip into a failure.
func TestOldClientAcceptsTools(t *testing.T) {
	skip := func(format string, args ...any) {
		t.Helper()
		if os.Getenv("ZEROAGGRO_REQUIRE_OLD_CLIENT") == "1" {
			t.Fatalf("ZEROAGGRO_REQUIRE_OLD_CLIENT is set, but: "+format, args...)
		}
		t.Skipf(format, args...)
	}
	if testing.Short() {
		skip("builds the previous release's pkg/update")
	}
	gitBin, err := exec.LookPath("git")
	if err != nil {
		skip("no git")
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		skip("no go")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	top, err := exec.CommandContext(ctx, gitBin, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		skip("not a git checkout: %v", err)
	}
	root := strings.TrimSpace(string(top))
	if err := exec.CommandContext(ctx, gitBin, "-C", root, "cat-file", "-e", oldRef+"^{commit}").Run(); err != nil {
		skip("history does not hold %s (shallow clone)", oldRef)
	}
	archive, err := exec.CommandContext(ctx, gitBin, "-C", root, "archive", "--format=tar", oldRef, "public/pkg/update").Output()
	if err != nil {
		t.Fatalf("git archive %s: %v", oldRef, err)
	}

	mod := t.TempDir()
	extractOldPackage(t, archive, filepath.Join(mod, "pkg", "update"))
	writeFile(t, filepath.Join(mod, "go.mod"), "module github.com/zeroaggro/zeroaggro\n\ngo 1.27\n")
	writeFile(t, filepath.Join(mod, "cmd", "oldcheck", "main.go"), oldChecker)
	checker := filepath.Join(mod, "oldcheck")
	if os.PathSeparator == '\\' {
		checker += ".exe"
	}
	build := exec.CommandContext(ctx, goBin, "build", "-o", checker, "./cmd/oldcheck")
	build.Dir = mod
	build.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod", "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the %s checker: %v\n%s", oldRef, err, out)
	}
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.CommandContext(ctx, checker, args...).Output()
		if err != nil {
			var stderr []byte
			if ee, ok := err.(*exec.ExitError); ok {
				stderr = ee.Stderr
			}
			t.Fatalf("%s checker %v: %v\n%s", oldRef, args[0], err, stderr)
		}
		return string(out)
	}

	k := newKey(t)
	m := validManifest()
	m.Tools = []update.Artifact{updaterTool("amd64"), updaterTool("arm64")}
	// A tool this code does not know yet either: the new code accepts it,
	// and the old code must too.
	future := updaterTool("amd64")
	future.Component = "backup"
	m.Tools = append(m.Tools, future)
	env := filepath.Join(mod, "env.json")
	writeFile(t, env, string(sign(t, m, k)))
	got := run("verify", env, base64.StdEncoding.EncodeToString(k.pub.Key), t0.Add(time.Hour).Format(time.RFC3339))
	want := "ok v1.2.3 artifacts=1 images=1 agent=true decision=update\n"
	if got != want {
		t.Fatalf("%s verified the manifest with tools[] as %q, want %q", oldRef, got, want)
	}

	m.Tools = nil
	manifest := filepath.Join(mod, "manifest.json")
	newBytes := marshal(t, m)
	writeFile(t, manifest, string(newBytes))
	if old := run("marshal", manifest); old != string(newBytes) {
		t.Fatalf("a manifest without tools encodes differently:\n %s: %s\n   now: %s", oldRef, old, newBytes)
	}
}

// extractOldPackage writes the package's non-test Go files from a git
// archive of public/pkg/update (not its subpackages) into dir.
func extractOldPackage(t *testing.T, archive []byte, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(bytes.NewReader(archive))
	n := 0
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag != tar.TypeReg || path.Dir(h.Name) != "public/pkg/update" ||
			!strings.HasSuffix(h.Name, ".go") || strings.HasSuffix(h.Name, "_test.go") {
			continue
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, path.Base(h.Name)), string(b))
		n++
	}
	if n == 0 {
		t.Fatalf("the %s archive holds no pkg/update sources", oldRef)
	}
}

func writeFile(t *testing.T, name, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
