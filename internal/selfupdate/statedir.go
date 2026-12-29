package selfupdate

import "github.com/zeroaggro/zeroaggro/internal/updatestate"

// The state directory must be private to the program (updatestate.CheckDir):
// whoever could write it could force a rollback. Updates stay off until an
// operator fixes or removes it; the updater never loosens or repairs it.

// insecureDirError reports a state directory that is not private.
type insecureDirError = updatestate.InsecureDirError

// ensureStateDir creates the state directory if needed and checks that only
// the program can change it and that it can write it.
func ensureStateDir(dir string) error { return updatestate.EnsureDir(dir) }

// checkStateDir refuses a state directory another user could write.
func checkStateDir(dir string) error { return updatestate.CheckDir(dir) }
