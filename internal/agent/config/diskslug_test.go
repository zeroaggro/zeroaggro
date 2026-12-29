package config

import (
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

func TestDiskSlug(t *testing.T) {
	long := "/" + strings.Repeat("x", 300)
	cases := []struct{ path, want string }{
		// Plain paths keep Slug(path).
		{"/", "root"},
		{"/data", "data"},
		{"/var/lib", "var_lib"},
		{"/mnt/disk2", "mnt_disk2"},
		{"/data/1", "data_1"},
		{`C:\`, "c"},
		{`d:\`, "d"},
		{"/" + strings.Repeat("x", DiskSlugMax), strings.Repeat("x", DiskSlugMax)},
		// Everything else is hashed. The hashes are pinned: a change renames
		// metric series.
		{"/root", "root__94a6b447"},
		{"/mnt/backup-1", "mnt_backup_1__4cbb2ee7"},
		{"/data-1", "data_1__5f6211cf"},
		{"/var_lib", "var_lib__693c5682"},
		{"/Data", "data__d33637c1"},
		{"/mnt/my disk", "mnt_my_disk__55efa848"},
		{"/2tb", "n2tb__263eff0f"},
		{"/data/", "data__b42b6b40"},
	}
	for _, tc := range cases {
		if got := DiskSlug(tc.path); got != tc.want {
			t.Errorf("DiskSlug(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}
	// Too long for a plain slug: clipped, no "_" before "__", still fits.
	for _, p := range []string{long, "/" + strings.Repeat("x", DiskSlugMax+1), "/" + strings.Repeat("ab/", 60)} {
		got := DiskSlug(p)
		if len(got) > DiskSlugMax || !strings.Contains(got, "__") || strings.Contains(got, "___") {
			t.Errorf("DiskSlug(%d-byte path) = %q (%d bytes)", len(p), got, len(got))
		}
	}
	if DiskSlug(long) == DiskSlug(long+"y") {
		t.Errorf("long paths sharing a prefix collide: %q", DiskSlug(long))
	}
}

func TestDiskSlugMetricNamesAreValid(t *testing.T) {
	paths := []string{"/", "/root", "/Data", "/2tb", "/a.b", "/-", "/ü", "/__", `C:\`, `\\?\Volume{x}\`, "",
		"/" + strings.Repeat("x", 500), "/" + strings.Repeat("9/", 100)}
	for _, p := range paths {
		slug := DiskSlug(p)
		for _, suffix := range []string{"_usage_percent", "_used_bytes", "_total_bytes"} {
			m := protocol.MetricSample{Time: time.Unix(0, 0), SourceID: "h/disk", MetricName: "disk_" + slug + suffix}
			if err := m.Validate(); err != nil {
				t.Errorf("DiskSlug(%q) = %q: %v", p, slug, err)
			}
		}
	}
}

func TestDiskMountsRootAndSlashRootAreDistinct(t *testing.T) {
	cfg := mustParse(t, minimal+"disk: {mounts: [{path: /}, {path: /root}, {path: /var/lib}, {path: /var_lib}]}\n")
	want := []string{"root", "root__94a6b447", "var_lib", "var_lib__693c5682"}
	if len(cfg.Disk.Mounts) != len(want) {
		t.Fatalf("mounts = %+v", cfg.Disk.Mounts)
	}
	for i, m := range cfg.Disk.Mounts {
		if m.Slug != want[i] || m.Slug != DiskSlug(m.Path) {
			t.Errorf("mount %q slug = %q, want %q", m.Path, m.Slug, want[i])
		}
	}
}
