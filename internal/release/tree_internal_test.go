package release

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/zeroaggro/zeroaggro/internal/boundary/monorepotest"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

func tarOf(t *testing.T, hs ...tar.Header) *bytes.Buffer {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, h := range hs {
		h.Mode = 0o644
		body := ""
		if h.Typeflag == tar.TypeReg {
			body = "x"
			h.Size = 1
		}
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return &b
}

func TestUnpackTreeRefuses(t *testing.T) {
	file := func(n string) tar.Header { return tar.Header{Typeflag: tar.TypeReg, Name: n} }
	cases := map[string]*bytes.Buffer{
		"parent":        tarOf(t, file("../x")),
		"inner parent":  tarOf(t, file("a/../../x")),
		"absolute":      tarOf(t, file("/x")),
		"backslash":     tarOf(t, file(`..\x`)),
		"dot":           tarOf(t, tar.Header{Typeflag: tar.TypeDir, Name: "./"}),
		"twice":         tarOf(t, file("a"), file("a")),
		"symlink":       tarOf(t, tar.Header{Typeflag: tar.TypeSymlink, Name: "a", Linkname: "/etc/passwd"}),
		"hard link":     tarOf(t, file("a"), tar.Header{Typeflag: tar.TypeLink, Name: "b", Linkname: "a"}),
		"empty":         tarOf(t),
		"not a tar":     bytes.NewBufferString(strings.Repeat("x", 1024)),
		"file as a dir": tarOf(t, file("a"), file("a/b")),
	}
	for name, b := range cases {
		t.Run(name, func(t *testing.T) {
			parent := t.TempDir()
			dir := filepath.Join(parent, "d")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := unpackTree(b, dir); err == nil {
				t.Fatal("accepted")
			}
			if es, _ := os.ReadDir(parent); len(es) != 1 {
				t.Fatalf("wrote outside the directory: %v", es)
			}
		})
	}
	t.Run("too large", func(t *testing.T) {
		var b bytes.Buffer
		tw := tar.NewWriter(&b)
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "big", Size: maxTreeBytes + 1}); err != nil {
			t.Fatal(err)
		}
		if err := unpackTree(&b, t.TempDir()); err == nil || !strings.Contains(err.Error(), "more than") {
			t.Fatalf("err %v", err)
		}
	})
}

// TestToolchainPinsAgree: the workflows, the relay image, .nvmrc and the
// example config must name the same Go and Node, or the signer refuses
// every release. A version bump changes all of them, and the signer host.
func TestToolchainPinsAgree(t *testing.T) {
	root := monorepotest.Root(t)
	read := func(p string) string {
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(p)))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	var cfg Config
	if err := json.Unmarshal([]byte(read("public/cmd/zeroaggro-sign/config.example.json")), &cfg); err != nil {
		t.Fatal(err)
	}
	for _, ch := range []update.Channel{update.ChannelEdge, update.ChannelStable} {
		m := goVersionRE.FindAllStringSubmatch(read(workflowPath(ch)), -1)
		if len(m) != 1 || "go"+m[0][1] != cfg.Rebuild.GoVersion {
			t.Errorf("%s pins %v, the example config %s", workflowPath(ch), m, cfg.Rebuild.GoVersion)
		}
	}
	if got := "v" + strings.TrimSpace(read(nvmrcPath)); got != cfg.Rebuild.NodeVersion {
		t.Errorf("%s pins %s, the example config %s", nvmrcPath, got, cfg.Rebuild.NodeVersion)
	}
	df := read("public/Dockerfile")
	for image, want := range map[string]string{"golang": cfg.Rebuild.GoVersion[len("go"):], "node": cfg.Rebuild.NodeVersion[len("v"):]} {
		m := regexp.MustCompile(` ` + image + `:([0-9.]+)-`).FindStringSubmatch(df)
		if m == nil || m[1] != want {
			t.Errorf("public/Dockerfile uses %s %v, the example config %s", image, m, want)
		}
	}
}

// TestGoRunsWithoutTelemetry: with telemetry on, every go command leaves a
// detached process behind that writes to its home and so races the removal
// of the work directory.
func TestGoRunsWithoutTelemetry(t *testing.T) {
	goroot, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Fatal(err)
	}
	tc := newToolchains(RebuildConfig{GoDir: strings.TrimSpace(string(goroot))}, t.TempDir())
	env, err := tc.goEnv(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(tc.goCmd(), "env", "GOTELEMETRY")
	cmd.Dir, cmd.Env = t.TempDir(), env
	out, err := cmd.Output()
	if err != nil || strings.TrimSpace(string(out)) != "off" {
		t.Fatalf("GOTELEMETRY = %q, %v; want off", out, err)
	}
}

// TestUIUserIsNotTheSigner: npm packages must never run next to the key.
func TestUIUserIsNotTheSigner(t *testing.T) {
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir()) // no sudo, should the check be missing
	err = sudoUIBuild(t.Context(), RebuildConfig{UIUser: me.Username}, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "is the signer's own user") {
		t.Fatalf("err %v", err)
	}
}
