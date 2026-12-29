package collector

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/agent/config"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// writeFile creates path (and its parents) with n bytes.
func writeFile(t *testing.T, path string, n int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, n), 0o644); err != nil {
		t.Fatal(err)
	}
}

// tree makes root/{a:100, sub/b:20, sub/deep/c:3} and returns root.
func tree(t *testing.T) string {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a"), 100)
	writeFile(t, filepath.Join(root, "sub", "b"), 20)
	writeFile(t, filepath.Join(root, "sub", "deep", "c"), 3)
	return root
}

func folderCfg(path string) config.Folder {
	return config.Folder{Name: "backups", Path: path, SourceID: "host/folder/backups", Slug: "backups", Timeout: time.Minute}
}

func collectFolder(t *testing.T, cfg config.Folder) (Result, error) {
	t.Helper()
	return NewFolder(cfg).Collect(context.Background(), now)
}

func TestFolderSizeAndMaxDepth(t *testing.T) {
	root := tree(t)
	for depth, want := range map[int]float64{0: 123, 1: 100, 2: 120, 3: 123, 9: 123} {
		cfg := folderCfg(root)
		cfg.MaxDepth = depth
		res, err := collectFolder(t, cfg)
		if err != nil {
			t.Fatalf("max_depth %d: %v", depth, err)
		}
		if issues := checkResult(t, res, "host/folder/backups"); len(issues) != 0 {
			t.Errorf("max_depth %d: issues = %+v", depth, issues)
		}
		if m := metricValues(res); len(m) != 1 || m["folder_backups_size_bytes"] != want {
			t.Errorf("max_depth %d: metrics = %v, want %v", depth, m, want)
		}
	}
}

func TestFolderThresholds(t *testing.T) {
	root := tree(t) // 123 bytes
	key := protocol.StableKey("folder:" + root)
	for _, tc := range []struct {
		warn, crit int64
		sev        protocol.Severity
	}{
		{0, 0, ""},
		{124, 0, ""},
		{123, 0, protocol.SeverityWarn},
		{100, 200, protocol.SeverityWarn},
		{100, 123, protocol.SeverityCritical},
		{0, 50, protocol.SeverityCritical},
	} {
		cfg := folderCfg(root)
		cfg.WarnBytes, cfg.CriticalBytes = tc.warn, tc.crit
		res, err := collectFolder(t, cfg)
		if err != nil {
			t.Fatal(err)
		}
		issues := checkResult(t, res, "host/folder/backups")
		o, ok := issues[key]
		if tc.sev == "" {
			if len(issues) != 0 {
				t.Errorf("%d/%d: issues = %+v", tc.warn, tc.crit, issues)
			}
			continue
		}
		if !ok || len(issues) != 1 || o.Severity != tc.sev || o.Detail != "123 bytes in regular files" {
			t.Errorf("%d/%d: issues = %+v", tc.warn, tc.crit, issues)
		}
	}
}

func TestFolderTitleUsesIECUnits(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "f"), 3<<20)
	cfg := folderCfg(root)
	cfg.WarnBytes = 2 << 20
	res, err := collectFolder(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	want := "Folder " + root + " at 3.0 MiB (warn ≥ 2.0 MiB)"
	if o := checkResult(t, res, "host/folder/backups")[protocol.StableKey("folder:"+root)]; o.Title != want {
		t.Errorf("title = %q, want %q", o.Title, want)
	}
}

func TestFolderDoesNotFollowSymlinks(t *testing.T) {
	root := tree(t)
	outside := t.TempDir()
	writeFile(t, filepath.Join(outside, "big"), 5000)
	if err := os.Symlink(outside, filepath.Join(root, "link-dir")); err != nil {
		t.Skipf("cannot create symlinks here: %v", err)
	}
	if err := os.Symlink(filepath.Join(outside, "big"), filepath.Join(root, "link-file")); err != nil {
		t.Skipf("cannot create symlinks here: %v", err)
	}
	res, err := collectFolder(t, folderCfg(root))
	if err != nil {
		t.Fatal(err)
	}
	if m := metricValues(res); m["folder_backups_size_bytes"] != 123 {
		t.Errorf("metrics = %v, want the 123 bytes without symlink targets", m)
	}
	// A symlinked root itself is resolved and walked.
	linkRoot := filepath.Join(t.TempDir(), "root-link")
	if err := os.Symlink(root, linkRoot); err != nil {
		t.Skipf("cannot create symlinks here: %v", err)
	}
	res, err = collectFolder(t, folderCfg(linkRoot))
	if err != nil {
		t.Fatal(err)
	}
	if m := metricValues(res); m["folder_backups_size_bytes"] != 123 {
		t.Errorf("symlinked root: metrics = %v", m)
	}
}

func TestFolderErrorsOmitTheSnapshot(t *testing.T) {
	root := tree(t)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, cancel2 := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel2()
	for name, tc := range map[string]struct {
		cfg config.Folder
		ctx context.Context
	}{
		"missing root":     {folderCfg(filepath.Join(root, "nope")), context.Background()},
		"root is a file":   {folderCfg(filepath.Join(root, "a")), context.Background()},
		"cancelled ctx":    {folderCfg(root), cancelled},
		"expired deadline": {folderCfg(root), expired},
	} {
		res, err := NewFolder(tc.cfg).Collect(tc.ctx, now)
		if err == nil || res.Snapshot != nil || res.Metrics != nil {
			t.Errorf("%s: res=%+v err=%v, want error and no output", name, res, err)
		}
	}
}

func TestFolderUnreadableSubdirFails(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("chmod does not restrict directory reads on Windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("root can read any directory")
	}
	root := tree(t)
	locked := filepath.Join(root, "sub", "deep")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	res, err := collectFolder(t, folderCfg(root))
	if err == nil || res.Snapshot != nil {
		t.Fatalf("res=%+v err=%v, want error", res, err)
	}
	// With max_depth stopping above it, the locked dir is not entered.
	cfg := folderCfg(root)
	cfg.MaxDepth = 2
	if _, err := collectFolder(t, cfg); err != nil {
		t.Errorf("max_depth 2: %v", err)
	}
}

// fakeEntry is a scripted fs.DirEntry.
type fakeEntry struct {
	name    string
	dir     bool
	size    int64
	infoErr error
}

func (e fakeEntry) Name() string { return e.name }
func (e fakeEntry) IsDir() bool  { return e.dir }
func (e fakeEntry) Type() fs.FileMode {
	if e.dir {
		return fs.ModeDir
	}
	return 0
}
func (e fakeEntry) Info() (fs.FileInfo, error) {
	if e.infoErr != nil {
		return nil, e.infoErr
	}
	return fakeInfo{e}, nil
}

type fakeInfo struct{ e fakeEntry }

func (i fakeInfo) Name() string       { return i.e.name }
func (i fakeInfo) Size() int64        { return i.e.size }
func (i fakeInfo) Mode() fs.FileMode  { return i.e.Type() }
func (i fakeInfo) ModTime() time.Time { return time.Time{} }
func (i fakeInfo) IsDir() bool        { return i.e.dir }
func (i fakeInfo) Sys() any           { return nil }

// walkStep is one callback of a scripted walk: an entry below the root (""
// is the root itself) and the error the walker reports for it.
type walkStep struct {
	rel   string
	entry fakeEntry
	err   error
	// wantSkip: the callback must return filepath.SkipDir.
	wantSkip bool
}

// scriptedWalk replays steps like filepath.WalkDir and stops at the first
// error the callback returns, except SkipDir.
func scriptedWalk(t *testing.T, steps []walkStep) walkFunc {
	return func(root string, fn fs.WalkDirFunc) error {
		for _, st := range steps {
			path := filepath.Join(root, st.rel)
			var d fs.DirEntry = st.entry
			if st.rel == "" && st.err != nil {
				d = nil // WalkDir passes no entry when the root cannot be read
			}
			err := fn(path, d, st.err)
			if st.wantSkip != (err == filepath.SkipDir) {
				t.Errorf("%s: callback returned %v, want SkipDir=%v", st.rel, err, st.wantSkip)
			}
			if err != nil && err != filepath.SkipDir {
				return err
			}
		}
		return nil
	}
}

func rootStep() walkStep { return walkStep{entry: fakeEntry{name: "root", dir: true}} }

func TestFolderSkipsEntriesThatVanishMidWalk(t *testing.T) {
	root := t.TempDir()
	walk := scriptedWalk(t, []walkStep{
		rootStep(),
		{rel: "a", entry: fakeEntry{name: "a", size: 100}},
		// Listed by ReadDir, deleted before Info.
		{rel: "rotated.log", entry: fakeEntry{name: "rotated.log", size: 5000, infoErr: fs.ErrNotExist}},
		// Directory deleted before it was read.
		{rel: "tmp", entry: fakeEntry{name: "tmp", dir: true}},
		{rel: "tmp", entry: fakeEntry{name: "tmp", dir: true}, err: &fs.PathError{Op: "open", Path: "tmp", Err: fs.ErrNotExist}, wantSkip: true},
		{rel: "b", entry: fakeEntry{name: "b", size: 20}},
	})
	got, err := folderSize(context.Background(), walk, root, 0)
	if err != nil || got != 120 {
		t.Fatalf("folderSize = %d, %v, want 120 without the vanished file", got, err)
	}
}

func TestFolderVanishedRootFails(t *testing.T) {
	root := t.TempDir()
	// The root is deleted between resolving it and walking it.
	walk := scriptedWalk(t, []walkStep{{err: &fs.PathError{Op: "lstat", Path: root, Err: fs.ErrNotExist}}})
	if _, err := folderSize(context.Background(), walk, root, 0); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("vanished root: error = %v, want ErrNotExist", err)
	}
	if _, err := folderSize(context.Background(), filepath.WalkDir, filepath.Join(root, "missing"), 0); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing root: error = %v, want ErrNotExist", err)
	}
}

func TestFolderOtherErrorsBelowRootFail(t *testing.T) {
	root := t.TempDir()
	denied := &fs.PathError{Op: "open", Path: "x", Err: fs.ErrPermission}
	for name, steps := range map[string][]walkStep{
		"unreadable dir": {rootStep(), {rel: "x", entry: fakeEntry{name: "x", dir: true}, err: denied}},
		"file info":      {rootStep(), {rel: "x", entry: fakeEntry{name: "x", infoErr: denied}}},
	} {
		if _, err := folderSize(context.Background(), scriptedWalk(t, steps), root, 0); !errors.Is(err, fs.ErrPermission) {
			t.Errorf("%s: error = %v, want ErrPermission", name, err)
		}
	}
}

// expiringCtx reports no error for its first n Err calls and
// context.DeadlineExceeded after that, so a deadline can expire at a chosen
// point of a walk without sleeping.
type expiringCtx struct {
	context.Context
	n int
}

func (c *expiringCtx) Err() error {
	if c.n > 0 {
		c.n--
		return nil
	}
	return context.DeadlineExceeded
}

func TestFolderTimeoutDuringWalk(t *testing.T) {
	root := tree(t) // root, a, sub, sub/b, sub/deep, sub/deep/c
	// 3 Err calls pass: the pre-check, the root and the first entry; the
	// deadline then expires inside the walk.
	ctx := &expiringCtx{Context: context.Background(), n: 3}
	if got, err := folderSize(ctx, filepath.WalkDir, root, 0); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("folderSize = %d, %v, want DeadlineExceeded", got, err)
	}
	cfg := folderCfg(root)
	cfg.Timeout = 0 // pass ctx through unchanged
	res, err := NewFolder(cfg).Collect(&expiringCtx{Context: context.Background(), n: 3}, now)
	if !errors.Is(err, context.DeadlineExceeded) || res.Snapshot != nil || res.Metrics != nil {
		t.Errorf("Collect: res=%+v err=%v, want DeadlineExceeded and no output", res, err)
	}
}

func TestFolderRootGoneAfterWalkFails(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "saves")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	// The root is listed, then renamed away (e.g. a backup rotation), so
	// every child after that vanishes and is skipped.
	inner := scriptedWalk(t, []walkStep{
		rootStep(),
		{rel: "a", entry: fakeEntry{name: "a", size: 100, infoErr: fs.ErrNotExist}},
	})
	walk := func(r string, fn fs.WalkDirFunc) error {
		if err := os.Rename(root, root+".old"); err != nil {
			t.Fatal(err)
		}
		return inner(r, fn)
	}
	if got, err := folderSize(context.Background(), walk, root, 0); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("folderSize = %d, %v, want ErrNotExist for a root that is gone after the walk", got, err)
	}
}
