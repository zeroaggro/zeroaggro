package release

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/zeroaggro/zeroaggro/pkg/migration"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// EdgeVersion returns the edge version of commit in the git repository at
// dir (a work tree or bare repository with the tags fetched):
// v<next>-edge.<height>.g<sha7> (ADR 0009), where <next> is the highest
// stable tag v<M>.<m>.<p> reachable from commit with p+1 (v0.1.0 when there
// is none; pre-release tags never count) and <height> is
// git rev-list --count commit. The signer and the edge workflow both use
// it, so they agree on the version.
func EdgeVersion(ctx context.Context, dir, commit string) (string, error) {
	if !commitRE.MatchString(commit) {
		return "", fmt.Errorf("release: commit must be 40 lowercase hex digits, got %q", commit)
	}
	return edgeVersion(ctx, gitRepo{dir: dir}, commit)
}

func edgeVersion(ctx context.Context, g gitRepo, commit string) (string, error) {
	ok, err := g.hasCommit(ctx, commit)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("release: commit %s not found", commit)
	}
	tags, err := g.tagsMerged(ctx, commit)
	if err != nil {
		return "", err
	}
	major, minor, patch := uint64(0), uint64(1), uint64(0) // v0.1.0 without a stable tag
	var best update.Version
	found := false
	for _, tag := range tags {
		m := stableTagRE.FindStringSubmatch(tag)
		if m == nil {
			continue
		}
		v, err := update.ParseVersion(tag)
		if err != nil {
			continue // e.g. a number overflowing uint64
		}
		if found && v.Compare(best) <= 0 {
			continue
		}
		best, found = v, true
		major, _ = strconv.ParseUint(m[1], 10, 64)
		minor, _ = strconv.ParseUint(m[2], 10, 64)
		patch, _ = strconv.ParseUint(m[3], 10, 64)
		if patch == math.MaxUint64 {
			return "", fmt.Errorf("release: tag %s has no next patch version", tag)
		}
		patch++
	}
	height, err := g.height(ctx, commit)
	if err != nil {
		return "", err
	}
	s := fmt.Sprintf("v%d.%d.%d-edge.%d.g%s", major, minor, patch, height, commit[:7])
	if _, err := update.ParseVersion(s); err != nil {
		return "", fmt.Errorf("release: edge version: %w", err)
	}
	return s, nil
}

// trailers are the release trailers of a tag or commit message.
type trailers struct {
	securityForced bool
	minUpdateFrom  string
}

var trailerLineRE = regexp.MustCompile(`^([A-Za-z0-9-]+):[ \t]*(.*?)[ \t]*$`)

// parseTrailers reads Security-Forced: true|false and
// Min-Update-From: vX.Y.Z from msg. They count on any line of the message
// that starts with the key (case-insensitive), not only in the last
// paragraph: Gitea appends its own trailers (Reviewed-on, …) after a
// squash-merge description, and a trailer silently ignored there would
// drop a security flag. A malformed value or a repeated key is an error.
func parseTrailers(msg string) (trailers, error) {
	var t trailers
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.ReplaceAll(msg, "\r\n", "\n"), "\n") {
		m := trailerLineRE.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		key := strings.ToLower(m[1])
		if key != "security-forced" && key != "min-update-from" {
			continue
		}
		if seen[key] {
			return trailers{}, fmt.Errorf("release: trailer %s appears more than once", m[1])
		}
		seen[key] = true
		switch key {
		case "security-forced":
			switch m[2] {
			case "true":
				t.securityForced = true
			case "false":
			default:
				return trailers{}, fmt.Errorf("release: Security-Forced must be true or false, got %q", m[2])
			}
		case "min-update-from":
			if !stableTagRE.MatchString(m[2]) {
				return trailers{}, fmt.Errorf("release: Min-Update-From must be v<major>.<minor>.<patch>, got %q", m[2])
			}
			if _, err := update.ParseVersion(m[2]); err != nil {
				return trailers{}, fmt.Errorf("release: Min-Update-From: %w", err)
			}
			t.minUpdateFrom = m[2]
		}
	}
	return t, nil
}

// protocolConsts parses the integer constants Version and
// MinSupportedVersion from the given Go sources (path → source). Each must
// be declared exactly once with an integer literal value.
func protocolConsts(files map[string][]byte) (update.ProtocolCompat, error) {
	want := map[string]bool{"Version": true, "MinSupportedVersion": true}
	got := map[string]int{}
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	fset := token.NewFileSet()
	for _, p := range paths {
		f, err := parser.ParseFile(fset, p, files[p], parser.SkipObjectResolution)
		if err != nil {
			return update.ProtocolCompat{}, fmt.Errorf("release: protocol: %w", err)
		}
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			for _, spec := range gd.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, name := range vs.Names {
					if !want[name.Name] {
						continue
					}
					if _, dup := got[name.Name]; dup {
						return update.ProtocolCompat{}, fmt.Errorf("release: protocol: %s is declared more than once", name.Name)
					}
					if len(vs.Values) != len(vs.Names) {
						return update.ProtocolCompat{}, fmt.Errorf("release: protocol: %s (%s) has no explicit value", name.Name, p)
					}
					lit, ok := vs.Values[i].(*ast.BasicLit)
					if !ok || lit.Kind != token.INT {
						return update.ProtocolCompat{}, fmt.Errorf("release: protocol: %s (%s) is not an integer literal", name.Name, p)
					}
					n, err := strconv.ParseInt(lit.Value, 0, 32)
					if err != nil {
						return update.ProtocolCompat{}, fmt.Errorf("release: protocol: %s: %w", name.Name, err)
					}
					got[name.Name] = int(n)
				}
			}
		}
	}
	v, okV := got["Version"]
	mv, okM := got["MinSupportedVersion"]
	if !okV || !okM {
		return update.ProtocolCompat{}, fmt.Errorf("release: protocol: Version and MinSupportedVersion not both found in %s", protocolDir)
	}
	if mv < 1 || mv > v {
		return update.ProtocolCompat{}, fmt.Errorf("release: protocol: need 1 <= MinSupportedVersion (%d) <= Version (%d)", mv, v)
	}
	return update.ProtocolCompat{Version: v, MinSupported: mv}, nil
}

// rollbackFloors derives the rollback_floor (ADR 0010) of each image
// component in comps for the release of commit at version, from the
// channel's previous signed manifest prev (nil for the channel's first
// release):
//
//   - a component without any migration at commit is refused: migration.Dir
//     is fixed, and after the directory moved it would read as "no unsafe
//     migration" for good;
//   - a component with a migration added or modified after prev.Commit up
//     to commit that carries the header (changedRollbackUnsafe) gets
//     version. A modified one counts so that adding a forgotten header to
//     an already released migration takes effect; the floor it gives is
//     higher than the true one, never lower;
//   - otherwise the component keeps prev's floor;
//   - without one (the channel's first release, or no floor in prev, which
//     may mean "none yet" or a manifest from before rollback_floor) it is
//     derived again, failing closed: the base release's version when any
//     migration at its commit carries the header (unsafeMigrationAt), else
//     none. The base is prev, or this release when there is no prev; a
//     re-run for prev's commit is the same release, so it gets version.
//     That floor is never lower than the true one, only possibly higher,
//     which costs an updater the slower rollback-unsafe path, never a
//     broken rollback.
//
// prev comes from the signer's own state (or the live feed it verified),
// never from the job; commit descends from prev.Commit (checkDescends).
func rollbackFloors(ctx context.Context, g gitRepo, prev *update.Manifest, version, commit string, comps []string) (map[string]string, error) {
	baseVersion, baseCommit := version, commit
	if prev != nil {
		baseVersion, baseCommit = prev.Version, prev.Commit
	}
	out := map[string]string{}
	for _, comp := range comps {
		dir, ok := migration.Dir(comp)
		if !ok {
			return nil, fmt.Errorf("release: no migrations directory known for image component %q", comp)
		}
		migs, err := migrationsAt(ctx, g, commit, dir)
		if err != nil {
			return nil, err
		}
		if len(migs) == 0 {
			return nil, fmt.Errorf("release: %s has no migrations (*.sql in %s) at %s; refusing to derive its rollback_floor", comp, dir, commit)
		}
		if prev != nil {
			changed, err := changedRollbackUnsafe(ctx, g, prev.Commit, commit, dir)
			if err != nil {
				return nil, err
			}
			if changed {
				out[comp] = version
				continue
			}
			if im, ok := prev.Image(comp); ok && im.RollbackFloor != "" {
				out[comp] = im.RollbackFloor
				continue
			}
		}
		hasUnsafe, err := unsafeMigrationAt(ctx, g, baseCommit, dir)
		if err != nil {
			return nil, err
		}
		if hasUnsafe {
			out[comp] = baseVersion
		}
	}
	return out, nil
}

// isMigration reports whether path is a migration of dir: a *.sql file
// directly in it (what the stores embed).
func isMigration(dir, path string) bool {
	name, ok := strings.CutPrefix(path, dir+"/")
	return ok && migration.IsMigration(name)
}

// migrationsAt lists the migrations of dir at commit.
func migrationsAt(ctx context.Context, g gitRepo, commit, dir string) ([]string, error) {
	files, err := g.filesAt(ctx, commit, dir)
	if err != nil {
		return nil, err
	}
	var migs []string
	for _, p := range files {
		if isMigration(dir, p) {
			migs = append(migs, p)
		}
	}
	return migs, nil
}

// changedRollbackUnsafe reports whether a migration of dir added or
// modified from from to to (renames count as added) carries
// migration.RollbackUnsafeHeader at to. A line that looks like a misspelt header is
// an error: the signer refuses the release.
func changedRollbackUnsafe(ctx context.Context, g gitRepo, from, to, dir string) (bool, error) {
	changed, err := g.changedFiles(ctx, from, to, dir)
	if err != nil {
		return false, err
	}
	found := false
	for _, p := range changed {
		if !isMigration(dir, p) {
			continue
		}
		src, err := g.fileAt(ctx, to, p)
		if err != nil {
			return false, err
		}
		unsafe, err := migration.RollbackUnsafe(src)
		if err != nil {
			return false, fmt.Errorf("release: %w (%s at %s)", err, p, to)
		}
		found = found || unsafe
	}
	return found, nil
}

// unsafeMigrationAt reports whether any migration of dir at commit carries
// migration.RollbackUnsafeHeader. It only feeds the fail-closed re-derivation in
// rollbackFloors, so a line that looks like a misspelt header counts as
// unsafe here instead of refusing: the migration may be released already,
// and fixing it is a modification that changedRollbackUnsafe checks.
func unsafeMigrationAt(ctx context.Context, g gitRepo, commit, dir string) (bool, error) {
	migs, err := migrationsAt(ctx, g, commit, dir)
	if err != nil {
		return false, err
	}
	for _, p := range migs {
		src, err := g.fileAt(ctx, commit, p)
		if err != nil {
			return false, err
		}
		if unsafe, err := migration.RollbackUnsafe(src); unsafe || err != nil {
			return true, nil
		}
	}
	return false, nil
}
