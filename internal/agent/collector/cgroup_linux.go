//go:build linux

package collector

import (
	"os"
	"runtime"
)

// platformCgroup reads the limits of the cgroup mounted at /sys/fs/cgroup.
func platformCgroup() cgroupProbe {
	return newCgroupProbe(os.DirFS("/"), hostMemTotal(), runtime.NumCPU())
}
