package release_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/zeroaggro/zeroaggro/internal/release"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// fakeRebuilder "builds" what the fixture's build jobs built, whatever is
// served now.
type fakeRebuilder struct {
	f     *fixture
	calls int
	src   release.Source
	// inspect, when set, sees the checkout before it is removed.
	inspect func(src release.Source)
}

func (r *fakeRebuilder) Rebuild(_ context.Context, src release.Source, targets []release.BuildTarget) ([]release.Digest, error) {
	r.calls++
	r.src = src
	if r.inspect != nil {
		r.inspect(src)
	}
	var out []release.Digest
	for _, t := range targets {
		file := release.ArtifactFileName(t.Component, src.Version, t.OS, t.Arch)
		b, ok := r.f.built[file]
		if !ok {
			return nil, fmt.Errorf("the fixture never built %s", file)
		}
		out = append(out, release.Digest{SHA256: sha256Hex(b), Size: int64(len(b))})
	}
	return out, nil
}

// assertNothingSigned fails if a refused run left state or work files.
func (f *fixture) assertNothingSigned(env []byte) {
	f.t.Helper()
	if env != nil {
		f.t.Fatalf("a refused run returned an envelope: %s", env)
	}
	entries, err := os.ReadDir(f.cfg.StateDir)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, e := range entries {
		if n := e.Name(); n != "signer.lock" && n != "rebuild.log" {
			f.t.Fatalf("a refused run left %s in the state directory", n)
		}
	}
}

// flipByte returns b with one bit of its middle byte flipped.
func flipByte(b []byte) []byte {
	b = bytes.Clone(b)
	b[len(b)/2] ^= 1
	return b
}

// TestSignRefusesTamperedArtifact: one flipped bit in any published
// binary, the size unchanged, and nothing is signed.
func TestSignRefusesTamperedArtifact(t *testing.T) {
	f := newFixture(t)
	f.cfg.Tools = updaterTools()
	c := f.commit("feat: x")
	v := f.readyEdge(c)
	s := f.signer()
	if len(f.built) != 8 {
		t.Fatalf("%d binaries, want agent and relay on 3 platforms and the updater on 2", len(f.built))
	}
	for file, good := range f.built {
		path := artifactPath(update.ChannelEdge, v, file)
		f.setFile(path, flipByte(good))
		env, err := s.Sign(ctx, edgeRequest(c))
		if err == nil || !strings.Contains(err.Error(), file+" does not match the rebuild") {
			t.Fatalf("tampered %s: err %v", file, err)
		}
		if n := strings.Count(err.Error(), "does not match"); n != 1 {
			t.Fatalf("tampered %s: %d mismatches reported: %v", file, n, err)
		}
		f.assertNothingSigned(env)
		f.setFile(path, good)
	}
	// The untouched bytes sign.
	env, err := s.Sign(ctx, edgeRequest(c))
	if err != nil {
		t.Fatal(err)
	}
	f.verify(env, update.ChannelEdge, update.State{})
}

// TestSignRebuildsTheSignedCommit: the Rebuilder gets a clean public/ of
// exactly the signed commit, also when main has moved on.
func TestSignRebuildsTheSignedCommit(t *testing.T) {
	f := newFixture(t)
	f.write("public/marker.txt", "signed\n")
	c := f.commit("feat: signed")
	f.write("public/marker.txt", "later\n")
	f.commit("feat: later")
	v := f.readyEdge(c)
	f.rebuilder.inspect = func(src release.Source) {
		b, err := os.ReadFile(filepath.Join(src.Root, "public", "marker.txt"))
		if err != nil || string(b) != "signed\n" {
			t.Errorf("checkout has marker %q, %v", b, err)
		}
		if _, err := os.Stat(filepath.Join(src.Root, "cloud")); !os.IsNotExist(err) {
			t.Errorf("cloud/ is in the checkout: %v", err)
		}
	}
	// A killed run's leftovers are cleaned up.
	stale := filepath.Join(f.cfg.StateDir, "rebuild-123")
	if err := os.Mkdir(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := f.signer().Sign(ctx, edgeRequest(c)); err != nil {
		t.Fatal(err)
	}
	src := f.rebuilder.src
	if src.Commit != c || src.Version != v || fmt.Sprint(src.CommitTime.Unix()) != f.git("log", "-1", "--format=%ct", c) {
		t.Fatalf("source %+v", src)
	}
	for _, d := range []string{stale, src.Root} {
		if _, err := os.Stat(d); !os.IsNotExist(err) {
			t.Fatalf("%s is still there: %v", d, err)
		}
	}
}

func TestSignRefusesBadCommitBeforeRebuilding(t *testing.T) {
	f := newFixture(t)
	f.git("checkout", "--quiet", "-b", "side")
	side := f.commit("side work")
	f.git("checkout", "--quiet", "main")
	f.readyEdge(side)
	for _, c := range []string{side, strings.Repeat("ab", 20)} {
		env, err := f.signer().Sign(ctx, edgeRequest(c))
		if err == nil || !strings.Contains(err.Error(), "not on main") {
			t.Fatalf("%s: err %v", c, err)
		}
		f.assertNothingSigned(env)
	}
	if f.rebuilder.calls != 0 {
		t.Fatal("rebuilt a commit that is not on main")
	}
}

func TestSignRefusesOtherToolchainPins(t *testing.T) {
	cases := []struct{ name, path, content, want string }{
		{"go", ".gitea/workflows/edge.yml", workflowWithGo("1.99.0"), `Go toolchain mismatch: commit`},
		{"node", "public/ui/.nvmrc", "22\n", `Node toolchain mismatch: commit`},
		{"no go pin", ".gitea/workflows/edge.yml", "name: edge\n", "has 0 GO_VERSION lines"},
		{"two go pins", ".gitea/workflows/edge.yml", workflowWithGo("1.27.5") + workflowWithGo("1.99.0"), "has 2 GO_VERSION lines"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.write(tc.path, tc.content)
			c := f.commit("x")
			v := f.readyEdge(c)
			env, err := f.signer().Sign(ctx, edgeRequest(c))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v, want %q", err, tc.want)
			}
			f.assertNothingSigned(env)
			if f.gets[artifactPath(update.ChannelEdge, v, release.ArtifactFileName("agent", v, "linux", "amd64"))] != 0 {
				t.Fatal("downloaded artifacts before checking the pins")
			}
		})
	}
	t.Run("stable reads release.yml", func(t *testing.T) {
		f := newFixture(t)
		f.write(".gitea/workflows/release.yml", workflowWithGo("1.99.0"))
		c := f.commit("x")
		f.tag("v1.0.0", c, "r")
		f.ci(c, "success")
		f.publish(update.ChannelStable, "v1.0.0")
		if _, err := f.signer().Sign(ctx, stableRequest("v1.0.0")); err == nil || !strings.Contains(err.Error(), "release.yml") {
			t.Fatalf("err %v", err)
		}
		f.readyEdge(c)
		if _, err := f.signer().Sign(ctx, edgeRequest(c)); err != nil {
			t.Fatalf("edge.yml still pins the configured version: %v", err)
		}
	})
}

func TestRebuildConfig(t *testing.T) {
	cases := []struct {
		name string
		edit func(r *release.RebuildConfig)
		want string
	}{
		{"missing", func(r *release.RebuildConfig) { *r = release.RebuildConfig{} }, "rebuild is missing"},
		{"relative go_dir", func(r *release.RebuildConfig) { r.GoDir = "go" }, "rebuild.go_dir"},
		{"go_version", func(r *release.RebuildConfig) { r.GoVersion = "1.27.5" }, "rebuild.go_version"},
		{"relative node_dir", func(r *release.RebuildConfig) { r.NodeDir = "node" }, "rebuild.node_dir"},
		{"node_version", func(r *release.RebuildConfig) { r.NodeVersion = "v22" }, "rebuild.node_version"},
		{"no ui_user", func(r *release.RebuildConfig) { r.UIUser = "" }, "rebuild.ui_user"},
		{"flag as ui_user", func(r *release.RebuildConfig) { r.UIUser = "-u" }, "rebuild.ui_user"},
		{"root as ui_user", func(r *release.RebuildConfig) { r.UIUser = "root" }, "rebuild.ui_user"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			tc.edit(&f.cfg.Rebuild)
			if _, err := release.New(f.cfg, release.Options{}); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v, want %q", err, tc.want)
			}
		})
	}
}

// goToolchain is the Go toolchain running the tests.
func goToolchain(t *testing.T) (dir, version string) {
	t.Helper()
	out, err := exec.Command("go", "env", "GOROOT", "GOVERSION").Output()
	if err != nil {
		t.Fatalf("go env: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(string(out), "\r", "")), "\n")
	if len(lines) != 2 {
		t.Fatalf("cannot parse go env output %q", out)
	}
	return lines[0], lines[1]
}

// realBuildFixture is a fixture whose repository holds small agent, relay
// and updater programs, signed with the real Go toolchain. The dashboard
// build is replaced by one that writes dashboard into dist/.
func realBuildFixture(t *testing.T, dashboard *string) *fixture {
	t.Helper()
	f := newFixture(t)
	goDir, goVersion := goToolchain(t)
	f.cfg.Tools = []release.ToolConfig{{Component: update.ComponentUpdater, Platforms: []string{"linux/amd64"}}}
	f.cfg.Platforms = []string{"linux/amd64"}
	f.cfg.Rebuild.GoDir, f.cfg.Rebuild.GoVersion = goDir, goVersion
	f.real = release.NewTestToolchains(f.cfg.Rebuild, f.cfg.StateDir, func(_ context.Context, uiDir string) error {
		dist := filepath.Join(uiDir, "dist")
		return errors.Join(os.Mkdir(dist, 0o700), os.WriteFile(filepath.Join(dist, "index.html"), []byte(*dashboard), 0o600))
	})
	wf := workflowWithGo(strings.TrimPrefix(goVersion, "go"))
	f.write(".gitea/workflows/edge.yml", wf)
	f.write(".gitignore", "dist/\n")
	f.write("public/go.mod", "module github.com/zeroaggro/zeroaggro\n\ngo 1.27\n")
	f.write("public/pkg/buildinfo/b.go", "package buildinfo\n\nvar Version, Commit, BuiltAt string\n")
	prog := "package main\n\nimport \"github.com/zeroaggro/zeroaggro/pkg/buildinfo\"\n\nfunc main() { println(%q, buildinfo.Version, buildinfo.Commit, buildinfo.BuiltAt) }\n"
	f.write("public/cmd/agent/main.go", fmt.Sprintf(prog, "agent"))
	f.write("public/cmd/zeroaggro-updater/main.go", fmt.Sprintf(prog, "updater"))
	f.write("public/ui.go", "//go:build embedui\n\npackage zeroaggro\n\nimport _ \"embed\"\n\n//go:embed ui/dist/index.html\nvar Page string\n")
	f.write("public/cmd/relay/main.go", "package main\n\nimport (\n\troot \"github.com/zeroaggro/zeroaggro\"\n\t\"github.com/zeroaggro/zeroaggro/pkg/buildinfo\"\n)\n\nfunc main() { println(root.Page, buildinfo.Version, buildinfo.Commit, buildinfo.BuiltAt) }\n")
	return f
}

// TestSignRebuildsLikeTheReleaseScript publishes binaries built by the
// real public/scripts/go-build-release.sh, the way the workflows call it,
// and signs them with the real toolchain rebuild: both must agree on every
// flag, or no release could be signed.
func TestSignRebuildsLikeTheReleaseScript(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		if runtime.GOOS == "windows" {
			t.Skip("no sh")
		}
		t.Fatal(err)
	}
	t.Parallel()
	page := "<h1>dashboard</h1>"
	f := realBuildFixture(t, &page)
	c := f.commit("feat: real programs")
	v := f.readyEdge(c)
	script, err := filepath.Abs(filepath.Join("..", "..", "scripts", "go-build-release.sh"))
	if err != nil {
		t.Fatal(err)
	}
	f.write("public/ui/dist/index.html", page)
	agent := ""
	for _, b := range []struct{ comp, pkg, tags string }{
		{"agent", "./cmd/agent", ""}, {"relay", "./cmd/relay", "embedui"}, {"updater", "./cmd/zeroaggro-updater", ""},
	} {
		out := filepath.Join(t.TempDir(), b.comp)
		cmd := exec.Command(sh, filepath.ToSlash(script), filepath.ToSlash(out), b.pkg, b.tags)
		cmd.Dir = filepath.Join(f.repo, "public")
		cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOOS=linux", "GOARCH=amd64",
			"VERSION="+v, "COMMIT="+c, "SOURCE_DATE_EPOCH="+f.git("log", "-1", "--format=%ct", c), "BUILT_AT=")
		if msg, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v: %s", b.comp, err, msg)
		}
		bin, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(bin, []byte(c)) {
			t.Fatalf("%s does not contain its commit; the comparison would prove little", b.comp)
		}
		path := artifactPath(update.ChannelEdge, v, release.ArtifactFileName(b.comp, v, "linux", "amd64"))
		f.setFile(path, bin)
		if b.comp == "agent" {
			agent = path
		}
	}
	s := f.signer()

	good := f.file(agent)
	f.setFile(agent, flipByte(good))
	env, err := s.Sign(ctx, edgeRequest(c))
	if err == nil || !strings.Contains(err.Error(), "zeroaggro-agent_"+v+"_linux_amd64 does not match the rebuild") || strings.Count(err.Error(), "does not match") != 1 {
		t.Fatalf("tampered agent: %v", err)
	}
	f.assertNothingSigned(env)
	f.setFile(agent, good)

	// A dashboard that differs from the source's build is caught too.
	page = "<h1>dashboard!</h1>"
	env, err = s.Sign(ctx, edgeRequest(c))
	if err == nil || !strings.Contains(err.Error(), "zeroaggro-relay_"+v+"_linux_amd64 does not match the rebuild") || strings.Count(err.Error(), "does not match") != 1 {
		t.Fatalf("other dashboard: %v", err)
	}
	f.assertNothingSigned(env)
	page = "<h1>dashboard</h1>"

	env, err = s.Sign(ctx, edgeRequest(c))
	if err != nil {
		t.Fatal(err)
	}
	m, _ := f.verify(env, update.ChannelEdge, update.State{})
	if a, _ := m.Artifact("agent", "linux", "amd64"); a.SHA256 != sha256Hex(good) {
		t.Fatalf("signed %s", a.SHA256)
	}
}

func TestSignRefusesOtherInstalledGo(t *testing.T) {
	page := ""
	f := realBuildFixture(t, &page)
	// Commit and config agree on 1.99.0, but that is not what is installed.
	f.cfg.Rebuild.GoVersion = "go1.99.0"
	f.real = release.NewTestToolchains(f.cfg.Rebuild, f.cfg.StateDir, nil)
	f.write(".gitea/workflows/edge.yml", workflowWithGo("1.99.0"))
	c := f.commit("x")
	f.readyEdge(c)
	env, err := f.signer().Sign(ctx, edgeRequest(c))
	if err == nil || !strings.Contains(err.Error(), "installed Go toolchain mismatch") {
		t.Fatalf("err %v", err)
	}
	f.assertNothingSigned(env)
}

// TestCompilerOutputStaysOnTheHost: the error (the job log) names the log
// file but does not quote the compiler.
func TestCompilerOutputStaysOnTheHost(t *testing.T) {
	t.Parallel()
	page := ""
	f := realBuildFixture(t, &page)
	f.write("public/cmd/agent/main.go", "package main\n\nfunc main() { undefinedSecret() }\n")
	c := f.commit("x")
	f.readyEdge(c)
	env, err := f.signer().Sign(ctx, edgeRequest(c))
	if err == nil || !strings.Contains(err.Error(), "go build agent linux/amd64") || strings.Contains(err.Error(), "undefinedSecret") {
		t.Fatalf("err %v", err)
	}
	f.assertNothingSigned(env)
	log, rerr := os.ReadFile(filepath.Join(f.cfg.StateDir, "rebuild.log"))
	if rerr != nil || !strings.Contains(string(log), "undefinedSecret") {
		t.Fatalf("rebuild.log %q, %v", log, rerr)
	}
}
