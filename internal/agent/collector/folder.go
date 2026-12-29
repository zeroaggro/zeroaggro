package collector

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/agent/config"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// NewFolder returns the size collector for one folder: metric
// folder_<slug>_size_bytes and issue folder:<path>.
//
// The size is the sum of the regular files below Path. Symlinks inside the
// tree are not followed (a symlinked Path itself is resolved). Entries that
// vanish during the walk (rotated logs, temp files) are skipped. Any other
// walk error (missing root, unreadable entry, timeout) fails the check,
// because the true size is then unknown and an empty snapshot would resolve
// its issue.
func NewFolder(cfg config.Folder) Collector {
	return &folderCollector{cfg: cfg, walk: filepath.WalkDir}
}

// walkFunc walks a tree like filepath.WalkDir; tests replace it.
type walkFunc func(root string, fn fs.WalkDirFunc) error

type folderCollector struct {
	cfg  config.Folder
	walk walkFunc
}

func (c *folderCollector) Name() string { return string(c.cfg.SourceID) }

func (c *folderCollector) Collect(ctx context.Context, now time.Time) (Result, error) {
	if c.cfg.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.cfg.Timeout)
		defer cancel()
	}
	size, err := folderSize(ctx, c.walk, c.cfg.Path, c.cfg.MaxDepth)
	if err != nil {
		return Result{}, fmt.Errorf("folder %s: %w", c.cfg.Path, err)
	}
	src := c.cfg.SourceID
	v := float64(size)
	issues := thresholdIssue(stableKey("folder:", c.cfg.Path), "Folder "+c.cfg.Path, v,
		byteThresholds(c.cfg.WarnBytes, c.cfg.CriticalBytes), formatBytes,
		fmt.Sprintf("%d bytes in regular files", size))
	return finish(src, now, issues, []protocol.MetricSample{
		metric(src, now, "folder_"+c.cfg.Slug+"_size_bytes", v),
	})
}

// folderSize sums the sizes of the regular files below root. maxDepth > 0
// limits how deep it goes: depth 1 is the files directly in root, and
// directories at depth maxDepth are not entered. It honours ctx between
// entries. Below the root, an entry that no longer exists is skipped; every
// other error, and a missing root, stops the walk.
func folderSize(ctx context.Context, walk walkFunc, root string, maxDepth int) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return 0, err
	}
	var total int64
	err = walk(real, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path != real && errors.Is(err, fs.ErrNotExist) {
				return skipVanished(d)
			}
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if path == real {
			if !d.IsDir() {
				return fmt.Errorf("%s is not a directory", root)
			}
			return nil
		}
		switch {
		case d.IsDir():
			if maxDepth > 0 && depth(real, path) >= maxDepth {
				return filepath.SkipDir
			}
		case d.Type().IsRegular():
			info, err := d.Info()
			if errors.Is(err, fs.ErrNotExist) {
				return nil // deleted since its directory was read
			}
			if err != nil {
				return err
			}
			total += info.Size()
		}
		// Symlinks and other special files are not counted or followed.
		return nil
	})
	if err != nil {
		return 0, err
	}
	// Entries that vanish are skipped, so a root that was deleted or renamed
	// after its listing would otherwise pass as a small or empty folder.
	if fi, err := os.Stat(real); err != nil {
		return 0, err
	} else if !fi.IsDir() {
		return 0, fmt.Errorf("%s is not a directory", root)
	}
	return total, nil
}

// skipVanished continues a walk past an entry that was deleted while the
// tree was being walked.
func skipVanished(d fs.DirEntry) error {
	if d != nil && d.IsDir() {
		return filepath.SkipDir
	}
	return nil
}

// depth is how many path elements path is below root (a direct child is 1).
func depth(root, path string) int {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return 0
	}
	return strings.Count(rel, string(filepath.Separator)) + 1
}
