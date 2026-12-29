package release

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// mainRef is the only branch the signer trusts.
const mainRef = "refs/heads/main"

// protocolDir is where the wire protocol constants live in the repository.
const protocolDir = "public/pkg/protocol"

// gitRepo runs the git CLI against one repository (a bare mirror or a
// work tree) with a sanitized environment: no system or global config, no
// prompts, no replace objects, only the https and file transports.
type gitRepo struct {
	dir  string
	env  []string // added to the sanitized environment
	main string   // the ref onMain trusts; "" means mainRef
}

// gitEnvKeep are the environment variables git still gets (finding
// binaries and temp files); everything else is dropped.
var gitEnvKeep = []string{"PATH", "SYSTEMROOT", "SystemRoot", "TMP", "TEMP", "TMPDIR"}

// gitEnv is the sanitized environment; extra adds config entries through
// GIT_CONFIG_COUNT (environment, not argv: a credential on the command
// line would be visible to every user of the host).
func gitEnv(extra ...[2]string) []string {
	env := []string{
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_NO_REPLACE_OBJECTS=1",
		"LC_ALL=C",
	}
	for _, k := range gitEnvKeep {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	if len(extra) > 0 {
		env = append(env, "GIT_CONFIG_COUNT="+strconv.Itoa(len(extra)))
		for i, kv := range extra {
			n := strconv.Itoa(i)
			env = append(env, "GIT_CONFIG_KEY_"+n+"="+kv[0], "GIT_CONFIG_VALUE_"+n+"="+kv[1])
		}
	}
	return env
}

// gitExitError is git exiting non-zero.
type gitExitError struct {
	args   []string
	code   int
	stderr string
}

func (e *gitExitError) Error() string {
	return fmt.Sprintf("git %s: exit %d: %s", strings.Join(e.args, " "), e.code, e.stderr)
}

func (g gitRepo) run(ctx context.Context, args ...string) ([]byte, error) {
	return g.runWith(ctx, nil, args...)
}

// runWith is run with extra config entries passed through the environment.
func (g gitRepo) runWith(ctx context.Context, extra [][2]string, args ...string) ([]byte, error) {
	full := append([]string{
		// The mirror belongs to the signer and the work tree of
		// edge-version to the CI job; ownership checks only get in the way
		// (no global config here to list safe directories).
		"-c", "safe.directory=*",
		"-c", "protocol.allow=never",
		"-c", "protocol.https.allow=always",
		"-c", "protocol.file.allow=always",
		"-C", g.dir,
	}, args...)
	cmd := exec.CommandContext(ctx, "git", full...)
	cmd.Env = append(gitEnv(extra...), g.env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			msg := strings.TrimSpace(stderr.String())
			if len(msg) > 500 {
				msg = msg[:500] + "…"
			}
			return nil, &gitExitError{args: args, code: ee.ExitCode(), stderr: msg}
		}
		return nil, fmt.Errorf("git %s: %w", args[0], err)
	}
	return stdout.Bytes(), nil
}

// updateMirror creates the bare mirror on first use and fetches main and
// all tags from url (pruning deleted ones). auth, when set, is an
// Authorization header value sent to url only.
func (g gitRepo) updateMirror(ctx context.Context, url, auth string) error {
	if _, err := os.Stat(filepath.Join(g.dir, "HEAD")); errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(g.dir, 0o700); err != nil {
			return fmt.Errorf("release: mirror: %w", err)
		}
		if _, err := g.run(ctx, "init", "--quiet", "--bare"); err != nil {
			return fmt.Errorf("release: mirror: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("release: mirror: %w", err)
	}
	var extra [][2]string
	if auth != "" {
		extra = append(extra, [2]string{"http." + url + ".extraHeader", "Authorization: " + auth})
	}
	if _, err := g.runWith(ctx, extra, "fetch", "--quiet", "--prune", "--no-tags", url,
		"+"+mainRef+":"+mainRef, "+refs/tags/*:refs/tags/*"); err != nil {
		return fmt.Errorf("release: mirror fetch: %w", err)
	}
	return nil
}

// hasCommit reports whether commit exists as a commit object.
func (g gitRepo) hasCommit(ctx context.Context, commit string) (bool, error) {
	_, err := g.run(ctx, "cat-file", "-e", commit+"^{commit}")
	var ee *gitExitError
	if errors.As(err, &ee) {
		return false, nil // missing, or not a commit
	}
	return err == nil, err
}

// isAncestor reports whether commit is ref or an ancestor of it.
func (g gitRepo) isAncestor(ctx context.Context, commit, ref string) (bool, error) {
	_, err := g.run(ctx, "merge-base", "--is-ancestor", commit, ref)
	var ee *gitExitError
	if errors.As(err, &ee) && ee.code == 1 {
		return false, nil
	}
	return err == nil, err
}

// onMain checks that commit exists and is on main.
func (g gitRepo) onMain(ctx context.Context, commit string) error {
	ok, err := g.hasCommit(ctx, commit)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("release: commit %s is not in the mirror (not on main)", commit)
	}
	main := g.main
	if main == "" {
		main = mainRef
	}
	ok, err = g.isAncestor(ctx, commit, main)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("release: commit %s is not on main", commit)
	}
	return nil
}

// annotatedTag returns the commit an annotated tag points at and its
// message (without a signature block). Lightweight tags, tags of other
// objects and tag objects naming another tag are refused.
func (g gitRepo) annotatedTag(ctx context.Context, tag string) (commit, message string, err error) {
	ref := "refs/tags/" + tag
	typ, err := g.run(ctx, "cat-file", "-t", ref)
	if err != nil {
		return "", "", fmt.Errorf("release: tag %s not found: %w", tag, err)
	}
	if t := strings.TrimSpace(string(typ)); t != "tag" {
		return "", "", fmt.Errorf("release: tag %s is a lightweight tag (%s); stable releases need an annotated tag (git tag -a)", tag, t)
	}
	raw, err := g.run(ctx, "cat-file", "tag", ref)
	if err != nil {
		return "", "", err
	}
	headers, body, _ := strings.Cut(string(raw), "\n\n")
	var object, objType, name string
	for _, line := range strings.Split(headers, "\n") {
		k, v, _ := strings.Cut(line, " ")
		switch k {
		case "object":
			object = v
		case "type":
			objType = v
		case "tag":
			name = v
		}
	}
	if objType != "commit" || !commitRE.MatchString(object) {
		return "", "", fmt.Errorf("release: tag %s does not point at a commit", tag)
	}
	if name != tag {
		return "", "", fmt.Errorf("release: ref %s holds a tag object named %q", ref, name)
	}
	return object, stripSignature(body), nil
}

// commitMessage returns commit's message.
func (g gitRepo) commitMessage(ctx context.Context, commit string) (string, error) {
	raw, err := g.run(ctx, "cat-file", "commit", commit)
	if err != nil {
		return "", err
	}
	_, msg, ok := strings.Cut(string(raw), "\n\n")
	if !ok {
		return "", nil
	}
	return msg, nil
}

// stripSignature drops a PGP or SSH signature appended to a tag message.
func stripSignature(msg string) string {
	for _, marker := range []string{"-----BEGIN PGP SIGNATURE-----", "-----BEGIN SSH SIGNATURE-----", "-----BEGIN SIGNED MESSAGE-----"} {
		if i := strings.Index(msg, marker); i >= 0 {
			msg = msg[:i]
		}
	}
	return msg
}

// commitTime is commit's committer time.
func (g gitRepo) commitTime(ctx context.Context, commit string) (time.Time, error) {
	out, err := g.run(ctx, "log", "-1", "--format=%ct", commit)
	if err != nil {
		return time.Time{}, err
	}
	sec, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	if err != nil {
		return time.Time{}, fmt.Errorf("release: commit time: %w", err)
	}
	return time.Unix(sec, 0).UTC(), nil
}

// checkout writes the files of commit's top-level directory dir to
// root/dir. It uses its own index, runs no hooks, and applies no filters or
// line ending settings beyond the repository's .gitattributes.
func (g gitRepo) checkout(ctx context.Context, commit, dir, root string) error {
	g.env = []string{"GIT_INDEX_FILE=" + filepath.Join(root, "index")}
	if _, err := g.run(ctx, "--work-tree="+root, "read-tree", "--prefix="+dir+"/", commit+":"+dir); err != nil {
		return err
	}
	_, err := g.run(ctx, "--work-tree="+root, "checkout-index", "--all", "--quiet")
	return err
}

// height is git rev-list --count commit.
func (g gitRepo) height(ctx context.Context, commit string) (uint64, error) {
	out, err := g.run(ctx, "rev-list", "--count", commit)
	if err != nil {
		return 0, err
	}
	n, err := strconv.ParseUint(strings.TrimSpace(string(out)), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("release: rev-list --count: %w", err)
	}
	return n, nil
}

// tagsMerged lists the annotated v* tags reachable from commit.
// Lightweight tags are skipped: sign-stable refuses them, so they must not
// raise edge versions either (a stray one would push every edge build
// above what the real release tag derives later).
func (g gitRepo) tagsMerged(ctx context.Context, commit string) ([]string, error) {
	out, err := g.run(ctx, "for-each-ref", "--merged", commit,
		"--format=%(objecttype) %(refname:strip=2)", "refs/tags/v*")
	if err != nil {
		return nil, err
	}
	var tags []string
	for _, line := range strings.Split(string(out), "\n") {
		if kind, name, ok := strings.Cut(strings.TrimSpace(line), " "); ok && kind == "tag" {
			tags = append(tags, name)
		}
	}
	return tags, nil
}

// protocolSources returns the non-test .go files of protocolDir at commit.
func (g gitRepo) protocolSources(ctx context.Context, commit string) (map[string][]byte, error) {
	out, err := g.run(ctx, "ls-tree", "-z", commit, "--", protocolDir+"/")
	if err != nil {
		return nil, err
	}
	files := map[string][]byte{}
	for _, entry := range strings.Split(string(out), "\x00") {
		if entry == "" {
			continue
		}
		meta, path, ok := strings.Cut(entry, "\t")
		f := strings.Fields(meta)
		if !ok || len(f) != 3 || f[1] != "blob" {
			continue
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			continue
		}
		src, err := g.run(ctx, "cat-file", "blob", f[2])
		if err != nil {
			return nil, err
		}
		files[path] = src
	}
	return files, nil
}

// changedFiles lists the files under dir that were added or modified from
// from to to (git diff-tree --diff-filter=AM, renames split into delete
// and add).
func (g gitRepo) changedFiles(ctx context.Context, from, to, dir string) ([]string, error) {
	out, err := g.run(ctx, "diff-tree", "-r", "-z", "--no-renames", "--diff-filter=AM", "--name-only",
		from, to, "--", dir+"/")
	if err != nil {
		return nil, err
	}
	var files []string
	for _, p := range strings.Split(string(out), "\x00") {
		if p != "" {
			files = append(files, p)
		}
	}
	return files, nil
}

// fileAt returns the content of path at commit.
func (g gitRepo) fileAt(ctx context.Context, commit, path string) ([]byte, error) {
	return g.run(ctx, "cat-file", "blob", commit+":"+path)
}

// filesAt lists the files under dir at commit (recursively).
func (g gitRepo) filesAt(ctx context.Context, commit, dir string) ([]string, error) {
	out, err := g.run(ctx, "ls-tree", "-r", "-z", "--name-only", commit, "--", dir+"/")
	if err != nil {
		return nil, err
	}
	var files []string
	for _, p := range strings.Split(string(out), "\x00") {
		if p != "" {
			files = append(files, p)
		}
	}
	return files, nil
}
