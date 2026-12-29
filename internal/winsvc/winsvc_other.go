//go:build !windows

package winsvc

import (
	"context"
	"log/slog"

	"github.com/zeroaggro/zeroaggro/internal/selfupdate"
)

// Run reports that the process is not a Windows service (ok is false);
// systemd runs the program as a plain process.
func Run(Program) (code int, ok bool) { return 0, false }

// Supervised reports whether systemd restarts the program after it exits
// with selfupdate.ExitRestart (see selfupdate.Supervised).
func Supervised(*slog.Logger) bool { return selfupdate.Supervised() }

// Install returns ErrUnsupported.
func (Manager) Install(context.Context, Config) error { return ErrUnsupported }

// Uninstall returns ErrUnsupported.
func (Manager) Uninstall(context.Context, string) error { return ErrUnsupported }

// Start returns ErrUnsupported.
func (Manager) Start(context.Context, string) error { return ErrUnsupported }

// Stop returns ErrUnsupported.
func (Manager) Stop(context.Context, string) error { return ErrUnsupported }
