//go:build !linux

package collector

// platformCgroup is the zero cgroupProbe (host values): cgroups exist only
// on Linux.
func platformCgroup() cgroupProbe { return cgroupProbe{} }
