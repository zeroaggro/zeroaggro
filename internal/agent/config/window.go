package config

import "github.com/zeroaggro/zeroaggro/internal/updatepolicy"

// Window is a recurring maintenance window (updatepolicy.Window, shared
// with the host updater). The zero Window is "always".
type Window = updatepolicy.Window

// ParseWindow parses a maintenance window; see updatepolicy.ParseWindow.
func ParseWindow(s string) (Window, error) { return updatepolicy.ParseWindow(s) }
