//go:build unix

package release_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/release"
)

// uiHelperEnv turns the test binary into `zeroaggro-sign build-ui`;
// uiHelperUIDEnv makes it a build user of its own.
const (
	uiHelperEnv    = "ZEROAGGRO_TEST_BUILD_UI"
	uiHelperUIDEnv = "ZEROAGGRO_TEST_BUILD_UID"
)

func TestMain(m *testing.M) {
	if node, ok := os.LookupEnv(uiHelperEnv); ok {
		b := release.UIBuild{NodeDir: node, NodeVersion: "v22.24.0", WorkDir: os.Getenv("ZEROAGGRO_TEST_WORK")}
		if uid, err := strconv.Atoi(os.Getenv(uiHelperUIDEnv)); err != nil {
			b = b.KeepProcesses()
		} else if err := syscall.Setuid(uid); err != nil {
			panic(err)
		}
		if err := release.BuildUI(context.Background(), b, os.Stdin, os.Stdout, os.Stderr); err != nil {
			os.Stderr.WriteString(err.Error())
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// fakeNode is a Node directory whose node is a shell script: "npm ci" and
// "npm run build" run the given snippets in the build directory.
func fakeNode(t *testing.T, version, ci, build string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nset -eu\ncase \"$*\" in\n--version) echo " + version + " ;;\n" +
		"*/npm-cli.js\\ ci\\ *) " + ci + " ;;\n*/npm-cli.js\\ run\\ build) " + build + " ;;\n*) echo \"unexpected $*\" >&2; exit 9 ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(dir, "bin", "node"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// exchange runs the dashboard build of a small public/ui in a child
// process and returns the ui directory and the child's work directory.
func exchange(ctx context.Context, t *testing.T, node string) (ui, work string, err error) {
	t.Helper()
	work = t.TempDir()
	ui, err = exchangeIn(ctx, t, node, work)
	return ui, work, err
}

func exchangeIn(ctx context.Context, t *testing.T, node, work string, env ...string) (ui string, err error) {
	t.Helper()
	ui = t.TempDir()
	if err := os.MkdirAll(filepath.Join(ui, "src", "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ui, "src", "app.ts"), []byte("app"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, os.Args[0])
	cmd.Env = append(append(os.Environ(), uiHelperEnv+"="+node, "ZEROAGGRO_TEST_WORK="+work, "VITE_API_MODE=evil"), env...)
	return ui, release.ExchangeUI(ctx, cmd, ui)
}

func TestBuildUI(t *testing.T) {
	node := fakeNode(t, "v22.24.0", "touch installed",
		`test -f installed; test -z "${VITE_API_MODE:-}"; mkdir -p dist/assets; cp src/app.ts dist/assets/app.js; echo noise; echo page > dist/index.html`)
	ui, work, err := exchange(ctx, t, node)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"assets/app.js": "app", "index.html": "page\n"} {
		if b, err := os.ReadFile(filepath.Join(ui, "dist", name)); err != nil || string(b) != want {
			t.Errorf("dist/%s is %q, %v", name, b, err)
		}
	}
	if left, _ := os.ReadDir(work); len(left) != 0 {
		t.Errorf("the build left %v", left)
	}
}

func TestBuildUIFails(t *testing.T) {
	ok := "mkdir dist; echo x > dist/index.html"
	for _, tc := range []struct{ name, version, ci, build, want string }{
		{"other node", "v22.14.0", "true", ok, "installed Node toolchain mismatch"},
		{"npm ci fails", "v22.24.0", "echo broken lockfile >&2; exit 1", ok, "broken lockfile"},
		{"build fails", "v22.24.0", "true", "exit 3", "npm run build"},
		{"no dist", "v22.24.0", "true", "true", "dist"},
		{"empty dist", "v22.24.0", "true", "mkdir dist", "empty archive"},
		{"symlink in dist", "v22.24.0", "true", ok + "; ln -s /etc/passwd dist/x", "x is not a regular file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := exchange(ctx, t, fakeNode(t, tc.version, tc.ci, tc.build))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v, want %q", err, tc.want)
			}
		})
	}
}

// TestBuildUIStopsWithTheSigner: the signer cannot signal the build, so
// cancelling closes the stream, which must end the whole process tree.
func TestBuildUIStopsWithTheSigner(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	node := fakeNode(t, "v22.24.0", "sh -c 'echo $$ > "+pidFile+".tmp; mv "+pidFile+".tmp "+pidFile+"; exec sleep 300'", "true")
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			if _, err := os.Stat(pidFile); err == nil {
				cancel()
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	start := time.Now()
	if _, _, err := exchange(ctx, t, node); err == nil {
		t.Fatal("no error from a cancelled build")
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("took %s to stop", d)
	}
	assertEnded(t, pidFile)
}

// TestBuildUIKeepsNothingBetweenBuilds: neither a detached process nor a
// file in the build user's home reaches the next build, whether the last
// one ended normally or was killed before it could clean up, and whatever
// modes it left. What a link in the home points to stays untouched.
func TestBuildUIKeepsNothingBetweenBuilds(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("needs root to run the build as a user of its own")
	}
	const uid = 64999
	work, pids := t.TempDir(), t.TempDir()
	outside := filepath.Join(pids, "outside")
	plant := func(home string) string {
		return strings.ReplaceAll("mkdir -p H/ro/sub; echo x > H/ro/sub/f; chmod 0444 H/ro/sub/f; chmod 0555 H/ro/sub H/ro; mkdir H/none; chmod 0 H/none; ln -s "+outside+" H/link; ", "H", home)
	}
	asUser := &syscall.SysProcAttr{Setsid: true, Credential: &syscall.Credential{Uid: uid}}
	killed := exec.Command("sleep", "300") // left by a killed build
	killed.SysProcAttr = asUser
	planted := exec.Command("sh", "-ec", "mkdir "+outside+"; touch "+outside+"/f; chmod 0555 "+outside+"; "+plant(work)+"chmod 0 "+work)
	planted.SysProcAttr = asUser
	if err := errors.Join(os.Chmod(filepath.Dir(work), 0o755), os.Chown(work, uid, -1), os.Chown(pids, uid, -1),
		os.WriteFile(filepath.Join(work, ".npmrc"), nil, 0o644), planted.Run(), killed.Start()); err != nil {
		t.Fatal(err)
	}
	defer killed.Process.Kill()
	oldPID, newPID := filepath.Join(pids, "old"), filepath.Join(pids, "new")
	if err := os.WriteFile(oldPID, []byte(strconv.Itoa(killed.Process.Pid)), 0o644); err != nil {
		t.Fatal(err)
	}
	node := fakeNode(t, "v22.24.0", "test -z \"$(ls -A ../.. | grep -v ^zeroaggro-ui-)\"; "+plant("../..")+"setsid sleep 300 >/dev/null 2>&1 & echo $! > "+newPID,
		"mkdir dist; echo x > dist/index.html")
	if _, err := exchangeIn(ctx, t, node, work, uiHelperUIDEnv+"="+strconv.Itoa(uid)); err != nil {
		t.Fatal(err)
	}
	assertEnded(t, oldPID)
	assertEnded(t, newPID)
	if left, err := os.ReadDir(work); err != nil || len(left) != 0 {
		t.Fatalf("the build left %v, %v", left, err)
	}
	if fi, err := os.Stat(outside); err != nil || fi.Mode().Perm() != 0o555 {
		t.Fatalf("the cleanup followed a link: %v, %v", fi, err)
	}
	if _, err := os.Stat(filepath.Join(outside, "f")); err != nil {
		t.Fatal(err)
	}
}

// assertEnded requires the process whose id is in pidFile to be gone.
func assertEnded(t *testing.T, pidFile string) {
	t.Helper()
	pid, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	// Dead, or a zombie waiting for init.
	out, _ := exec.Command("ps", "-o", "stat=", "-p", strings.TrimSpace(string(pid))).Output()
	if st := strings.TrimSpace(string(out)); st != "" && !strings.HasPrefix(st, "Z") {
		t.Fatalf("the build still runs (state %q)", st)
	}
}
