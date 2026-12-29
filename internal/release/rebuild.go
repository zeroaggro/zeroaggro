package release

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// Rebuilder builds release binaries from source, bit for bit as the
// release workflow does. The signer compares the result with the published
// bytes, so nothing a shared build runner produced is signed on its word.
type Rebuilder interface {
	// Rebuild builds every target from src and returns one Digest per
	// target, in the same order.
	Rebuild(ctx context.Context, src Source, targets []BuildTarget) ([]Digest, error)
}

// Source is a clean checkout of the commit being signed.
type Source struct {
	// Root is a private directory with the commit's public/ in it. The
	// Rebuilder may use the rest of it as scratch space; the signer
	// removes it afterwards.
	Root string
	// Version and Commit are stamped into the binaries.
	Version string
	Commit  string
	// CommitTime is the committer time (the workflow's SOURCE_DATE_EPOCH).
	CommitTime time.Time
}

// BuildTarget is one release binary.
type BuildTarget struct{ Component, OS, Arch string }

// Digest identifies a binary's bytes.
type Digest struct {
	SHA256 string
	Size   int64
}

// publicDir is the only part of the repository the release binaries are
// built from (the monorepo boundary).
const publicDir = "public"

// rebuildDirPrefix names the work directories below the state directory.
const rebuildDirPrefix = "rebuild-"

// verifyRebuild rebuilds every published binary from rel's commit and
// refuses unless each one is identical to what was downloaded.
func (s *Signer) verifyRebuild(ctx context.Context, rel release, published []update.Artifact) error {
	// Left over from a killed run; the lock is held, so none is in use.
	removeStaleDirs(s.cfg.StateDir, rebuildDirPrefix)
	root, err := os.MkdirTemp(s.cfg.StateDir, rebuildDirPrefix)
	if err != nil {
		return fmt.Errorf("release: rebuild: %w", err)
	}
	defer os.RemoveAll(root)

	if err := s.mirror.checkout(ctx, rel.commit, publicDir, root); err != nil {
		return fmt.Errorf("release: rebuild: checkout: %w", err)
	}
	when, err := s.mirror.commitTime(ctx, rel.commit)
	if err != nil {
		return fmt.Errorf("release: rebuild: %w", err)
	}
	targets := make([]BuildTarget, len(published))
	for i, a := range published {
		targets[i] = BuildTarget{Component: a.Component, OS: a.OS, Arch: a.Arch}
	}
	s.log.Info("rebuilding from source", "commit", rel.commit, "binaries", len(targets))
	src := Source{Root: root, Version: rel.version, Commit: rel.commit, CommitTime: when}
	built, err := s.rebuilder.Rebuild(ctx, src, targets)
	if err != nil {
		return fmt.Errorf("release: rebuild: %w", err)
	}
	if len(built) != len(published) {
		return fmt.Errorf("release: rebuild: got %d binaries, want %d", len(built), len(published))
	}
	var bad []error
	for i, a := range published {
		if built[i].SHA256 != a.SHA256 || built[i].Size != a.Size {
			bad = append(bad, fmt.Errorf("release: %s does not match the rebuild of commit %s: published sha256 %s (%d bytes), rebuilt %s (%d bytes)",
				ArtifactFileName(a.Component, rel.version, a.OS, a.Arch), rel.commit, a.SHA256, a.Size, built[i].SHA256, built[i].Size))
		}
	}
	if len(bad) > 0 {
		return errors.Join(bad...)
	}
	s.log.Info("every binary matches its rebuild", "binaries", len(built))
	return nil
}

// removeStaleDirs deletes the directories in dir whose name starts with
// prefix.
func removeStaleDirs(dir, prefix string) {
	stale, _ := filepath.Glob(filepath.Join(dir, prefix+"*"))
	for _, d := range stale {
		if fi, err := os.Lstat(d); err == nil && fi.IsDir() {
			os.RemoveAll(d)
		}
	}
}

// goVersionRE finds the Go version a release workflow pins.
var goVersionRE = regexp.MustCompile(`(?m)^[ \t]+GO_VERSION:[ \t]*["']?([0-9][0-9.]*)["']?[ \t]*\r?$`)

const nvmrcPath = publicDir + "/ui/.nvmrc"

// workflowPath is the workflow that builds channel's binaries.
func workflowPath(channel update.Channel) string {
	if channel == update.ChannelStable {
		return ".gitea/workflows/release.yml"
	}
	return ".gitea/workflows/edge.yml"
}

// checkPins refuses a commit whose workflow builds with other Go or Node
// versions than the configured toolchains. A mismatch would usually show up
// as different bytes anyway; this says why, before anything is downloaded.
func (s *Signer) checkPins(ctx context.Context, channel update.Channel, commit string) error {
	wf := workflowPath(channel)
	raw, err := s.mirror.fileAt(ctx, commit, wf)
	if err != nil {
		return fmt.Errorf("release: toolchain pins: %w", err)
	}
	m := goVersionRE.FindAllSubmatch(raw, -1)
	if len(m) != 1 {
		return fmt.Errorf("release: toolchain pins: %s at %s has %d GO_VERSION lines, want 1", wf, commit, len(m))
	}
	nvmrc, err := s.mirror.fileAt(ctx, commit, nvmrcPath)
	if err != nil {
		return fmt.Errorf("release: toolchain pins: %w", err)
	}
	for _, p := range []struct{ name, file, want, have string }{
		{"Go", wf, "go" + string(m[0][1]), s.cfg.Rebuild.GoVersion},
		{"Node", nvmrcPath, "v" + strings.TrimPrefix(strings.TrimSpace(string(nvmrc)), "v"), s.cfg.Rebuild.NodeVersion},
	} {
		if p.want != p.have {
			return fmt.Errorf("release: %s toolchain mismatch: commit %s pins %q (%s), the signer is configured for %q; "+
				"install the pinned toolchain (docs/release-signing.md, \"The rebuild toolchains\")", p.name, commit, p.want, p.file, p.have)
		}
	}
	return nil
}
