//go:build !windows

package selfupdate

import (
	"os"
	"runtime"
	"strings"
)

// supervisionSetting names in messages what declares the supervision.
const supervisionSetting = SupervisedEnv

func platformSupervised() bool {
	return runtime.GOOS == "linux" && systemdSupervised(os.Getenv)
}

func platformStateDir(getenv func(string) string) string {
	if d, _, _ := strings.Cut(getenv("STATE_DIRECTORY"), ":"); d != "" {
		return d
	}
	return "/var/lib/zeroaggro-agent"
}
