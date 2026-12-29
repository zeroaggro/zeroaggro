package release

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/update"
)

const buildinfoPkg = "github.com/zeroaggro/zeroaggro/pkg/buildinfo"

// binarySpecs is how each component is built; the release workflows pass
// the same package and tags to scripts/go-build-release.sh.
var binarySpecs = map[string]struct {
	pkg, tags string
	ui        bool // embeds public/ui/dist
}{
	update.ComponentAgent:   {pkg: "./cmd/agent"},
	update.ComponentRelay:   {pkg: "./cmd/relay", tags: "embedui", ui: true},
	update.ComponentUpdater: {pkg: "./cmd/zeroaggro-updater"},
}

// toolchains is the real Rebuilder: the pinned Go toolchain runs as the
// signer itself, the dashboard build as another user (see sudoUIBuild).
//
// Compiling Go with CGO_ENABLED=0 runs no code from the repository or its
// modules, which is why it may share a user with the signing key. Nothing
// else from the checkout is executed here, go-build-release.sh included:
// goBuildArgs repeats its flags, and TestSignRebuildsLikeTheReleaseScript
// keeps the two in step.
type toolchains struct {
	cfg RebuildConfig
	// logPath receives the compiler's output. It stays on the host: a
	// source file can make the assembler quote any file the signer can
	// read, and the job log is readable by everyone with repository access.
	logPath string
	// buildUI builds the dashboard in uiDir (public/ui) into uiDir/dist.
	buildUI func(ctx context.Context, uiDir string) error
}

func newToolchains(cfg RebuildConfig, stateDir string) *toolchains {
	return &toolchains{
		cfg:     cfg,
		logPath: filepath.Join(stateDir, "rebuild.log"),
		buildUI: func(ctx context.Context, uiDir string) error { return sudoUIBuild(ctx, cfg, uiDir) },
	}
}

func (t *toolchains) Rebuild(ctx context.Context, src Source, targets []BuildTarget) ([]Digest, error) {
	log, err := os.OpenFile(t.logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, err
	}
	defer log.Close()
	scratch := filepath.Join(src.Root, "scratch")
	env, err := t.goEnv(scratch)
	if err != nil {
		return nil, err
	}
	if err := t.checkGo(ctx, src.Root, env); err != nil {
		return nil, err
	}
	module := filepath.Join(src.Root, publicDir)
	for _, tg := range targets {
		spec, ok := binarySpecs[tg.Component]
		if !ok {
			return nil, fmt.Errorf("no build for component %q", tg.Component)
		}
		if spec.ui {
			if err := t.buildUI(ctx, filepath.Join(module, "ui")); err != nil {
				return nil, fmt.Errorf("dashboard: %w", err)
			}
			break // one dist/ serves every platform
		}
	}
	out := make([]Digest, 0, len(targets))
	bin := filepath.Join(scratch, "bin")
	for _, tg := range targets {
		if _, ok := binarySpecs[tg.Component]; !ok {
			return nil, fmt.Errorf("no build for component %q", tg.Component)
		}
		cmd := exec.CommandContext(ctx, t.goCmd(), goBuildArgs(src, tg.Component, bin)...)
		cmd.Dir = module
		cmd.Env = append(env[:len(env):len(env)], "GOOS="+tg.OS, "GOARCH="+tg.Arch)
		cmd.Stdout, cmd.Stderr = log, log
		cmd.WaitDelay = 10 * time.Second
		if err := cmd.Run(); err != nil {
			return nil, fmt.Errorf("go build %s %s/%s: %w (output in %s on the signer host)",
				tg.Component, tg.OS, tg.Arch, errors.Join(err, context.Cause(ctx)), t.logPath)
		}
		d, err := digestFile(bin)
		if err != nil {
			return nil, err
		}
		if err := os.Remove(bin); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}

// goBuildArgs are the go arguments of public/scripts/go-build-release.sh.
func goBuildArgs(src Source, component, out string) []string {
	spec := binarySpecs[component]
	args := []string{"build", "-trimpath", "-buildvcs=false"}
	if spec.tags != "" {
		args = append(args, "-tags", spec.tags)
	}
	const x = " -X " + buildinfoPkg
	return append(args,
		"-ldflags", "-s -w"+x+".Version="+src.Version+x+".Commit="+src.Commit+x+".BuiltAt="+src.CommitTime.UTC().Format("2006-01-02T15:04:05Z"),
		"-o", out, spec.pkg)
}

func (t *toolchains) goCmd() string { return filepath.Join(t.cfg.GoDir, "bin", "go") }

// goEnv is the complete environment of the Go toolchain: nothing is
// inherited, and every cache starts empty below scratch, so a build depends
// only on the toolchain, the checkout and the modules go.sum names.
func (t *toolchains) goEnv(scratch string) ([]string, error) {
	dir := func(name string) string { return filepath.Join(scratch, name) }
	for _, d := range []string{"home", "tmp"} {
		if err := os.MkdirAll(dir(d), 0o700); err != nil {
			return nil, err
		}
	}
	// `go telemetry off`. Otherwise go leaves a detached process behind
	// that writes to HOME while the work directory is being removed.
	telemetry := filepath.Join(dir("home"), ".config", "go", "telemetry")
	if err := os.MkdirAll(telemetry, 0o700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(telemetry, "mode"), []byte("off"), 0o600); err != nil {
		return nil, err
	}
	env := []string{
		"PATH=" + filepath.Join(t.cfg.GoDir, "bin"),
		"HOME=" + dir("home"), "USERPROFILE=" + dir("home"),
		"TMPDIR=" + dir("tmp"), "TMP=" + dir("tmp"), "TEMP=" + dir("tmp"),
		"GOPATH=" + dir("gopath"), "GOMODCACHE=" + dir("mod"), "GOCACHE=" + dir("cache"),
		"GOENV=off", "GOTOOLCHAIN=local", "GOWORK=off", "CGO_ENABLED=0",
		// So the work directory can be deleted.
		"GOFLAGS=-modcacherw",
		// No "direct" fallback: that would run VCS tools.
		"GOPROXY=https://proxy.golang.org",
	}
	if v, ok := os.LookupEnv("SYSTEMROOT"); ok { // Windows (tests)
		env = append(env, "SYSTEMROOT="+v)
	}
	return env, nil
}

// checkGo requires the installed toolchain to be the configured one.
func (t *toolchains) checkGo(ctx context.Context, dir string, env []string) error {
	cmd := exec.CommandContext(ctx, t.goCmd(), "env", "GOVERSION")
	cmd.Dir, cmd.Env = dir, env
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("go toolchain %s: %w", t.cfg.GoDir, err)
	}
	if got := strings.TrimSpace(string(out)); got != t.cfg.GoVersion {
		return fmt.Errorf("installed Go toolchain mismatch: %s is %q, the config pins %q", t.cfg.GoDir, got, t.cfg.GoVersion)
	}
	return nil
}

func digestFile(path string) (Digest, error) {
	f, err := os.Open(path)
	if err != nil {
		return Digest{}, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return Digest{}, err
	}
	return Digest{SHA256: hex.EncodeToString(h.Sum(nil)), Size: n}, nil
}
