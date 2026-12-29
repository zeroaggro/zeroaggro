//go:build !windows

package updatestate

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestCheckFileUnix(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CheckFile(path); err != nil {
		t.Fatalf("0644: %v", err)
	}
	for _, mode := range []os.FileMode{0o664, 0o646, 0o666} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		var ipe *InsecurePathError
		if err := CheckFile(path); !errors.As(err, &ipe) {
			t.Errorf("mode %04o: err = %v, want InsecurePathError", mode, err)
		}
	}
	os.Chmod(path, 0o600)
	link := filepath.Join(dir, "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if err := CheckFile(link); err == nil {
		t.Error("a symlink passed")
	}
	if os.Geteuid() == 0 {
		if err := os.Chown(path, 4321, 4321); err != nil {
			t.Fatal(err)
		}
		var ipe *InsecurePathError
		if err := CheckFile(path); !errors.As(err, &ipe) {
			t.Errorf("a file owned by another uid: err = %v", err)
		}
	}
}

func TestCheckDirUnix(t *testing.T) {
	base := t.TempDir()
	private := filepath.Join(base, "private")
	if err := MkDir(private); err != nil {
		t.Fatal(err)
	}
	if err := CheckDir(private); err != nil {
		t.Fatalf("a new state dir: %v", err)
	}
	for _, mode := range []os.FileMode{0o770, 0o707, 0o720, 0o702} {
		dir := filepath.Join(base, mode.String())
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}
		var ide *InsecureDirError
		if err := CheckDir(dir); !errors.As(err, &ide) {
			t.Errorf("mode %04o: err = %v, want InsecureDirError", mode, err)
		}
	}
	if err := os.Mkdir(filepath.Join(base, "ok"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := CheckDir(filepath.Join(base, "ok")); err != nil {
		t.Errorf("0755: %v", err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(private, link); err != nil {
		t.Fatal(err)
	}
	if err := CheckDir(link); err == nil {
		t.Error("a symlinked state dir passed")
	}
	if os.Geteuid() == 0 {
		other := filepath.Join(base, "other")
		if err := os.Mkdir(other, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(other, 4321, 4321); err != nil {
			t.Fatal(err)
		}
		var ide *InsecureDirError
		if err := CheckDir(other); !errors.As(err, &ide) {
			t.Errorf("a dir owned by another uid: err = %v, want InsecureDirError", err)
		}
	}
}

func TestCheckAncestors(t *testing.T) {
	base := t.TempDir()
	mk := func(rel string, mode os.FileMode) string {
		t.Helper()
		dir := filepath.Join(base, rel)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	file := func(dir string) string {
		t.Helper()
		p := filepath.Join(dir, "f")
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	ok := file(mk("ok/a", 0o755))
	if err := CheckFileTree(ok); err != nil {
		t.Fatalf("a private tree: %v", err)
	}
	if err := CheckDirTree(filepath.Dir(ok)); err != nil {
		t.Fatalf("a private dir tree: %v", err)
	}

	// A directory above that others can write: they could rename a/ away
	// and put their own in its place.
	mk("open", 0o777)
	open := file(mk("open/a", 0o755))
	var ipe *InsecurePathError
	if err := CheckFileTree(open); !errors.As(err, &ipe) || ipe.Path != filepath.Join(base, "open") {
		t.Errorf("under a world-writable dir: %v", err)
	}
	// Sticky (as /tmp): others cannot rename entries they do not own.
	mk("sticky", 0o777|os.ModeSticky)
	sticky := file(mk("sticky/a", 0o755))
	if err := CheckFileTree(sticky); err != nil {
		t.Errorf("under a sticky dir: %v", err)
	}
	// A symlink above: the real path must be configured.
	if err := os.Symlink(filepath.Join(base, "ok"), filepath.Join(base, "link")); err != nil {
		t.Fatal(err)
	}
	if err := CheckFileTree(filepath.Join(base, "link", "a", "f")); !errors.As(err, &ipe) {
		t.Errorf("through a symlinked dir: %v", err)
	}
	if os.Geteuid() == 0 {
		other := mk("other", 0o755)
		inner := file(mk("other/a", 0o755))
		if err := os.Chown(other, 4321, 4321); err != nil {
			t.Fatal(err)
		}
		if err := CheckFileTree(inner); !errors.As(err, &ipe) {
			t.Errorf("under a dir another uid owns: %v", err)
		}
	}
}

// TestLockExcludesAnotherOpenFileDescription: flock locks belong to the
// open file description, so a second open of the same file is excluded
// even in the same process.
func TestLockExcludesAnotherOpenFileDescription(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if busy, err := TryLock(f); err != nil || busy {
		t.Fatalf("first lock: busy=%v err=%v", busy, err)
	}
	g, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	if busy, _ := TryLock(g); !busy {
		t.Fatal("a second open file description got the lock")
	}
	Unlock(f)
	if busy, err := TryLock(g); busy || err != nil {
		t.Fatalf("lock after unlock: busy=%v err=%v", busy, err)
	}
}
