package release

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"time"
)

// The dashboard build (npm ci, Vite) executes code from every npm package
// it depends on. It must not run as the user that can read the signing
// key, and it must not be able to touch the Go sources or toolchain the
// agent is built from. So the signer runs
//
//	sudo -n -u <ui_user> zeroaggro-sign build-ui ...
//
// and the two processes exchange nothing but tar streams: public/ui in,
// dist/ out. No directory is shared.

// uiBuildTimeout bounds BuildUI on its own, whatever its caller does.
const uiBuildTimeout = 10 * time.Minute

// uiDirPrefix names BuildUI's work directories.
const uiDirPrefix = "zeroaggro-ui-"

// UIBuild is the input of BuildUI.
type UIBuild struct {
	// NodeDir is an unpacked official Node.js archive (Linux layout).
	NodeDir string
	// NodeVersion is the version NodeDir must have ("v22.24.0").
	NodeVersion string
	// WorkDir is the home of the build user, for nothing but these builds:
	// BuildUI deletes everything in it.
	WorkDir string

	endProcesses func() error // nil: endOwnProcesses
}

// Validate checks the shape of the toolchain fields.
func (b UIBuild) Validate() error {
	if !isAbs(b.NodeDir) {
		return fmt.Errorf("release: node dir must be an absolute path, got %q", b.NodeDir)
	}
	if !nodeVersionRE.MatchString(b.NodeVersion) {
		return fmt.Errorf("release: node version must look like v22.24.0, got %q", b.NodeVersion)
	}
	return nil
}

// BuildUI reads a tar of public/ui from in, runs npm ci and npm run build
// on it with the pinned Node, and writes a tar of dist/ to out. The caller
// keeps in open until it has the result: end of file means the caller is
// gone (or gave up) and stops the build. A signal could not do that, since
// the signer may not signal sudo or another user's processes.
//
// Packages may leave detached processes and files behind to change later
// builds. So BuildUI ends every other process of the current user and
// empties WorkDir before the build and on every way out.
func BuildUI(ctx context.Context, b UIBuild, in io.Reader, out, progress io.Writer) error {
	if err := b.Validate(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeoutCause(ctx, uiBuildTimeout, fmt.Errorf("the dashboard build took longer than %s", uiBuildTimeout))
	defer cancel()

	end := b.endProcesses
	if end == nil {
		end = endOwnProcesses
	}
	clean := func() error {
		if err := end(); err != nil {
			return err
		}
		return emptyDir(b.WorkDir)
	}
	// Needed here too: the last run may have been killed. The signer's lock
	// allows one at a time.
	if err := clean(); err != nil {
		return fmt.Errorf("cleaning up after the last build: %w", err)
	}
	defer clean()
	work, err := os.MkdirTemp(b.WorkDir, uiDirPrefix)
	if err != nil {
		return err
	}
	src := filepath.Join(work, "ui")
	for _, d := range []string{src, filepath.Join(work, "home"), filepath.Join(work, "tmp")} {
		if err := os.Mkdir(d, 0o700); err != nil {
			return err
		}
	}
	if err := unpackTree(in, src); err != nil {
		return fmt.Errorf("reading public/ui: %w", err)
	}
	ctx, gone := context.WithCancelCause(ctx)
	defer gone(nil)
	go func() {
		io.Copy(io.Discard, in)
		gone(errors.New("the signer closed the connection"))
	}()

	bin := filepath.Join(b.NodeDir, "bin")
	env := []string{
		"PATH=" + bin + ":/usr/bin:/bin",
		"HOME=" + filepath.Join(work, "home"),
		"TMPDIR=" + filepath.Join(work, "tmp"),
		"npm_config_cache=" + filepath.Join(work, "npm"),
		"npm_config_update_notifier=false",
		"LC_ALL=C",
	}
	node := func(stdout io.Writer, args ...string) error {
		cmd := exec.CommandContext(ctx, filepath.Join(bin, "node"), args...)
		cmd.Dir, cmd.Env = src, env
		cmd.Stdout, cmd.Stderr = stdout, progress
		cmd.WaitDelay = 10 * time.Second
		killTree(cmd)
		if err := cmd.Run(); err != nil {
			return errors.Join(err, context.Cause(ctx))
		}
		return nil
	}
	var version bytes.Buffer
	if err := node(&version, "--version"); err != nil {
		return fmt.Errorf("node in %s: %w", b.NodeDir, err)
	}
	if got := strings.TrimSpace(version.String()); got != b.NodeVersion {
		return fmt.Errorf("installed Node toolchain mismatch: %s is %q, the config pins %q", b.NodeDir, got, b.NodeVersion)
	}
	npm := filepath.Join(b.NodeDir, "lib", "node_modules", "npm", "bin", "npm-cli.js")
	if err := node(progress, npm, "ci", "--no-audit", "--no-fund"); err != nil {
		return fmt.Errorf("npm ci: %w", err)
	}
	if err := node(progress, npm, "run", "build"); err != nil {
		return fmt.Errorf("npm run build: %w", err)
	}
	// Nothing may change dist/ while it is packed.
	if err := end(); err != nil {
		return err
	}
	return packTree(out, filepath.Join(src, "dist"))
}

// emptyDir deletes everything in dir, whatever modes a package left on the
// directories, dir included. WalkDir does not follow symbolic links.
func emptyDir(dir string) error {
	filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			os.Chmod(path, 0o700) // before WalkDir reads it
		}
		return nil // what stays locked fails the removal below
	})
	entries, err := os.ReadDir(dir)
	for _, e := range entries {
		err = errors.Join(err, os.RemoveAll(filepath.Join(dir, e.Name())))
	}
	return err
}

// sudoUIBuild runs BuildUI as cfg.UIUser and unpacks its result into
// uiDir/dist.
func sudoUIBuild(ctx context.Context, cfg RebuildConfig, uiDir string) error {
	me, err := user.Current()
	if err != nil {
		return err
	}
	if me.Username == cfg.UIUser {
		return fmt.Errorf("rebuild.ui_user %q is the signer's own user; npm packages must not run next to the signing key", cfg.UIUser)
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	return exchangeUI(ctx, exec.CommandContext(ctx, "sudo", "-n", "-u", cfg.UIUser, "--",
		self, "build-ui", "--user", cfg.UIUser, "--node-dir", cfg.NodeDir, "--node-version", cfg.NodeVersion), uiDir)
}

// exchangeUI speaks BuildUI's protocol with cmd (made with
// exec.CommandContext): uiDir as a tar on stdin, held open until cmd ends,
// and a tar of dist/ on stdout, unpacked into uiDir/dist.
func exchangeUI(ctx context.Context, cmd *exec.Cmd, uiDir string) error {
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout := &cappedBuffer{max: 2 * maxTreeBytes} // contents plus tar headers
	stderr := &tailBuffer{max: 4 << 10}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.Cancel = stdin.Close
	cmd.WaitDelay = 15 * time.Second
	if err := cmd.Start(); err != nil {
		return err
	}
	packErr := packTree(stdin, uiDir)
	if packErr != nil {
		stdin.Close()
	}
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("%w: %s", errors.Join(err, context.Cause(ctx), packErr), strings.TrimSpace(string(stderr.b)))
	}
	if packErr != nil {
		return packErr
	}
	dist := filepath.Join(uiDir, "dist")
	if err := os.Mkdir(dist, 0o700); err != nil {
		return err
	}
	if err := unpackTree(&stdout.b, dist); err != nil {
		return fmt.Errorf("reading dist: %w", err)
	}
	return nil
}

// cappedBuffer fails the write that would grow it past max.
type cappedBuffer struct {
	b   bytes.Buffer
	max int
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if c.b.Len()+len(p) > c.max {
		return 0, fmt.Errorf("output larger than %d bytes", c.max)
	}
	return c.b.Write(p)
}

// tailBuffer keeps the last max bytes.
type tailBuffer struct {
	b   []byte
	max int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if over := len(t.b) - t.max; over > 0 {
		t.b = append(t.b[:0], t.b[over:]...)
	}
	return len(p), nil
}
