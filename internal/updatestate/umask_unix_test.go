//go:build unix

package updatestate

import "syscall"

// The trust checks refuse a directory other users can write, and t.TempDir
// creates its directories with mode 0777 minus the umask. CI runners can
// run with umask 0, which would make every test directory world-writable;
// fix the umask so the tests see the private tree an operator has.
func init() { syscall.Umask(0o022) }
