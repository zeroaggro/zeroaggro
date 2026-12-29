package updatestate

import (
	"fmt"
	"os"
)

// InsecureDirError reports a state directory that someone other than this
// process's account (and, on Windows, SYSTEM and Administrators) could
// write. Updates stay off until an operator fixes or removes it; the
// updaters never loosen or repair it on their own.
type InsecureDirError struct {
	Dir string
	Why string
}

func (e *InsecureDirError) Error() string {
	return fmt.Sprintf("state directory %s is not private: %s", e.Dir, e.Why)
}

// InsecurePathError reports a file, or a directory above a checked path,
// that someone other than this process's account could change (CheckFile,
// CheckAncestors).
type InsecurePathError struct {
	Path string
	Why  string
}

func (e *InsecurePathError) Error() string {
	return fmt.Sprintf("%s may be changed by other users: %s", e.Path, e.Why)
}

// EnsureDir creates the state directory if needed (MkDir) and checks that
// only this process's account can change it (CheckDir) and that it can
// write it (CheckWritable).
func EnsureDir(dir string) error {
	if err := MkDir(dir); err != nil {
		return err
	}
	if err := CheckDir(dir); err != nil {
		return err
	}
	return CheckWritable(dir)
}

// CheckWritable creates and removes a temp file in dir.
func CheckWritable(dir string) error {
	f, err := os.CreateTemp(dir, ".zeroaggro-probe-*")
	if err != nil {
		return err
	}
	name := f.Name()
	f.Close()
	return os.Remove(name)
}

// CheckFileTree is CheckFile and CheckAncestors: nobody but this process's
// account (or root) can change the file or swap a directory above it.
func CheckFileTree(path string) error {
	if err := CheckFile(path); err != nil {
		return err
	}
	return CheckAncestors(path)
}

// CheckDirTree is CheckDir and CheckAncestors for a directory.
func CheckDirTree(dir string) error {
	if err := CheckDir(dir); err != nil {
		return err
	}
	return CheckAncestors(dir)
}
