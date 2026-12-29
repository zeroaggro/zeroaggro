package hostupdate

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/updatestate"
	zapi "github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/webui"
)

// call is one command the fake runner saw.
type call struct {
	argv []string
	env  []string
}

// fakeRunner answers commands by their argv (joined by spaces).
type fakeRunner struct {
	calls   []call
	answers map[string]string
	errs    map[string]error
	// after runs after the command with that key.
	after map[string]func()
}

func (r *fakeRunner) Run(_ context.Context, argv, env []string) ([]byte, error) {
	r.calls = append(r.calls, call{argv: argv, env: env})
	key := strings.Join(argv, " ")
	if f := r.after[key]; f != nil {
		defer f()
	}
	if err := r.errs[key]; err != nil {
		return nil, err
	}
	out, ok := r.answers[key]
	if !ok {
		return nil, fmt.Errorf("unexpected command %q", key)
	}
	return []byte(out), nil
}

func (r *fakeRunner) argvs() []string {
	var out []string
	for _, c := range r.calls {
		out = append(out, strings.Join(c.argv, " "))
	}
	return out
}

// dockerFixture is a private host: a Compose project directory with one
// compose file and its .env, docker and backup binaries, a home and a
// plugin directory, all owned by this process's user.
type dockerFixture struct {
	d   *Docker
	r   *fakeRunner
	cfg Config
	// base holds everything; bin the binaries (the pinned PATH's stand-in).
	base, bin, home, plugins string
	// version is the Compose version check; compose the argv prefix of
	// every compose command while the override file does not exist.
	version, compose string
	// env is the environment every command must get.
	env []string
}

const testComposeFile = "services:\n  cloud:\n    image: ${ZEROAGGRO_CLOUD_IMAGE}\n"

func mkdirs(t *testing.T, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		if err := updatestate.MkDir(d); err != nil {
			t.Fatal(err)
		}
	}
}

func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func newDockerFixture(t *testing.T) *dockerFixture {
	t.Helper()
	base := t.TempDir()
	f := &dockerFixture{base: base, bin: filepath.Join(base, "bin"), home: filepath.Join(base, "root"), plugins: filepath.Join(base, "plugins")}
	project := filepath.Join(base, "deploy")
	mkdirs(t, project, f.bin, f.home, f.plugins)
	writeFile(t, filepath.Join(project, "compose.yaml"), testComposeFile, 0o600)
	writeFile(t, filepath.Join(project, ".env"), "ZEROAGGRO_CLOUD_IMAGE=git.example.com/acme/zeroaggro-cloud:v1.0.0\n", 0o600)
	writeFile(t, filepath.Join(f.bin, "docker"), "#!/bin/sh\n", 0o755)
	writeFile(t, filepath.Join(f.bin, "backup"), "#!/bin/sh\n", 0o755)
	writeFile(t, filepath.Join(f.plugins, "docker-compose"), "#!/bin/sh\n", 0o755)
	f.cfg = Config{
		Component: "cloud", Repository: testRepo, Docker: filepath.Join(f.bin, "docker"),
		BackupCommand: []string{filepath.Join(f.bin, "backup"), "start", "zeroaggro-backup"}, BackupTimeout: time.Minute,
		Compose: Compose{
			ProjectDir: project, Files: []string{filepath.Join(project, "compose.yaml")}, Service: "cloud",
			EnvFile: filepath.Join(project, ".env"), OverrideFile: filepath.Join(project, "image.yaml"),
		},
	}
	f.r = &fakeRunner{answers: map[string]string{}, errs: map[string]error{}, after: map[string]func(){}}
	f.d = NewDocker(f.cfg)
	f.d.run = f.r
	f.d.host = dockerHost{home: f.home, pathDirs: []string{f.bin}, pluginDirs: []string{f.plugins}}
	f.version = f.cfg.Docker + " compose version --short"
	f.r.answers[f.version] = "2.29.1\n"
	c := f.cfg.Compose
	f.compose = f.cfg.Docker + " compose --project-directory " + c.ProjectDir + " --file " + c.Files[0] + " --env-file " + c.EnvFile
	realBin, err := filepath.EvalSymlinks(f.bin)
	if err != nil {
		t.Fatal(err)
	}
	f.env = []string{"PATH=" + realBin, "HOME=" + f.home, "DOCKER_HOST=unix:///var/run/docker.sock"}
	return f
}

// preflightFixture is a dockerFixture set up as installed: the override
// file exists (neutral), .env names it last in COMPOSE_FILE, and Compose
// answers the three config commands of Preflight alike.
type preflightFixture struct {
	*dockerFixture
	// baseCfg is the config without the override file, managed the
	// updater's own, plain a plain "docker compose config" in the project
	// directory.
	baseCfg, managed, plain string
}

func newPreflightFixture(t *testing.T) *preflightFixture {
	t.Helper()
	f := &preflightFixture{dockerFixture: newDockerFixture(t)}
	c := f.cfg.Compose
	writeFile(t, c.OverrideFile, "services: {}\n", 0o600)
	writeFile(t, c.EnvFile, "ZEROAGGRO_CLOUD_IMAGE=git.example.com/acme/zeroaggro-cloud:v1.0.0\nCOMPOSE_FILE="+
		c.Files[0]+listSep+c.OverrideFile+"\n", 0o600)
	f.baseCfg = f.compose + " config --format json"
	f.managed = f.cfg.Docker + " compose --project-directory " + c.ProjectDir + " --file " + c.Files[0] +
		" --file " + c.OverrideFile + " --env-file " + c.EnvFile + " config --format json"
	f.plain = f.cfg.Docker + " compose config --format json"
	f.r.answers[f.baseCfg] = configJSON(testRepo + ":v1.0.0")
	f.r.answers[f.managed] = configJSON(testRepo + ":v1.0.0")
	f.r.answers[f.plain] = configJSON(testRepo + ":v1.0.0")
	return f
}

// configJSON is "docker compose config --format json" for a cloud service
// with image and a postgres service it depends on.
func configJSON(image string) string {
	return `{"name":"deploy","services":{"cloud":{"image":"` + image + `","depends_on":{"postgres":{}}},"postgres":{"image":"postgres:17"}}}`
}

// code is err's status code ("" for none).
func code(err error) string { return codeOr(err, "") }

func TestDockerInspectArgvAndEnvironment(t *testing.T) {
	f := newDockerFixture(t)
	t.Setenv("DOCKER_HOST", "tcp://evil:2375")
	t.Setenv("COMPOSE_FILE", "/tmp/evil.yaml")
	t.Setenv("ZEROAGGRO_CLOUD_IMAGE", "evil@sha256:0")
	cid := strings.Repeat("c", 64)
	f.r.answers[f.compose+" ps --all --quiet cloud"] = cid + "\n"
	f.r.answers[f.cfg.Docker+" container inspect "+cid] = `[{"Id":"` + cid + `","Image":"` + imageID('a') +
		`","RestartCount":2,"State":{"Running":true,"Status":"running"},"Config":{"User":"65532"},"Name":"/zeroaggro-cloud-1"}]`
	f.r.answers[f.cfg.Docker+" image inspect "+imageID('a')] = `[{"Id":"` + imageID('a') + `","RepoDigests":["` +
		testRepo + `@` + digest('a') + `"],"Config":{"Labels":{"org.opencontainers.image.version":"v1.0.0"}}}]`
	c, err := f.d.Inspect(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := Container{ID: cid, ImageID: imageID('a'), Running: true, RestartCount: 2,
		RepoDigests: []string{testRepo + "@" + digest('a')}, Version: "v1.0.0", User: "65532"}
	if c.ID != want.ID || c.ImageID != want.ImageID || !c.Running || c.RestartCount != 2 ||
		!slices.Equal(c.RepoDigests, want.RepoDigests) || c.Version != "v1.0.0" || c.User != want.User {
		t.Fatalf("container %+v, want %+v", c, want)
	}
	if got := f.r.argvs(); !slices.Equal(got, []string{
		f.version,
		f.compose + " ps --all --quiet cloud",
		f.cfg.Docker + " container inspect " + cid,
		f.cfg.Docker + " image inspect " + imageID('a'),
	}) {
		t.Fatalf("argv %v", got)
	}
	// Every command gets the pinned environment and nothing else.
	for _, call := range f.r.calls {
		if !slices.Equal(call.env, f.env) {
			t.Fatalf("%v ran with environment %v, want %v", call.argv, call.env, f.env)
		}
	}

	// No container; several; something that is not an ID.
	for out, ok := range map[string]bool{"": true, cid + "\n" + cid + "\n": false, "--help\n": false} {
		f.r.answers[f.compose+" ps --all --quiet cloud"] = out
		c, err := f.d.Inspect(t.Context())
		if ok && (err != nil || c.ID != "") || !ok && err == nil {
			t.Errorf("ps printed %q: %+v %v", out, c, err)
		}
	}
}

func TestDockerComposeNamesEveryFile(t *testing.T) {
	f := newDockerFixture(t)
	second := filepath.Join(f.cfg.Compose.ProjectDir, "compose.prod.yaml")
	writeFile(t, second, "services:\n  cloud:\n    restart: always\n", 0o600)
	f.d.cfg.Compose.Files = append(f.d.cfg.Compose.Files, second)
	// The --file list sits before --env-file, in config order.
	want := f.cfg.Docker + " compose --project-directory " + f.cfg.Compose.ProjectDir + " --file " + f.cfg.Compose.Files[0] +
		" --file " + second + " --env-file " + f.cfg.Compose.EnvFile + " ps --all --quiet cloud"
	f.r.answers[want] = ""
	if _, err := f.d.Inspect(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := f.r.argvs(); got[len(got)-1] != want {
		t.Fatalf("argv %v, want %s", got, want)
	}
}

func TestDockerPullOnlyWhenMissing(t *testing.T) {
	f := newDockerFixture(t)
	ref, err := NewImageRef(testRepo, digest('b'))
	if err != nil {
		t.Fatal(err)
	}
	inspect := f.cfg.Docker + " image inspect " + ref.String()
	pull := f.cfg.Docker + " pull --quiet " + ref.String()
	present := `[{"Id":"` + imageID('b') + `","RepoDigests":["` + ref.String() + `"]}]`

	// Present: no pull.
	f.r.answers[inspect] = present
	if id, err := f.d.Pull(t.Context(), ref); err != nil || id != imageID('b') {
		t.Fatalf("pull: %q %v", id, err)
	}
	if got := f.r.argvs(); !slices.Equal(got, []string{f.version, inspect}) {
		t.Fatalf("argv %v", got)
	}

	// Missing: pulled by digest, then inspected again.
	f.r.calls = nil
	f.r.errs[inspect] = errors.New("No such image")
	f.r.answers[pull] = ref.String() + "\n"
	f.r.after[pull] = func() { delete(f.r.errs, inspect) }
	if id, err := f.d.Pull(t.Context(), ref); err != nil || id != imageID('b') {
		t.Fatalf("pull: %q %v", id, err)
	}
	if got := f.r.argvs(); !slices.Equal(got, []string{inspect, pull, inspect}) {
		t.Fatalf("argv %v", got)
	}

	// An image that does not carry the digest is pulled, and refused if it
	// still does not.
	f.r.answers[inspect] = `[{"Id":"` + imageID('b') + `","RepoDigests":[]}]`
	if _, err := f.d.Pull(t.Context(), ref); err == nil {
		t.Fatal("an image without the pulled digest passed")
	}
	if _, err := f.d.Pull(t.Context(), ImageRef{}); err == nil {
		t.Fatal("pulled the zero reference")
	}
}

func TestDockerSwitchWritesOnlyTheDigest(t *testing.T) {
	f := newPreflightFixture(t)
	ref, _ := NewImageRef(testRepo, digest('b'))
	c := f.cfg.Compose
	up := f.cfg.Docker + " compose --project-directory " + c.ProjectDir + " --file " + c.Files[0] +
		" --file " + c.OverrideFile + " --env-file " + c.EnvFile + " up --detach --no-deps cloud"
	f.r.answers[up] = ""
	f.r.answers[f.managed] = configJSON(ref.String())
	f.r.answers[f.plain] = configJSON(ref.String())
	if err := f.d.Switch(t.Context(), ref); err != nil {
		t.Fatal(err)
	}
	// After writing the file, it checks that a plain docker compose runs
	// the new image too, and only then recreates the service.
	if got, want := f.r.argvs(), []string{f.version, f.managed, f.plain, up}; !slices.Equal(got, want) {
		t.Fatalf("argv %v, want %v", got, want)
	}
	for _, c := range f.r.calls {
		if !slices.Equal(c.env, f.env) {
			t.Errorf("%v: env %v, want %v", c.argv, c.env, f.env)
		}
	}
	raw, err := os.ReadFile(c.OverrideFile)
	if err != nil {
		t.Fatal(err)
	}
	if want := "# Written by zeroaggro-updater: the image it installed. Do not edit.\nservices:\n  cloud:\n    image: \"" + ref.String() + "\"\n"; string(raw) != want {
		t.Fatalf("override file %q, want %q", raw, want)
	}
	if fi, _ := os.Stat(c.OverrideFile); os.PathSeparator == '/' && fi.Mode().Perm() != 0o600 {
		t.Errorf("override mode %v, want 0600", fi.Mode().Perm())
	}
	if err := updatestate.CheckFile(c.OverrideFile); err != nil {
		t.Errorf("override file: %v", err)
	}
	// It is a compose file the updater's own checks accept.
	if err := checkComposeModel(c.OverrideFile); err != nil {
		t.Errorf("override file: %v", err)
	}

	// A failing "compose up" is reported, and it may have changed things.
	f.r.errs[up] = errors.New("exit status 1")
	if err := f.d.Switch(t.Context(), ref); err == nil || errors.Is(err, ErrNotSwitched) {
		t.Fatalf("a failed compose up: %v", err)
	}
	if err := f.d.Switch(t.Context(), ImageRef{}); !errors.Is(err, ErrNotSwitched) {
		t.Fatalf("switched to the zero reference: %v", err)
	}
}

// TestDockerSwitchChecksPlainCompose: before the first install the
// override file is neutral, so Preflight cannot tell whether a plain
// docker compose reads it. Switch checks once the file names the new
// image, and on a mismatch writes the previous file back and changes
// nothing (ErrNotSwitched, compose_plain_mismatch: nothing blamed).
func TestDockerSwitchChecksPlainCompose(t *testing.T) {
	ref, _ := NewImageRef(testRepo, digest('b'))
	old, _ := NewImageRef(testRepo, digest('a'))
	for name, tc := range map[string]struct {
		previous string // the override file before the switch
		setup    func(f *preflightFixture)
	}{
		// The plain Compose skips the override file (e.g. a second,
		// YAML-style COMPOSE_FILE line): it still runs .env's image.
		"plain ignores the override": {"services: {}\n", func(f *preflightFixture) {
			f.r.answers[f.managed] = configJSON(ref.String())
			f.r.answers[f.plain] = configJSON(testRepo + ":v1.0.0")
		}},
		"after an install, plain ignores the override": {string(overrideContent("cloud", old)), func(f *preflightFixture) {
			f.r.answers[f.managed] = configJSON(ref.String())
			f.r.answers[f.plain] = configJSON(old.String())
		}},
		// Both agree, but neither runs the new image.
		"neither runs the new image": {"services: {}\n", func(f *preflightFixture) {
			f.r.answers[f.managed] = configJSON(testRepo + ":v1.0.0")
			f.r.answers[f.plain] = configJSON(testRepo + ":v1.0.0")
		}},
		"plain config fails": {"services: {}\n", func(f *preflightFixture) {
			f.r.answers[f.managed] = configJSON(ref.String())
			f.r.errs[f.plain] = errors.New("exit status 15")
		}},
		"plain output is not JSON": {"services: {}\n", func(f *preflightFixture) {
			f.r.answers[f.managed] = "{"
			f.r.answers[f.plain] = "{"
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newPreflightFixture(t)
			c := f.cfg.Compose
			writeFile(t, c.OverrideFile, tc.previous, 0o600)
			tc.setup(f)
			err := f.d.Switch(t.Context(), ref)
			if !errors.Is(err, ErrNotSwitched) || code(err) != codeComposePlainMismatch {
				t.Fatalf("switch: %v (code %q), want ErrNotSwitched with %s", err, code(err), codeComposePlainMismatch)
			}
			for _, a := range f.r.argvs() {
				if strings.Contains(a, " up ") {
					t.Fatalf("ran %s", a)
				}
			}
			raw, err := os.ReadFile(c.OverrideFile)
			if err != nil || string(raw) != tc.previous {
				t.Fatalf("override file %q (%v), want the previous %q", raw, err, tc.previous)
			}
			if err := updatestate.CheckFile(c.OverrideFile); err != nil {
				t.Errorf("override file: %v", err)
			}
		})
	}

	t.Run("no override file", func(t *testing.T) {
		f := newPreflightFixture(t)
		if err := os.Remove(f.cfg.Compose.OverrideFile); err != nil {
			t.Fatal(err)
		}
		err := f.d.Switch(t.Context(), ref)
		if !errors.Is(err, ErrNotSwitched) || code(err) != codeComposePlainMismatch {
			t.Fatalf("switch: %v (code %q)", err, code(err))
		}
		if _, err := os.Lstat(f.cfg.Compose.OverrideFile); err == nil {
			t.Fatal("wrote the override file anyway")
		}
		if got := f.r.argvs(); !slices.Equal(got, []string{f.version}) {
			t.Fatalf("ran %v", got)
		}
	})
}

func TestDockerSwitchChangesNothingOnAFailedCheck(t *testing.T) {
	f := newDockerFixture(t)
	ref, _ := NewImageRef(testRepo, digest('b'))
	if err := os.Remove(f.cfg.Compose.EnvFile); err != nil {
		t.Fatal(err)
	}
	err := f.d.Switch(t.Context(), ref)
	if !errors.Is(err, ErrNotSwitched) || code(err) != codeComposeInvalid {
		t.Fatalf("switch without an env file: %v (code %q)", err, code(err))
	}
	if len(f.r.calls) != 0 {
		t.Fatalf("ran %v", f.r.argvs())
	}
	if _, err := os.Stat(f.cfg.Compose.OverrideFile); err == nil {
		t.Fatal("wrote the override file anyway")
	}
}

func TestDockerSwitchRefusesAProjectOthersCanChange(t *testing.T) {
	if os.PathSeparator != '/' {
		t.Skip("Unix modes")
	}
	for name, breakIt := range map[string]func(f *dockerFixture){
		"env file":     func(f *dockerFixture) { os.Chmod(f.cfg.Compose.EnvFile, 0o666) },
		"compose file": func(f *dockerFixture) { os.Chmod(f.cfg.Compose.Files[0], 0o620) },
		"project dir":  func(f *dockerFixture) { os.Chmod(f.cfg.Compose.ProjectDir, 0o777) },
		"ancestor":     func(f *dockerFixture) { os.Chmod(f.base, 0o777) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newDockerFixture(t)
			ref, _ := NewImageRef(testRepo, digest('b'))
			breakIt(f)
			t.Cleanup(func() { os.Chmod(f.base, 0o700) })
			err := f.d.Switch(t.Context(), ref)
			if !errors.Is(err, ErrNotSwitched) || code(err) != codeComposeInsecure {
				t.Fatalf("switch: %v (code %q)", err, code(err))
			}
			if len(f.r.calls) != 0 {
				t.Fatalf("ran %v", f.r.argvs())
			}
			if _, err := os.Stat(f.cfg.Compose.OverrideFile); err == nil {
				t.Fatal("wrote the override file anyway")
			}
		})
	}
}

func TestDockerPreflight(t *testing.T) {
	f := newPreflightFixture(t)
	if err := f.d.Preflight(t.Context()); err != nil {
		t.Fatalf("a private host: %v", err)
	}
	// The service check, then the updater's and the plain config, all with
	// the pinned environment and nothing written.
	if got := f.r.argvs(); !slices.Equal(got, []string{f.version, f.baseCfg, f.managed, f.plain}) {
		t.Fatalf("argv %v", got)
	}
	for _, call := range f.r.calls {
		if !slices.Equal(call.env, f.env) {
			t.Fatalf("%v ran with environment %v, want %v", call.argv, call.env, f.env)
		}
	}
	if raw, _ := os.ReadFile(f.cfg.Compose.OverrideFile); string(raw) != "services: {}\n" {
		t.Fatalf("preflight changed the override file: %q", raw)
	}
	unix := os.PathSeparator == '/'
	envWith := func(compose string) string {
		return "ZEROAGGRO_CLOUD_IMAGE=git.example.com/acme/zeroaggro-cloud:v1.0.0\n" + compose
	}
	for name, tc := range map[string]struct {
		unixOnly bool
		setup    func(t *testing.T, f *preflightFixture)
		code     string
	}{
		"relative COMPOSE_FILE entries": {false, func(t *testing.T, f *preflightFixture) {
			writeFile(t, f.cfg.Compose.EnvFile, envWith("COMPOSE_FILE=\"compose.yaml"+listSep+"image.yaml\"\n"), 0o600)
		}, ""},
		"no override file": {false, func(t *testing.T, f *preflightFixture) {
			os.Remove(f.cfg.Compose.OverrideFile)
		}, codeComposePlainMismatch},
		"no COMPOSE_FILE": {false, func(t *testing.T, f *preflightFixture) {
			writeFile(t, f.cfg.Compose.EnvFile, envWith(""), 0o600)
		}, codeComposePlainMismatch},
		"COMPOSE_FILE without the override": {false, func(t *testing.T, f *preflightFixture) {
			writeFile(t, f.cfg.Compose.EnvFile, envWith("COMPOSE_FILE="+f.cfg.Compose.Files[0]+"\n"), 0o600)
		}, codeComposePlainMismatch},
		"override not last": {false, func(t *testing.T, f *preflightFixture) {
			writeFile(t, f.cfg.Compose.EnvFile, envWith("COMPOSE_FILE="+f.cfg.Compose.OverrideFile+listSep+f.cfg.Compose.Files[0]+"\n"), 0o600)
		}, codeComposePlainMismatch},
		"COMPOSE_FILE twice": {false, func(t *testing.T, f *preflightFixture) {
			line := "COMPOSE_FILE=" + f.cfg.Compose.Files[0] + listSep + f.cfg.Compose.OverrideFile + "\n"
			writeFile(t, f.cfg.Compose.EnvFile, envWith(line+line), 0o600)
		}, codeComposePlainMismatch},
		"plain model differs": {false, func(t *testing.T, f *preflightFixture) {
			f.r.answers[f.plain] = configJSON(testRepo + ":v0.9.0")
		}, codeComposePlainMismatch},
		"plain config fails": {false, func(t *testing.T, f *preflightFixture) {
			f.r.errs[f.plain] = errors.New("exit status 14")
		}, codeComposePlainMismatch},
		"managed config fails": {false, func(t *testing.T, f *preflightFixture) {
			f.r.errs[f.managed] = errors.New("exit status 15")
		}, codeComposeInvalid},
		"override uses include": {false, func(t *testing.T, f *preflightFixture) {
			writeFile(t, f.cfg.Compose.OverrideFile, "include:\n  - /tmp/other.yaml\nservices: {}\n", 0o600)
		}, codeComposeInsecure},
		"override writable by others": {true, func(t *testing.T, f *preflightFixture) {
			os.Chmod(f.cfg.Compose.OverrideFile, 0o666)
		}, codeComposeInsecure},
		"no such service": {false, func(t *testing.T, f *preflightFixture) {
			f.r.answers[f.baseCfg] = `{"services":{"postgres":{"image":"postgres:17"}}}`
		}, codeComposeInvalid},
		"config fails": {false, func(t *testing.T, f *preflightFixture) { f.r.errs[f.baseCfg] = errors.New("exit status 15") }, codeComposeInvalid},
		"default credential helper writable": {true, func(t *testing.T, f *preflightFixture) {
			writeFile(t, filepath.Join(f.bin, "docker-credential-pass"), "#!/bin/sh\n", 0o777)
		}, codeDockerInsecure},
		"second helper match writable": {true, func(t *testing.T, f *preflightFixture) {
			other := filepath.Join(f.base, "bin2")
			mkdirs(t, other)
			writeFile(t, filepath.Join(f.bin, "docker-credential-secretservice"), "#!/bin/sh\n", 0o755)
			writeFile(t, filepath.Join(other, "docker-credential-secretservice"), "#!/bin/sh\n", 0o777)
			f.d.host.pathDirs = append(f.d.host.pathDirs, other)
		}, codeDockerInsecure},
		"missing plugin dir others could create": {true, func(t *testing.T, f *preflightFixture) {
			open := filepath.Join(f.base, "open")
			mkdirs(t, open)
			os.Chmod(open, 0o777)
			f.d.host.pluginDirs = append(f.d.host.pluginDirs, filepath.Join(open, "docker", "cli-plugins"))
		}, codeDockerInsecure},
		"missing docker config dir others could create": {true, func(t *testing.T, f *preflightFixture) {
			os.Chmod(f.home, 0o777)
		}, codeDockerInsecure},
		"dangling plugin dir symlink": {true, func(t *testing.T, f *preflightFixture) {
			link := filepath.Join(f.base, "plugins2")
			if err := os.Symlink(filepath.Join(f.base, "nowhere"), link); err != nil {
				t.Fatal(err)
			}
			f.d.host.pluginDirs = append(f.d.host.pluginDirs, link)
		}, codeDockerInsecure},
		"compose too old": {false, func(t *testing.T, f *preflightFixture) { f.r.answers[f.version] = "v2.23.3\n" }, codeComposeUnsupported},
		"no compose":      {false, func(t *testing.T, f *preflightFixture) { f.r.errs[f.version] = errors.New("unknown command") }, codeComposeUnsupported},
		"include": {false, func(t *testing.T, f *preflightFixture) {
			writeFile(t, f.cfg.Compose.Files[0], "include:\n  - /tmp/other.yaml\n"+testComposeFile, 0o600)
		}, codeComposeInsecure},
		"extends.file": {false, func(t *testing.T, f *preflightFixture) {
			writeFile(t, f.cfg.Compose.Files[0], "services:\n  cloud:\n    extends:\n      file: /tmp/base.yaml\n      service: base\n", 0o600)
		}, codeComposeInsecure},
		"extends.file by alias": {false, func(t *testing.T, f *preflightFixture) {
			writeFile(t, f.cfg.Compose.Files[0], "x-base: &b\n  file: /tmp/base.yaml\n  service: base\nservices:\n  cloud:\n    extends: *b\n", 0o600)
		}, codeComposeInsecure},
		"two documents": {false, func(t *testing.T, f *preflightFixture) {
			writeFile(t, f.cfg.Compose.Files[0], testComposeFile+"---\nservices: {}\n", 0o600)
		}, codeComposeInvalid},
		"missing compose file": {false, func(t *testing.T, f *preflightFixture) { os.Remove(f.cfg.Compose.Files[0]) }, codeComposeInvalid},
		"missing backup binary": {false, func(t *testing.T, f *preflightFixture) {
			os.Remove(f.cfg.BackupCommand[0])
		}, codePreflightFailed},
		"plugin extra dir not absolute": {false, func(t *testing.T, f *preflightFixture) {
			mkdirs(t, filepath.Join(f.home, ".docker"))
			writeFile(t, filepath.Join(f.home, ".docker", "config.json"), `{"cliPluginsExtraDirs":["plugins"]}`, 0o600)
		}, codeDockerInsecure},
		"bad credential helper name": {false, func(t *testing.T, f *preflightFixture) {
			mkdirs(t, filepath.Join(f.home, ".docker"))
			writeFile(t, filepath.Join(f.home, ".docker", "config.json"), `{"credsStore":"../evil"}`, 0o600)
		}, codeDockerInsecure},
		"world-writable plugin": {true, func(t *testing.T, f *preflightFixture) {
			os.Chmod(filepath.Join(f.plugins, "docker-compose"), 0o777)
		}, codeDockerInsecure},
		"world-writable plugin dir": {true, func(t *testing.T, f *preflightFixture) { os.Chmod(f.plugins, 0o777) }, codeDockerInsecure},
		"group-writable docker config": {true, func(t *testing.T, f *preflightFixture) {
			mkdirs(t, filepath.Join(f.home, ".docker"))
			writeFile(t, filepath.Join(f.home, ".docker", "config.json"), `{}`, 0o660)
		}, codeDockerInsecure},
		"world-writable credential helper": {true, func(t *testing.T, f *preflightFixture) {
			mkdirs(t, filepath.Join(f.home, ".docker"))
			writeFile(t, filepath.Join(f.home, ".docker", "config.json"), `{"credHelpers":{"registry.example.com":"pass"}}`, 0o600)
			writeFile(t, filepath.Join(f.bin, "docker-credential-pass"), "#!/bin/sh\n", 0o777)
		}, codeDockerInsecure},
		"world-writable docker binary": {true, func(t *testing.T, f *preflightFixture) { os.Chmod(f.cfg.Docker, 0o777) }, codeBinaryInsecure},
		"world-writable backup binary": {true, func(t *testing.T, f *preflightFixture) {
			os.Chmod(f.cfg.BackupCommand[0], 0o777)
		}, codeBinaryInsecure},
		"world-writable PATH dir": {true, func(t *testing.T, f *preflightFixture) { os.Chmod(f.bin, 0o777) }, codeBinaryInsecure},
		"world-writable ancestor": {true, func(t *testing.T, f *preflightFixture) { os.Chmod(f.base, 0o777) }, codeComposeInsecure},
		"docker binary is a symlink to a writable file": {true, func(t *testing.T, f *preflightFixture) {
			other := t.TempDir()
			os.Chmod(other, 0o777)
			writeFile(t, filepath.Join(other, "docker"), "#!/bin/sh\n", 0o755)
			os.Remove(f.cfg.Docker)
			if err := os.Symlink(filepath.Join(other, "docker"), f.cfg.Docker); err != nil {
				t.Fatal(err)
			}
		}, codeBinaryInsecure},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.unixOnly && !unix {
				t.Skip("Unix modes")
			}
			f := newPreflightFixture(t)
			tc.setup(t, f)
			t.Cleanup(func() { os.Chmod(f.base, 0o700) })
			err := f.d.Preflight(t.Context())
			if code(err) != tc.code {
				t.Fatalf("preflight: %v (code %q), want code %q", err, code(err), tc.code)
			}
		})
	}
}

// A missing PATH or plugin directory under a private tree is fine; PATH
// only names the directories that exist.
func TestDockerMissingDirectories(t *testing.T) {
	f := newPreflightFixture(t)
	f.d.host.pathDirs = append(f.d.host.pathDirs, filepath.Join(f.home, "no-such-bin"))
	f.d.host.pluginDirs = append(f.d.host.pluginDirs, filepath.Join(f.plugins, "lib", "docker", "cli-plugins"))
	if err := f.d.Preflight(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, call := range f.r.calls {
		if !slices.Equal(call.env, f.env) {
			t.Fatalf("%v ran with environment %v, want %v", call.argv, call.env, f.env)
		}
	}
}

// The installation is checked again before every command: a plugin made
// writable after the first command stops the next one.
func TestDockerChecksBeforeEveryCommand(t *testing.T) {
	if os.PathSeparator != '/' {
		t.Skip("Unix modes")
	}
	f := newDockerFixture(t)
	f.r.answers[f.compose+" ps --all --quiet cloud"] = ""
	if _, err := f.d.Inspect(t.Context()); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(f.plugins, "docker-buildx"), "#!/bin/sh\n", 0o777)
	n := len(f.r.calls)
	if _, err := f.d.Inspect(t.Context()); code(err) != codeDockerInsecure {
		t.Fatalf("inspect after a plugin became writable: %v", err)
	}
	ref, _ := NewImageRef(testRepo, digest('b'))
	if err := f.d.Switch(t.Context(), ref); !errors.Is(err, ErrNotSwitched) || code(err) != codeDockerInsecure {
		t.Fatalf("switch after a plugin became writable: %v", err)
	}
	if len(f.r.calls) != n {
		t.Fatalf("ran %v", f.r.argvs()[n:])
	}
}

func TestComposeModel(t *testing.T) {
	for doc, want := range map[string]string{
		testComposeFile: "",
		"services:\n  base:\n    image: x\n  cloud:\n    extends: base\n":                 "",
		"services:\n  base:\n    image: x\n  cloud:\n    extends:\n      service: base\n": "",
		"services:\n  cloud:\n    labels:\n      extends: file\n":                         "",
		"include:\n  - x.yaml\n":                                                                          codeComposeInsecure,
		"x: &i\n  include: [x.yaml]\n<<: *i\nservices: {}\n":                                              codeComposeInsecure,
		"services:\n  cloud:\n    extends:\n      file: b.yaml\n      service: base\n":                    codeComposeInsecure,
		"x-e: &e\n  file: b.yaml\n  service: base\nservices:\n  cloud:\n    extends: *e\n":                codeComposeInsecure,
		"x-f: &f\n  file: b.yaml\nservices:\n  cloud:\n    extends:\n      <<: *f\n      service: base\n": codeComposeInsecure,
		"x-s: &s\n  extends:\n    file: b.yaml\n    service: base\nservices:\n  cloud:\n    <<: *s\n":     codeComposeInsecure,
		"services:\n  cloud:\n    extends: [a]\n":                                                         codeComposeInsecure,
		"":           codeComposeInvalid,
		"- a\n- b\n": codeComposeInvalid,
		"a: [\n":     codeComposeInvalid,
	} {
		dir := t.TempDir()
		path := filepath.Join(dir, "compose.yaml")
		writeFile(t, path, doc, 0o600)
		if got := code(checkComposeModel(path)); got != want {
			t.Errorf("%q: code %q, want %q", doc, got, want)
		}
	}
}

func TestComposeVersion(t *testing.T) {
	for out, want := range map[string][3]int{"2.29.1\n": {2, 29, 1}, "v2.24.0": {2, 24, 0}, "2.30.3-desktop.1": {2, 30, 3}} {
		v, err := parseComposeVersion(out)
		if err != nil || v != want {
			t.Errorf("%q: %v %v", out, v, err)
		}
	}
	if _, err := parseComposeVersion("Docker Compose version"); err == nil {
		t.Error("parsed a version without numbers")
	}
	if !versionBelow([3]int{2, 23, 9}, minComposeVersion) || versionBelow([3]int{2, 24, 0}, minComposeVersion) ||
		versionBelow([3]int{3, 0, 0}, minComposeVersion) || !versionBelow([3]int{1, 99, 99}, minComposeVersion) {
		t.Error("versionBelow")
	}
}

func TestDockerBackupArgv(t *testing.T) {
	f := newDockerFixture(t)
	backup := strings.Join(f.cfg.BackupCommand, " ")
	f.r.answers[backup] = ""
	if err := f.d.Backup(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := f.r.argvs(); !slices.Equal(got, []string{backup}) {
		t.Fatalf("argv %v", got)
	}
	f.r.errs[backup] = errors.New("exit status 1")
	if err := f.d.Backup(t.Context()); err == nil {
		t.Fatal("a failed backup passed")
	}
}

func TestDockerReady(t *testing.T) {
	answer := func(code int, contentType, body string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if contentType != "" {
				w.Header().Set("Content-Type", contentType)
			}
			w.WriteHeader(code)
			fmt.Fprint(w, body)
		})
	}
	const js = "application/json"
	// A relay before /readyz: its dashboard handler (pkg/webui) answers
	// every unknown path with index.html, as cmd/relay mounts it on "/".
	oldRelay := func(ui fs.FS) http.Handler {
		h, err := webui.New(ui, []byte("<!doctype html><title>relay</title>"))
		if err != nil {
			t.Fatal(err)
		}
		mux := http.NewServeMux()
		mux.Handle("/", h)
		return mux
	}
	build := fstest.MapFS{"index.html": {Data: []byte("<!doctype html><title>ZeroAggro</title><div id=app></div>")}}
	for name, tc := range map[string]struct {
		h        http.Handler
		want     string
		notFound bool // codeReadinessNotFound
	}{
		"ok":               {answer(200, js, `{"status":"ok"}`), "ok", false},
		"json parameters":  {answer(200, "application/json; charset=utf-8", `{"status":"ok"}`), "ok", false},
		"standby":          {answer(200, js, `{"status":"standby"}`), "standby", false},
		"the real handler": {zapi.NewReadiness(zapi.ReadyOK, func(context.Context) error { return nil }, nil), "ok", false},
		"unavailable":      {answer(503, js, `{"status":"unavailable"}`), "", false},
		"odd status":       {answer(200, js, `{"status":"OK!"}`), "", false},
		"redirect": {http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		}), "", false},
		"not found":        {answer(404, "text/plain", `404 page not found`), "", true},
		"old relay, build": {oldRelay(build), "", true},
		"old relay, no UI": {oldRelay(nil), "", true},
		"html":             {answer(200, "text/html; charset=utf-8", `{"status":"ok"}`), "", true},
		"no content type":  {answer(200, "", `{"status":"ok"}`), "", true},
		"not json":         {answer(200, js, `ok`), "", true},
		"other json":       {answer(200, js, `{"state":"ok"}`), "", true},
		"too large":        {answer(200, js, `{"status":"ok","x":"`+strings.Repeat("x", maxReadyBody)+`"}`), "", true},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(tc.h)
			defer srv.Close()
			f := newDockerFixture(t)
			f.d.cfg.ReadinessURL = srv.URL + "/readyz"
			got, err := f.d.Ready(t.Context())
			if got != tc.want || (tc.want == "") != (err != nil) {
				t.Fatalf("Ready = %q, %v; want %q", got, err, tc.want)
			}
			// A version without the endpoint (a relay before /readyz) says so.
			if (code(err) == codeReadinessNotFound) != tc.notFound {
				t.Fatalf("Ready error %v (code %q)", err, code(err))
			}
		})
	}
}

func TestExecRunner(t *testing.T) {
	if os.PathSeparator != '/' {
		t.Skip("Unix modes")
	}
	t.Setenv("ZEROAGGRO_SECRET", "inherited")
	dir := t.TempDir()
	bin := filepath.Join(dir, "tool")
	writeFile(t, bin, "#!/bin/sh\necho \"${ZEROAGGRO_SECRET-unset} $FOO\"\n", 0o755)

	// Only the given environment, nothing inherited (also for nil).
	out, err := (execRunner{}).Run(t.Context(), []string{bin}, []string{"FOO=bar"})
	if err != nil || string(out) != "unset bar\n" {
		t.Fatalf("run: %q %v", out, err)
	}
	if out, err := (execRunner{}).Run(t.Context(), []string{bin}, nil); err != nil || string(out) != "unset \n" {
		t.Fatalf("run with no environment: %q %v", out, err)
	}

	// A binary others can change, or one in a directory they can change,
	// is refused.
	os.Chmod(bin, 0o777)
	if _, err := (execRunner{}).Run(t.Context(), []string{bin}, nil); code(err) != codeBinaryInsecure {
		t.Fatalf("ran a world-writable binary: %v", err)
	}
	os.Chmod(bin, 0o755)
	os.Chmod(dir, 0o777)
	if _, err := (execRunner{}).Run(t.Context(), []string{bin}, nil); code(err) != codeBinaryInsecure {
		t.Fatalf("ran a binary from a world-writable directory: %v", err)
	}
	os.Chmod(dir, 0o700)

	// A symlink runs the checked real file; the link's own directory does
	// not matter, the target's does.
	links := t.TempDir()
	os.Chmod(links, 0o777)
	link := filepath.Join(links, "tool")
	if err := os.Symlink(bin, link); err != nil {
		t.Fatal(err)
	}
	if out, err := (execRunner{}).Run(t.Context(), []string{link}, nil); err != nil || string(out) != "unset \n" {
		t.Fatalf("run through a symlink: %q %v", out, err)
	}
	if _, err := (execRunner{}).Run(t.Context(), []string{filepath.Join(dir, "missing")}, nil); err == nil || code(err) != "" {
		t.Fatalf("a missing binary: %v (code %q)", err, code(err))
	}

	// Commands run in the project directory, as an operator's would.
	writeFile(t, bin, "#!/bin/sh\npwd\n", 0o755)
	project := t.TempDir()
	out, err = (execRunner{dir: project}).Run(t.Context(), []string{bin}, nil)
	if real, _ := filepath.EvalSymlinks(project); err != nil || strings.TrimSpace(string(out)) != real && strings.TrimSpace(string(out)) != project {
		t.Fatalf("ran in %q (%v), want %s", out, err, project)
	}
	if NewDocker(Config{Compose: Compose{ProjectDir: project}}).run != (execRunner{dir: project}) {
		t.Fatal("NewDocker does not run commands in the project directory")
	}
}

func TestComposeFileSetting(t *testing.T) {
	dir := t.TempDir()
	envFile := filepath.Join(dir, ".env")
	abs := func(name string) string { return filepath.Join(dir, name) }
	a, b := abs("compose.yaml"), abs("image.yaml")
	cases := map[string][]string{
		"COMPOSE_FILE=" + a + listSep + b + "\n":                              {a, b},
		"# c\n\nX=1\n  COMPOSE_FILE=compose.yaml" + listSep + "image.yaml \n": {a, b},
		"COMPOSE_FILE='" + a + "'\n":                                          {a},
		"COMPOSE_FILE=\"compose.yaml\"\n":                                     {a},
		"COMPOSE_FILE=a/../compose.yaml\n":                                    {a},
		"X=\"one line\"\nY: 'z'\nCOMPOSE_FILE=compose.yaml\n":                 {a},
		"# COMPOSE_FILE: x.yaml\nCOMPOSE_FILE=compose.yaml\n":                 {a},
		"X=a\"b\nCOMPOSE_FILE=compose.yaml\n":                                 {a},
		// Forms Compose reads, but differently or in a way this parser
		// does not follow: refused.
		"COMPOSE_FILE=compose.yaml\nCOMPOSE_FILE: x.yaml\n": nil,
		"COMPOSE_FILE: compose.yaml\n":                      nil,
		"export COMPOSE_FILE=compose.yaml\n":                nil,
		"COMPOSE_FILE =compose.yaml\n":                      nil,
		"compose_file=compose.yaml\n":                       nil,
		"COMPOSE_FILE=compose.yaml\nX=${COMPOSE_FILE}\n":    nil,
		"X=\"start\nCOMPOSE_FILE=compose.yaml\nend\"\n":     nil,
		"X='start\nCOMPOSE_FILE=compose.yaml\n'\n":          nil,
		"X=`start\nCOMPOSE_FILE=compose.yaml\n`\n":          nil,
		"X: \"start\nCOMPOSE_FILE=compose.yaml\n\"\n":       nil,
		"X=\"escaped\\\"\nCOMPOSE_FILE=compose.yaml\n\"\n":  nil,
		"":                nil,
		"X=1\n":           nil,
		"COMPOSE_FILE=\n": nil,
		"COMPOSE_FILE=compose.yaml\nCOMPOSE_FILE=x.yaml\n":      nil,
		"COMPOSE_FILE=compose.yaml" + listSep + "\n":            nil,
		"COMPOSE_FILE=${BASE}/compose.yaml\n":                   nil,
		"COMPOSE_FILE=compose.yaml # the files\n":               nil,
		"COMPOSE_FILE=\"compose.yaml\n":                         nil,
		"COMPOSE_FILE='compose.yaml\"\n":                        nil,
		"COMPOSE_FILE=compose.yaml\nCOMPOSE_PATH_SEPARATOR=,\n": nil,
	}
	if filepath.Separator == '/' {
		// An escape, not a path separator.
		cases["COMPOSE_FILE=comp\\ose.yaml\n"] = nil
	}
	for env, want := range cases {
		writeFile(t, envFile, env, 0o600)
		got, err := composeFileSetting(envFile, dir)
		if want == nil {
			if err == nil {
				t.Errorf("%q: read %v, want an error", env, got)
			}
			continue
		}
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%q: %v %v, want %v", env, got, err, want)
		}
	}
}

// In the sidecar the updater never inspects, stops or replaces its own
// container as the service.
func TestDockerRefusesItsOwnContainer(t *testing.T) {
	f := newDockerFixture(t)
	cid := strings.Repeat("c", 64)
	f.r.answers[f.compose+" ps --all --quiet cloud"] = cid + "\n"
	for _, self := range []string{cid, cid[:12]} {
		f.d.RefuseContainer(self)
		if _, err := f.d.Inspect(t.Context()); code(err) != codePreflightFailed || !strings.Contains(err.Error(), "own container") {
			t.Fatalf("self %s: Inspect %v", self, err)
		}
	}
	f.d.RefuseContainer(strings.Repeat("d", 64))
	f.r.answers[f.cfg.Docker+" container inspect "+cid] = `[{"Id":"` + cid + `","Image":"` + imageID('a') + `","State":{"Running":true}}]`
	f.r.answers[f.cfg.Docker+" image inspect "+imageID('a')] = `[{"Id":"` + imageID('a') + `"}]`
	if _, err := f.d.Inspect(t.Context()); err != nil {
		t.Fatalf("another container: %v", err)
	}
}
