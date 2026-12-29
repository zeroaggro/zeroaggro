//go:build !zeroaggro_drill

package update

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/zeroaggro/zeroaggro/internal/boundary"
)

// The drill build tag and the marker string of keys_drill.go. They are
// spelled out here on purpose: this file is not built with the tag.
const (
	drillTag         = "zeroaggro_drill"
	drillMarkerValue = "zeroaggro-drill-build-not-for-release"
)

// A default build trusts exactly the two slots of keys.go and the system
// TLS roots: nothing else can add a key or a CA.
func TestDefaultBuildTrustsOnlyKeysGo(t *testing.T) {
	want := []keySlot{{"current", currentKey}, {"next", nextKey}}
	if len(trustedKeySlots) != len(want) {
		t.Fatalf("trustedKeySlots = %v, want only the keys.go slots %v", trustedKeySlots, want)
	}
	for i := range want {
		if trustedKeySlots[i] != want[i] {
			t.Fatalf("trustedKeySlots[%d] = %v, want %v", i, trustedKeySlots[i], want[i])
		}
	}
	if drillRootCAs != nil {
		t.Fatal("drillRootCAs is set in a default build")
	}
}

// No release input may set the drill tag: the workflows and their
// scripts, the shared release build script, every Dockerfile and any
// goreleaser config. Skipped outside the monorepo (no go.work), where these
// files do not exist.
func TestReleaseInputsSetNoDrillTag(t *testing.T) {
	root := repoRoot(t)
	var files []string
	if err := filepath.WalkDir(filepath.Join(root, ".gitea"), func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files = append(files, p)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	files = append(files, filepath.Join(root, "public", "scripts", "go-build-release.sh"))
	if err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if name == ".git" || name == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(name, "Dockerfile") || strings.HasPrefix(name, ".goreleaser") || strings.HasPrefix(name, "goreleaser") {
			files = append(files, p)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var workflows int
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(f, ".yml") || strings.HasSuffix(f, ".yaml") {
			workflows++
		}
		if bytes.Contains(b, []byte(drillTag)) {
			t.Errorf("%s mentions the drill build tag %s; release builds must never set it", f, drillTag)
		}
	}
	if workflows == 0 {
		t.Fatal("found no workflow files under .gitea; the check would pass vacuously")
	}
}

// A release build of the agent (go-build-release.sh's flags, which pass no
// tag) contains no drill key, even when the drill's -X flags are passed by
// mistake: the variables do not exist without the tag. The same build with
// the tag is the positive control.
func TestReleaseBuildOfTheAgentHasNoDrillKey(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the agent twice")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go tool in PATH")
	}
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key := base64.StdEncoding.EncodeToString(pub)
	module := moduleDir(t)
	build := func(tags string) []byte {
		t.Helper()
		out := filepath.Join(t.TempDir(), "agent")
		// The flags of public/scripts/go-build-release.sh.
		args := []string{"build", "-trimpath", "-buildvcs=false"}
		if tags != "" {
			args = append(args, "-tags", tags)
		}
		args = append(args, "-ldflags", "-s -w -X github.com/zeroaggro/zeroaggro/pkg/buildinfo.Version=v0.0.0-test"+
			" -X github.com/zeroaggro/zeroaggro/pkg/update.drillKey="+key, "-o", out, "./cmd/agent")
		cmd := exec.Command("go", args...)
		cmd.Dir = module
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOWORK=off")
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, b)
		}
		b, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	release := build("")
	if bytes.Contains(release, []byte(drillMarkerValue)) || bytes.Contains(release, []byte(key)) {
		t.Error("the release build contains the drill marker or the drill key")
	}
	drill := build(drillTag)
	if !bytes.Contains(drill, []byte(drillMarkerValue)) || !bytes.Contains(drill, []byte(key)) {
		t.Error("positive control failed: the drill build lacks the marker or the key, so this check proves nothing")
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := boundary.FindRepoRoot(moduleDir(t))
	if err != nil {
		t.Skipf("not in the monorepo: %v", err)
	}
	return root
}

// moduleDir is the public/ module directory.
func moduleDir(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Join(filepath.Dir(file), "..", "..")
}
