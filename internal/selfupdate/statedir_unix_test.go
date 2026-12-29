//go:build !windows

package selfupdate

import (
	"os"
	"testing"
)

// makeInsecureDir creates dir so that other users could write it. The
// state directory checks themselves are tested in internal/updatestate.
func makeInsecureDir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
}
