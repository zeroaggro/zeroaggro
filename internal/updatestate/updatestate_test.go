package updatestate

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestWithLockExcludesAnotherHolder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	ran := false
	err := WithLock(path, 0, func() error {
		// A second handle on the same file: busy for one try and after a
		// short timeout.
		for _, timeout := range []time.Duration{0, 3 * lockPoll} {
			err := WithLock(path, timeout, func() error {
				t.Error("the second holder ran")
				return nil
			})
			if !errors.Is(err, ErrLocked) {
				t.Errorf("timeout %s: err = %v, want ErrLocked", timeout, err)
			}
		}
		ran = true
		return nil
	})
	if err != nil || !ran {
		t.Fatalf("first holder: ran=%v err=%v", ran, err)
	}
	// Released: the next holder gets it at once.
	if err := WithLock(path, 0, func() error { return nil }); err != nil {
		t.Fatalf("after release: %v", err)
	}
	want := errors.New("fn failed")
	if err := WithLock(path, 0, func() error { return want }); err != want {
		t.Fatalf("fn's error: got %v", err)
	}
}

func TestReadFileLimit(t *testing.T) {
	dir := t.TempDir()
	if _, ok, err := ReadFile(filepath.Join(dir, "missing"), 4); ok || err != nil {
		t.Fatalf("missing: ok=%v err=%v", ok, err)
	}
	path := filepath.Join(dir, "f")
	if err := os.WriteFile(path, []byte("1234"), 0o600); err != nil {
		t.Fatal(err)
	}
	if data, ok, err := ReadFile(path, 4); !ok || err != nil || string(data) != "1234" {
		t.Fatalf("at the limit: %q ok=%v err=%v", data, ok, err)
	}
	if _, ok, err := ReadFile(path, 3); !ok || !errors.Is(err, ErrTooLarge) {
		t.Fatalf("over the limit: ok=%v err=%v", ok, err)
	}
}

func TestJSONRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.json")
	type rec struct {
		A int `json:"a"`
	}
	if err := WriteJSON(path, rec{A: 7}); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(path); err == nil && fi.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Errorf("mode %v, want 0600", fi.Mode().Perm())
	}
	var got rec
	if ok, err := ReadJSON(path, 1<<10, &got); !ok || err != nil || got.A != 7 {
		t.Fatalf("decode: %+v ok=%v %v", got, ok, err)
	}
	// Unusable files are corrupt, never silently empty.
	var ce *CorruptError
	for name, content := range map[string]string{"trailing": `{"a":1} {"a":2}`, "not json": `a=1`, "too large": `{"a":1}` + strings.Repeat(" ", 1<<10)} {
		bad := filepath.Join(t.TempDir(), "bad.json")
		if err := os.WriteFile(bad, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if ok, err := ReadJSON(bad, 1<<10, &got); !ok || !errors.As(err, &ce) || ce.Path != bad {
			t.Errorf("%s: ok=%v err=%v, want a CorruptError", name, ok, err)
		}
	}
	if ok, err := ReadJSON(filepath.Join(t.TempDir(), "missing"), 1<<10, &got); ok || err != nil {
		t.Errorf("missing: ok=%v err=%v", ok, err)
	}
	if err := Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := Remove(path); err != nil {
		t.Fatalf("removing a missing file: %v", err)
	}
}

func TestVersions(t *testing.T) {
	var l []string
	for _, v := range []string{"v1.0.1", "v1.0.2", "v1.0.1", "v1.0.3"} {
		l = AddVersion(l, v, 2)
	}
	if !slices.Equal(l, []string{"v1.0.2", "v1.0.3"}) {
		t.Fatalf("AddVersion: %v", l)
	}
	if got := PruneVersions(append(l, "junk"), "v1.0.2"); !slices.Equal(got, []string{"v1.0.3"}) {
		t.Fatalf("PruneVersions: %v", got)
	}
	if got := PruneVersions([]string{"v1.0.3"}, "dev"); !slices.Equal(got, []string{"v1.0.3"}) {
		t.Fatalf("PruneVersions with an unparsable current: %v", got)
	}
}

func TestEnsureDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "state")
	if err := EnsureDir(dir); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "f")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CheckFile(file); err != nil {
		t.Errorf("a private file: %v", err)
	}
	var ipe *InsecurePathError
	if err := CheckFile(dir); !errors.As(err, &ipe) {
		t.Errorf("a directory as a file: %v", err)
	}
	if err := CheckDir(file); err == nil {
		t.Error("a file passed as a directory")
	}
}

// TestTryLockShared: shared holders coexist, and exclude an exclusive one
// both ways.
func TestTryLockShared(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	open := func() *os.File {
		f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return f
	}
	a, b, c := open(), open(), open()
	if _, err := TryLockShared(a); err != nil {
		t.Fatalf("first shared: %v", err)
	}
	if _, err := TryLockShared(b); err != nil {
		t.Fatalf("second shared: %v", err)
	}
	if busy, err := TryLock(c); err == nil || !busy {
		t.Fatalf("exclusive under shared holders: busy=%v err=%v", busy, err)
	}
	Unlock(a)
	Unlock(b)
	if _, err := TryLock(c); err != nil {
		t.Fatalf("exclusive after release: %v", err)
	}
	if busy, err := TryLockShared(a); err == nil || !busy {
		t.Fatalf("shared under an exclusive holder: busy=%v err=%v", busy, err)
	}
	Unlock(c)
}
