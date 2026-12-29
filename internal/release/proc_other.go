//go:build !unix

package release

import (
	"errors"
	"os/exec"
)

// killTree: the signer runs on Linux; elsewhere cancelling kills only cmd
// itself.
func killTree(*exec.Cmd) {}

func endOwnProcesses() error { return errors.ErrUnsupported }
