//go:build unix

package release

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"syscall"
	"time"
)

// killTree makes cancelling cmd kill its whole process group: npm starts
// node through a shell, and killing npm alone would leave the build running.
func killTree(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
}

// endOwnProcesses kills every other process of the current user, detached
// ones included, and returns once they are gone.
func endOwnProcesses() error {
	if os.Getuid() == 0 || os.Geteuid() == 0 {
		return errors.New("refusing to end every process as root")
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		// Everything this user may signal except the caller. A fork cannot
		// slip through: the kernel aborts it when the parent is signalled.
		syscall.Kill(-1, syscall.SIGKILL)
		left, err := otherProcesses()
		if err != nil || len(left) == 0 {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("processes %v of the build user do not end", left)
		}
	}
}

var procStatusRE = regexp.MustCompile(`(?s)\nState:\t(.).*\nUid:\t(\d+)\t`)

// otherProcesses lists the live processes of the current user from /proc.
func otherProcesses() ([]string, error) {
	if _, err := os.Stat("/proc/self/status"); err != nil {
		return nil, err
	}
	dirs, err := filepath.Glob("/proc/[0-9]*")
	var left []string
	for _, d := range dirs {
		status, _ := os.ReadFile(filepath.Join(d, "status")) // empty: ended meanwhile
		m := procStatusRE.FindSubmatch(status)
		if m == nil || string(m[2]) != strconv.Itoa(os.Getuid()) || string(m[1]) == "Z" || string(m[1]) == "X" {
			continue
		}
		if pid := filepath.Base(d); pid != strconv.Itoa(os.Getpid()) {
			left = append(left, pid)
		}
	}
	return left, err
}
