//go:build windows

package selfupdate

import (
	"path/filepath"

	"golang.org/x/sys/windows/svc"
)

// supervisionSetting names in messages what declares the supervision.
const supervisionSetting = "a Windows service whose recovery actions restart it"

func platformSupervised() bool {
	ok, err := svc.IsWindowsService()
	return err == nil && ok
}

func platformStateDir(getenv func(string) string) string {
	base := getenv("ProgramData")
	if base == "" {
		base = `C:\ProgramData`
	}
	return filepath.Join(base, "ZeroAggro", "agent")
}
