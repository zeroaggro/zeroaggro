//go:build windows

package hostupdate

import (
	"io/fs"
	"os"
)

// The updater runs only on Linux; on Windows (tests) files have no owner
// and group to copy or check.
func chownLike(*os.File, fs.FileInfo) error { return nil }
func checkRootGroup(fs.FileInfo) error      { return nil }
