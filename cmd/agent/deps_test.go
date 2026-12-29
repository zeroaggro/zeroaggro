package main

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestWindowsBuildDoesNotLinkGopsutilDisk guards a read-only agent against
// changing system state: gopsutil's disk package has a Windows init that sets
// HKLM\SYSTEM\CurrentControlSet\Services\PartMgr\EnableCounterForIoctl when
// the process is elevated, so the Windows agent must not link it.
func TestWindowsBuildDoesNotLinkGopsutilDisk(t *testing.T) {
	const forbidden = "github.com/shirou/gopsutil/v4/disk"
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go binary not on PATH; cannot list the windows/amd64 dependencies of ./cmd/agent")
	}
	cmd := exec.Command(goBin, "list", "-deps", ".")
	cmd.Env = append(os.Environ(), "GOOS=windows", "GOARCH=amd64", "CGO_ENABLED=0")
	out, err := cmd.Output()
	if err != nil {
		var stderr string
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			stderr = string(ee.Stderr)
		}
		t.Fatalf("go list -deps: %v\n%s", err, stderr)
	}
	deps := strings.Fields(string(out))
	if len(deps) == 0 {
		t.Fatal("go list -deps returned no packages")
	}
	for _, d := range deps {
		if d == forbidden {
			t.Fatalf("windows/amd64 build of ./cmd/agent links %s", forbidden)
		}
	}
}
