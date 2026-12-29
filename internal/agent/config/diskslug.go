package config

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// DiskSlugMax is the longest disk slug: it keeps the longest disk metric name
// ("disk_<slug>_usage_percent") within protocol.MaxMetricNameLen.
const DiskSlugMax = protocol.MaxMetricNameLen - len("disk_") - len("_usage_percent")

// diskHashLen is the number of hex characters of sha256(path) in a hashed slug.
const diskHashLen = 8

// DiskSlug maps a mount path to the slug of its disk metrics
// (disk_<slug>_usage_percent, _used_bytes, _total_bytes). It is used for
// explicitly configured mounts and for discovered ones alike, so a mount
// keeps its metric names whichever way it is monitored.
//
// The slug depends only on the path, never on which other mounts exist: a
// mount keeps its metric series when a colliding mount appears or goes away.
// Disk issues are keyed by path (disk:<path>), so slugs only name metrics.
//
// A plain path, one Slug maps without losing information, keeps Slug(path):
// "/" -> "root", "/var/lib" -> "var_lib", `C:\` -> "c". Plain means "/", a
// Windows drive root, or "/" followed by lowercase [a-z0-9]+ segments joined
// by single "/", starting with a letter, other than "/root"; and the slug fits
// DiskSlugMax. Every other path gets Slug(path), clipped, plus "__" and the
// first 8 hex characters of sha256(path): "/mnt/backup-1" ->
// "mnt_backup_1__<hash>". Slug never emits "__", so a hashed slug cannot
// equal a plain one.
func DiskSlug(path string) string {
	s := Slug(path)
	if isPlainDiskPath(path) && len(s) <= DiskSlugMax {
		return s
	}
	sum := sha256.Sum256([]byte(path))
	suffix := "__" + hex.EncodeToString(sum[:])[:diskHashLen]
	if limit := DiskSlugMax - len(suffix); len(s) > limit {
		s = s[:limit]
	}
	// Slug starts with a letter, so trimming never empties s.
	return strings.TrimRight(s, "_") + suffix
}

// isPlainDiskPath reports whether Slug is lossless for path (see DiskSlug).
func isPlainDiskPath(path string) bool {
	if path == "/" {
		return true
	}
	if len(path) == 3 && path[1] == ':' && path[2] == '\\' {
		c := path[0] | 0x20 // ASCII lowercase
		return c >= 'a' && c <= 'z'
	}
	if path == "/root" || len(path) < 2 || path[0] != '/' || path[1] < 'a' || path[1] > 'z' {
		return false
	}
	for _, seg := range strings.Split(path[1:], "/") {
		if seg == "" {
			return false // "//" or a trailing "/"
		}
		for i := 0; i < len(seg); i++ {
			if c := seg[i]; !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9') {
				return false
			}
		}
	}
	return true
}
