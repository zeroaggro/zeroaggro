package collector

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/agent/config"
	"github.com/zeroaggro/zeroaggro/internal/agent/ingest"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// pseudoFSTypes are filesystem types skipped by auto-discovery unless listed
// in disk.include_fstypes: kernel, memory-backed and container-image
// filesystems whose usage says nothing about disk space.
var pseudoFSTypes = map[string]bool{
	"autofs": true, "binfmt_misc": true, "bpf": true, "cgroup": true, "cgroup2": true,
	"configfs": true, "debugfs": true, "devfs": true, "devpts": true, "devtmpfs": true,
	"efivarfs": true, "fusectl": true, "fuse.gvfsd-fuse": true, "fuse.lxcfs": true,
	"fuse.portal": true, "fuse.snapfuse": true, "hugetlbfs": true, "mqueue": true,
	"nsfs": true, "overlay": true, "proc": true, "pstore": true, "ramfs": true,
	"rpc_pipefs": true, "securityfs": true, "selinuxfs": true, "squashfs": true,
	"sysfs": true, "tmpfs": true, "tracefs": true,
}

// networkFSTypes are network filesystems, also skipped by auto-discovery
// unless listed in disk.include_fstypes: a hung share is only reported as
// not responding, and a share that drops out of the mount list would
// resolve its issue although nothing was fixed. Monitor a share by listing
// it under disk.mounts, where a failure omits the snapshot instead.
var networkFSTypes = map[string]bool{
	"9p": true, "afs": true, "ceph": true, "cifs": true, "davfs": true, "fuse.glusterfs": true,
	"fuse.rclone": true, "fuse.s3fs": true, "fuse.sshfs": true, "glusterfs": true, "lustre": true,
	"ncpfs": true, "nfs": true, "nfs4": true, "smb": true, "smb3": true, "smbfs": true, "sshfs": true,
}

// NewDisk returns the disk usage collector. It monitors cfg.Mounts when set,
// otherwise every real mount. Per mount it emits disk_<slug>_usage_percent,
// disk_<slug>_used_bytes and disk_<slug>_total_bytes (slug: config.DiskSlug
// of the mount point), and issue disk:<mountpoint>.
//
// Each mount is read in its own goroutine through a read guard, at most one
// read per mount at a time. A mount whose read does not return in time (a
// hung NFS share, a failing disk) is stuck: it is reported as "Disk <path>
// not responding" on its usage issue's key, without metrics, and not read
// again until that read returns. log receives the stuck/recovered
// transitions (slog.Default() if nil).
//
// Otherwise it is all-or-nothing: if the mounts cannot be listed or any
// monitored mount cannot be read, the whole snapshot is omitted, because a
// partial one would resolve the issues of the mounts that failed.
func NewDisk(cfg config.DiskCollector, probe SysProbe, log *slog.Logger) Collector {
	include := make(map[string]bool, len(cfg.IncludeFSTypes))
	for _, t := range cfg.IncludeFSTypes {
		include[strings.ToLower(strings.TrimSpace(t))] = true
	}
	if log == nil {
		log = slog.Default()
	}
	return &diskCollector{cfg: cfg, probe: probe, include: include, guard: newDiskReadGuard(log),
		lastTarget: map[string]string{}}
}

type diskCollector struct {
	cfg     config.DiskCollector
	probe   SysProbe
	include map[string]bool
	guard   *diskReadGuard

	// lastTarget maps a discovered filesystem (its shortest mount point)
	// to the directory last read for it, so a read that gets stuck in the
	// mount-point checks is still reported on that directory's key.
	mu         sync.Mutex
	lastTarget map[string]string
}

func (c *diskCollector) Name() string { return string(c.cfg.SourceID) }

// diskReading is one monitored mount: its usage, or, when stuck, the time
// its pending read started.
type diskReading struct {
	path       string
	slug       string
	t          thresholds
	usage      Usage
	stuck      bool
	stuckSince time.Time
}

func (c *diskCollector) Collect(ctx context.Context, now time.Time) (Result, error) {
	waitUntil := time.Now().Add(diskReadWait(ctx))
	var readings []diskReading
	var err error
	if len(c.cfg.Mounts) > 0 {
		readings, err = c.readExplicit(ctx, now, waitUntil)
	} else {
		readings, err = c.readDiscovered(ctx, now, waitUntil)
	}
	if err != nil {
		return Result{}, fmt.Errorf("disk: %w", err)
	}
	src := c.cfg.SourceID
	var issues []protocol.Observation
	var metrics []protocol.MetricSample
	for _, r := range readings {
		key := stableKey("disk:", r.path)
		if r.stuck {
			issues = append(issues, stuckIssue(key, r.path, r.stuckSince))
			continue
		}
		issues = append(issues, thresholdIssue(key, "Disk "+r.path,
			r.usage.UsedPercent, r.t, formatPercent, usedOf(r.usage))...)
		prefix := "disk_" + r.slug
		metrics = append(metrics,
			metric(src, now, prefix+"_usage_percent", r.usage.UsedPercent),
			metric(src, now, prefix+"_used_bytes", float64(r.usage.UsedBytes)),
			metric(src, now, prefix+"_total_bytes", float64(r.usage.TotalBytes)),
		)
	}
	return finish(src, now, issues, metrics)
}

// stuckIssue is the warning for a mount whose read has not returned. It
// uses the mount's usage key, so a standing usage issue is updated (not
// resolved) while the mount cannot be read. It is always a warning: the
// agent cannot tell how full a mount it cannot read is, so a critical usage
// issue drops to a warning while the mount hangs and escalates again (one
// more loud message) if it is still critical when the read returns.
func stuckIssue(key protocol.StableKey, path string, since time.Time) protocol.Observation {
	return protocol.Observation{
		StableKey: key,
		Severity:  protocol.SeverityWarn,
		Title:     ingest.Truncate(wireText("Disk "+path+" not responding"), protocol.MaxTitleLen),
		Detail: ingest.Truncate(wireText("Reading its usage has not returned since "+
			since.UTC().Format(time.RFC3339)+"; the mount is skipped until that read returns."), protocol.MaxDetailLen),
	}
}

// readExplicit reads the configured mounts; config already resolved their
// slugs and thresholds. A configured path may be a file: it stands for the
// filesystem that holds it. A mount that is missing or reports no size
// fails.
func (c *diskCollector) readExplicit(ctx context.Context, now, waitUntil time.Time) ([]diskReading, error) {
	paths := make([]string, 0, len(c.cfg.Mounts))
	for _, m := range c.cfg.Mounts {
		paths = append(paths, m.Path)
	}
	got, err := c.guard.readAll(ctx, now, waitUntil, paths, c.readUsage)
	if err != nil {
		return nil, err
	}
	out := make([]diskReading, 0, len(c.cfg.Mounts))
	for _, m := range c.cfg.Mounts {
		r := diskReading{path: m.Path, slug: m.Slug, t: percentThresholds(m.Warn, m.Critical)}
		o := got[m.Path]
		switch {
		case o.stuck:
			r.stuck, r.stuckSince = true, o.startedAt
		case o.err != nil:
			return nil, fmt.Errorf("mount %s: %w", m.Path, o.err)
		case o.read.usage.TotalBytes == 0:
			return nil, fmt.Errorf("mount %s: reports a total size of 0 bytes", m.Path)
		default:
			r.usage = o.read.usage
		}
		out = append(out, r)
	}
	return out, nil
}

// readUsage is the guarded read of an explicit mount: its usage only.
func (c *diskCollector) readUsage(ctx context.Context, path string) (mountRead, error) {
	u, err := c.probe.DiskUsage(ctx, path)
	return mountRead{target: path, usage: u}, err
}

// readFilesystem is the guarded read of one discovered filesystem: its
// mount points are checked in order (shortest first) and the usage of the
// first directory is read. All of it is one read, so every filesystem
// shares the round's single wait.
func (c *diskCollector) readFilesystem(ctx context.Context, paths []string) (mountRead, error) {
	for _, p := range paths {
		dir, err := c.probe.IsDir(ctx, p)
		if err != nil {
			return mountRead{}, fmt.Errorf("mount %s: %w", p, err)
		}
		if dir {
			r, err := c.readUsage(ctx, p)
			if err != nil {
				err = fmt.Errorf("mount %s: %w", p, err)
			}
			return r, err
		}
	}
	return mountRead{}, nil
}

// readDiscovered reads every real local mount. Skipped: pseudo and network
// filesystems (unless their type is included), drives Windows reports as
// network, removable or optical, repeated mount points, mount points that
// are not directories (files bind-mounted into a container, e.g. Docker's
// /etc/hosts and /etc/resolv.conf: a file is never a disk target), further
// mount points of an already kept block device (bind mounts; the shortest
// directory path wins), and zero-size filesystems. Only a /dev/ device
// counts as a block device: sources like "tmpfs", "overlay" or "none" are
// shared by unrelated filesystems. Each gets config.DiskSlug of its path,
// which does not depend on the other mounts.
//
// The mount points of one block device form a filesystem, read as one
// guarded read keyed by its shortest mount point (readFilesystem): a
// skipped file never hides a directory mount of the same device, bind
// mounts are not read at all, and all filesystems share the round's one
// wait. A stuck filesystem is reported on the directory last read for it
// (or its shortest mount point when none was read yet), so a standing
// usage issue updates instead of resolving.
func (c *diskCollector) readDiscovered(ctx context.Context, now, waitUntil time.Time) ([]diskReading, error) {
	mounts, err := c.probe.Mounts(ctx)
	if err != nil {
		return nil, err
	}
	var cand []Mount
	for _, m := range mounts {
		fs := strings.ToLower(m.FSType)
		if m.Path == "" || m.Class != MountLocal || (pseudoFSTypes[fs] || networkFSTypes[fs]) && !c.include[fs] {
			continue
		}
		cand = append(cand, m)
	}
	sort.Slice(cand, func(i, j int) bool {
		if len(cand[i].Path) != len(cand[j].Path) {
			return len(cand[i].Path) < len(cand[j].Path)
		}
		return cand[i].Path < cand[j].Path
	})
	// groups[i] lists the paths of one filesystem, shortest first.
	var groups [][]string
	seenPath := make(map[string]bool, len(cand))
	devGroup := make(map[string]int, len(cand))
	for _, m := range cand {
		if seenPath[m.Path] {
			continue
		}
		seenPath[m.Path] = true
		if !strings.HasPrefix(m.Device, "/dev/") {
			groups = append(groups, []string{m.Path})
			continue
		}
		if i, ok := devGroup[m.Device]; ok {
			groups[i] = append(groups[i], m.Path)
			continue
		}
		devGroup[m.Device] = len(groups)
		groups = append(groups, []string{m.Path})
	}

	t := percentThresholds(c.cfg.Warn, c.cfg.Critical)
	keys := make([]string, len(groups))
	byKey := make(map[string][]string, len(groups))
	for i, g := range groups {
		keys[i], byKey[g[0]] = g[0], g
	}
	got, err := c.guard.readAll(ctx, now, waitUntil, keys, func(ctx context.Context, key string) (mountRead, error) {
		return c.readFilesystem(ctx, byKey[key])
	})
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []diskReading
	for _, key := range keys {
		o := got[key]
		switch {
		case o.stuck:
			p := key
			if last, ok := c.lastTarget[key]; ok {
				p = last
			}
			out = append(out, diskReading{path: p, slug: config.DiskSlug(p), t: t, stuck: true, stuckSince: o.startedAt})
		case o.err != nil:
			return nil, o.err
		case o.read.target == "":
			delete(c.lastTarget, key)
		default:
			c.lastTarget[key] = o.read.target
			if o.read.usage.TotalBytes > 0 {
				out = append(out, diskReading{path: o.read.target, slug: config.DiskSlug(o.read.target), t: t, usage: o.read.usage})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	return out, nil
}
