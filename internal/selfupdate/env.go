package selfupdate

import (
	"os"
	"path/filepath"
)

// Executable returns the path of the running binary with symlinks
// resolved: the file a swap replaces (Options.Executable).
func Executable() (string, error) {
	p, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(p)
}

// Supervised reports whether a service manager restarts the program after it
// exits with ExitRestart: on Linux its systemd unit, on Windows the
// service control manager, whose recovery actions the caller must check too
// (winsvc.Supervised does). Auto updates install only when supervised
// (decisions D4).
func Supervised() bool { return platformSupervised() }

// SupervisedEnv is the environment variable the program's systemd unit sets
// (Environment=ZEROAGGRO_SUPERVISED=systemd) to declare that it restarts
// the program on ExitRestart.
const SupervisedEnv = "ZEROAGGRO_SUPERVISED"

// systemdSupervised needs both systemd's INVOCATION_ID and the unit's own
// marker: INVOCATION_ID alone is inherited by shells of a terminal that
// runs as a systemd user service, where nothing restarts a hand-started
// program after it exits for an update.
func systemdSupervised(getenv func(string) string) bool {
	return getenv("INVOCATION_ID") != "" && getenv(SupervisedEnv) == "systemd"
}

// ContainerEnv is the environment variable that declares a container: any
// non-empty value counts. The images of this repository set it to 1, so
// their programs never update themselves, whatever the container runtime
// leaves behind for detection. No value says "not a container": the other
// signs still count.
const ContainerEnv = "ZEROAGGRO_IN_CONTAINER"

// InContainer reports whether the program runs in a container, which is
// updated by its image and never swaps its own binary (decisions D4):
// ContainerEnv, /.dockerenv (Docker), /run/.containerenv (Podman), the
// "container" environment variable (Podman, systemd-nspawn, LXC) or
// KUBERNETES_SERVICE_HOST (every Kubernetes pod).
func InContainer() bool {
	return inContainer(fileExists, os.Getenv)
}

func inContainer(exists func(string) bool, getenv func(string) string) bool {
	return exists("/.dockerenv") || exists("/run/.containerenv") ||
		getenv(ContainerEnv) != "" || getenv("container") != "" || getenv("KUBERNETES_SERVICE_HOST") != ""
}

func fileExists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// DefaultAgentStateDir is where the agent's updater keeps its state when
// update.state_dir is not set: on Linux systemd's $STATE_DIRECTORY
// (StateDirectory=, first entry) or /var/lib/zeroaggro-agent; on Windows
// %ProgramData%\ZeroAggro\agent.
func DefaultAgentStateDir() string { return platformStateDir(os.Getenv) }
