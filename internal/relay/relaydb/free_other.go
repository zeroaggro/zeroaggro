//go:build !(linux || darwin || freebsd || windows)

package relaydb

import (
	"errors"
	"runtime"
)

// freeBytes is not implemented here: a snapshot then fails closed.
func freeBytes(string) (int64, error) {
	return 0, errors.New("free disk space is not known on " + runtime.GOOS)
}
