package hostupdate

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/updatestate"
)

// maxEnvFile bounds the .env file checkPlainCompose reads.
const maxEnvFile = 1 << 20

// configTimeout bounds one "docker compose config" of the plain-Compose
// check. Compose only reads local files for it, so 15 s is ample; the
// check runs in every Switch, and two of them must fit the stop bound
// (docs/host-updater.md, "Stopping a run").
const configTimeout = 15 * time.Second

// listSep separates COMPOSE_FILE's entries, as in Compose: ":" on Linux.
const listSep = string(filepath.ListSeparator)

// notInPaths are the characters composeFileSetting refuses in COMPOSE_FILE:
// quotes, variables, comments and whitespace, which Compose's dotenv
// parser reads in ways not checked here, and the backslash escape where it
// is not the path separator (everywhere but Windows).
var notInPaths = func() string {
	s := "\"'$#` \t"
	if filepath.Separator != '\\' {
		s += "\\"
	}
	return s
}()

// checkPlainCompose makes sure that what an operator types, a plain
// "docker compose ..." in the project directory, runs the project the
// updater manages, with the image the updater installed. Without it, a
// routine "docker compose up -d" would recreate the service from the
// image in .env, an older release, against a schema the installed one
// has migrated.
//
// Plain Compose reads only the project's .env, and of the override
// mechanisms only COMPOSE_FILE works from there (COMPOSE_ENV_FILES does
// not). So .env must set COMPOSE_FILE to compose.files and then the
// override file. checkPlainCompose refuses (compose_plain_mismatch) unless
//
//  1. the override file exists (a plain Compose that names a missing file
//     fails);
//  2. .env sets COMPOSE_FILE exactly once, in the one form read here the
//     way Compose reads it, to exactly those files in that order;
//  3. "docker compose config --format json", run plainly in the project
//     directory, prints byte for byte what the updater's own invocation
//     prints (samePlainModel).
//
// Before the first install the override file is neutral (services: {}),
// so 3 cannot tell whether a plain Compose reads it at all. That is why
// Switch checks again once the file names the new image (checkSwitched):
// only that check proves the point, on every install.
func (d *Docker) checkPlainCompose(ctx context.Context) error {
	c := d.cfg.Compose
	if err := checkProject(c); err != nil {
		return err
	}
	if _, err := os.Lstat(c.OverrideFile); errors.Is(err, fs.ErrNotExist) {
		return codedError{codeComposePlainMismatch, fmt.Errorf("the override file %s does not exist; create it (services: {}, root 0600) and name it last in COMPOSE_FILE in %s (docs/host-updater.md, Install)", c.OverrideFile, c.EnvFile)}
	}
	want := append(slices.Clone(c.Files), c.OverrideFile)
	got, err := composeFileSetting(c.EnvFile, c.ProjectDir)
	if err != nil {
		return codedError{codeComposePlainMismatch, fmt.Errorf("%s: %w; set COMPOSE_FILE=%s", c.EnvFile, err, strings.Join(want, listSep))}
	}
	if !slices.Equal(got, want) {
		return codedError{codeComposePlainMismatch, fmt.Errorf("%s: COMPOSE_FILE names %s, want %s: a plain docker compose would run another project than the updater", c.EnvFile, strings.Join(got, listSep), strings.Join(want, listSep))}
	}
	env, err := d.prepare(ctx)
	if err != nil {
		return err
	}
	_, err = d.samePlainModel(ctx, env)
	return err
}

// checkSwitched is the plain-Compose check of Switch, after it wrote the
// override file for ref: a plain "docker compose config" must resolve the
// updater's model, and in it the service's image must be ref.
func (d *Docker) checkSwitched(ctx context.Context, env []string, ref ImageRef) error {
	plain, err := d.samePlainModel(ctx, env)
	if err != nil {
		return err
	}
	var model composeModel
	if err := json.Unmarshal(plain, &model); err != nil {
		return codedError{codeComposePlainMismatch, fmt.Errorf("plain docker compose config: %w", err)}
	}
	if got := model.Services[d.cfg.Compose.Service].Image; got != ref.String() {
		return codedError{codeComposePlainMismatch, fmt.Errorf("with the override file written, a plain docker compose in %s runs %s, not %s: it does not read the override file (COMPOSE_FILE in %s, COMPOSE_* variables)", d.cfg.Compose.ProjectDir, got, ref, d.cfg.Compose.EnvFile)}
	}
	return nil
}

// samePlainModel runs "docker compose config --format json" the updater's
// way and plainly in the project directory, and returns the plain output
// if both are byte for byte the same.
func (d *Docker) samePlainModel(ctx context.Context, env []string) ([]byte, error) {
	c := d.cfg.Compose
	managed, err := d.exec(ctx, configTimeout, env, d.composeArgv("config", "--format", "json")...)
	if err != nil {
		return nil, codedError{codeOr(err, codeComposeInvalid), fmt.Errorf("docker compose config: %w", err)}
	}
	plain, err := d.exec(ctx, configTimeout, env, d.cfg.Docker, "compose", "config", "--format", "json")
	if err != nil {
		return nil, codedError{codeOr(err, codeComposePlainMismatch), fmt.Errorf("plain docker compose config in %s: %w", c.ProjectDir, err)}
	}
	if !bytes.Equal(managed, plain) {
		return nil, codedError{codeComposePlainMismatch, fmt.Errorf("a plain docker compose config in %s resolves another model than the updater's (check COMPOSE_* settings in %s)", c.ProjectDir, c.EnvFile)}
	}
	return plain, nil
}

// composeFileSetting returns the files .env's COMPOSE_FILE names, relative
// ones resolved against dir (where a plain Compose runs). It accepts only
// what it reads exactly as Compose's dotenv parser does, and refuses the
// rest:
//
//   - any other line that mentions COMPOSE_FILE (in any case), such as
//     "export COMPOSE_FILE=...", "COMPOSE_FILE: ..." (YAML style, which
//     Compose reads too) or "COMPOSE_FILE = ...", and a second
//     COMPOSE_FILE=;
//   - any line that mentions COMPOSE_PATH_SEPARATOR;
//   - a quoted value of any key that does not end on its line: Compose
//     reads such a value across lines, so a COMPOSE_FILE= line inside it
//     is not a setting, and this parser keeps no multi-line state;
//   - a COMPOSE_FILE value with variables, escapes, whitespace, a comment
//     or unbalanced quotes.
//
// Switch's checkSwitched stays the proof: it compares Compose's own view.
func composeFileSetting(envFile, dir string) ([]string, error) {
	raw, _, err := updatestate.ReadFile(envFile, maxEnvFile)
	if err != nil {
		return nil, err
	}
	var values []string
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 0, 64<<10), maxEnvFile)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimLeft(sc.Text(), " \t")
		if line == "" || line[0] == '#' {
			continue
		}
		if !quotesClosed(line) {
			return nil, fmt.Errorf("line %d: a quoted value that does not end on its line is not supported", n)
		}
		upper := strings.ToUpper(line)
		if strings.Contains(upper, "COMPOSE_PATH_SEPARATOR") {
			return nil, fmt.Errorf("line %d: COMPOSE_PATH_SEPARATOR is not supported; remove it", n)
		}
		if !strings.Contains(upper, "COMPOSE_FILE") {
			continue
		}
		value, ok := strings.CutPrefix(line, "COMPOSE_FILE=")
		if !ok {
			return nil, fmt.Errorf("line %d mentions COMPOSE_FILE but is not COMPOSE_FILE=<files>; use only that form", n)
		}
		values = append(values, strings.TrimRight(value, " \t"))
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	switch len(values) {
	case 0:
		return nil, errors.New("COMPOSE_FILE is not set")
	case 1:
	default:
		return nil, fmt.Errorf("COMPOSE_FILE is set %d times", len(values))
	}
	v := values[0]
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
		v = v[1 : len(v)-1]
	}
	if v == "" || strings.ContainsAny(v, notInPaths) {
		return nil, fmt.Errorf("COMPOSE_FILE=%s is not a plain list of paths", values[0])
	}
	var files []string
	for _, p := range strings.Split(v, listSep) {
		if p == "" {
			return nil, fmt.Errorf("COMPOSE_FILE=%s has an empty entry", values[0])
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(dir, p)
		}
		files = append(files, filepath.Clean(p))
	}
	return files, nil
}

// quotesClosed reports whether line's value, if it starts with a quote,
// ends that quote on the same line. Like Compose's dotenv parser it takes
// the value after the first "=" or ":", skips leading blanks, and does not
// count a quote that follows a backslash.
func quotesClosed(line string) bool {
	i := strings.IndexAny(line, "=:")
	if i < 0 {
		return true
	}
	v := strings.TrimLeft(line[i+1:], " \t")
	if v == "" || (v[0] != '"' && v[0] != '\'' && v[0] != '`') {
		return true
	}
	for j := 1; j < len(v); j++ {
		if v[j] == v[0] && v[j-1] != '\\' {
			return true
		}
	}
	return false
}
