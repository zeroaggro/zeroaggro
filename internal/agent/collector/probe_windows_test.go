package collector

import (
	"reflect"
	"testing"

	"golang.org/x/sys/windows"
)

func TestDriveClass(t *testing.T) {
	for dt, want := range map[uint32]struct {
		class MountClass
		ok    bool
	}{
		windows.DRIVE_FIXED:       {MountLocal, true},
		windows.DRIVE_RAMDISK:     {MountLocal, true},
		windows.DRIVE_REMOTE:      {MountNetwork, true},
		windows.DRIVE_REMOVABLE:   {MountRemovable, true},
		windows.DRIVE_CDROM:       {MountOptical, true},
		windows.DRIVE_UNKNOWN:     {0, false},
		windows.DRIVE_NO_ROOT_DIR: {0, false},
	} {
		class, ok := driveClass(dt)
		if class != want.class || ok != want.ok {
			t.Errorf("driveClass(%d) = %v, %v, want %v, %v", dt, class, ok, want.class, want.ok)
		}
	}
}

func TestSplitMultiSZ(t *testing.T) {
	enc := func(s string) []uint16 {
		u, err := windows.UTF16FromString(s)
		if err != nil {
			t.Fatal(err)
		}
		return u[:len(u)-1]
	}
	buf := append(append(append(enc(`C:\`), 0), enc(`D:\`)...), 0, 0)
	if got, want := splitMultiSZ(buf), []string{`C:\`, `D:\`}; !reflect.DeepEqual(got, want) {
		t.Errorf("splitMultiSZ = %q, want %q", got, want)
	}
	if got := splitMultiSZ(nil); len(got) != 0 {
		t.Errorf("splitMultiSZ(nil) = %q", got)
	}
}

func TestUsageOf(t *testing.T) {
	for _, tc := range []struct {
		total, free uint64
		want        Usage
	}{
		{100, 25, Usage{UsedBytes: 75, TotalBytes: 100, UsedPercent: 75}},
		{100, 100, Usage{TotalBytes: 100}},
		{0, 0, Usage{}},
		{100, 200, Usage{TotalBytes: 100}},
	} {
		if got := usageOf(tc.total, tc.free); got != tc.want {
			t.Errorf("usageOf(%d, %d) = %+v, want %+v", tc.total, tc.free, got, tc.want)
		}
	}
}

func TestDriveMount(t *testing.T) {
	asked := false
	locked := func() string { asked = true; return "" }
	if m, ok := driveMount(`D:\`, windows.DRIVE_FIXED, locked); !ok || m != (Mount{Path: `D:\`, Class: MountLocal}) || !asked {
		t.Errorf("locked fixed drive = %+v, %v (fsType asked: %v), want listed with empty FSType", m, ok, asked)
	}
	if m, ok := driveMount(`C:\`, windows.DRIVE_RAMDISK, func() string { return "NTFS" }); !ok || m.FSType != "NTFS" || m.Class != MountLocal {
		t.Errorf("ram drive = %+v, %v", m, ok)
	}
	never := func() string { t.Error("fsType asked for a non-local drive"); return "" }
	if m, ok := driveMount(`Z:\`, windows.DRIVE_REMOTE, never); !ok || m.Class != MountNetwork || m.FSType != "" {
		t.Errorf("network drive = %+v, %v", m, ok)
	}
	if _, ok := driveMount(`X:\`, windows.DRIVE_NO_ROOT_DIR, never); ok {
		t.Error("no-root-dir drive listed")
	}
}
