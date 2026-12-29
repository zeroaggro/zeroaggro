//go:build !windows

package updatestate

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// MkDir creates the state directory (and missing parents) with mode 0700;
// an existing one is left as it is and checked by CheckDir.
func MkDir(dir string) error { return os.MkdirAll(dir, 0o700) }

// CheckDir refuses a directory another user could write: it must be a real
// directory (not a symlink) owned by this process's effective user and not
// writable by group or others. Otherwise anyone who can write it could
// plant a pending record (forcing a rollback), hold the lock or plant a
// state file that stops updates.
func CheckDir(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if err := checkOwnerAndMode(fi); err != nil {
		return &InsecureDirError{Dir: dir, Why: err.Error()}
	}
	return nil
}

// CheckFile refuses a file another user could change: a regular file (not
// a symlink) owned by this process's effective user and not writable by
// group or others. Errors are *InsecurePathError, or the Lstat error.
func CheckFile(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return &InsecurePathError{Path: path, Why: "it is not a regular file"}
	}
	if err := checkOwnerAndMode(fi); err != nil {
		return &InsecurePathError{Path: path, Why: err.Error()}
	}
	return nil
}

func checkOwnerAndMode(fi os.FileInfo) error {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("it is owned by uid %d, not this process's uid %d", st.Uid, os.Geteuid())
	}
	if perm := fi.Mode().Perm(); perm&0o022 != 0 {
		return fmt.Errorf("its mode %04o lets other users write it", perm)
	}
	return nil
}

// CheckAncestors refuses a path that someone else could swap by changing a
// directory above it. Every directory from path's parent up to "/" must be
// a real directory (not a symlink: name the real path), owned by root or
// this process's effective user, and not writable by group or others. A
// sticky directory (such as /tmp) may be writable by others: they cannot
// rename or remove an entry they do not own there, and the entry below it
// is checked to be owned by root or this user too. Errors are
// *InsecurePathError, or the Lstat error.
func CheckAncestors(path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	for dir := filepath.Dir(abs); ; dir = filepath.Dir(dir) {
		fi, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		switch {
		case fi.Mode()&os.ModeSymlink != 0:
			return &InsecurePathError{Path: dir, Why: "it is a symlink; configure the real path"}
		case !fi.IsDir():
			return fmt.Errorf("%s is not a directory", dir)
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Uid != 0 && int(st.Uid) != os.Geteuid() {
			return &InsecurePathError{Path: dir, Why: fmt.Sprintf("it is owned by uid %d, not root or this process's uid %d", st.Uid, os.Geteuid())}
		}
		if perm := fi.Mode().Perm(); perm&0o022 != 0 && fi.Mode()&os.ModeSticky == 0 {
			return &InsecurePathError{Path: dir, Why: fmt.Sprintf("its mode %04o lets other users replace what is in it", perm)}
		}
		if filepath.Dir(dir) == dir {
			return nil
		}
	}
}
