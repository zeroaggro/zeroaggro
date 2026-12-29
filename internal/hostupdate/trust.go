package hostupdate

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/zeroaggro/zeroaggro/internal/updatestate"
)

// Status codes of the host checks (Runtime errors carry them).
const (
	// codeComposeInsecure: someone other than root could change the
	// Compose project, a compose file, the env file or the override
	// compose file (or its directory), or a compose file pulls in files the
	// updater does not check (include, extends.file).
	codeComposeInsecure = "compose_insecure"
	// codeComposeInvalid: a Compose project file is missing or unreadable.
	codeComposeInvalid = "compose_invalid"
	// codeComposeUnsupported: Docker Compose is missing or older than
	// minComposeVersion.
	codeComposeUnsupported = "compose_unsupported"
	// codeDockerInsecure: someone other than root could change the docker
	// CLI's config, its plugins or a directory of the pinned PATH.
	codeDockerInsecure = "docker_insecure"
	// codeBinaryInsecure: someone other than root could change a binary
	// the updater runs (docker, the backup hook).
	codeBinaryInsecure = "binary_insecure"
	// codeComposePlainMismatch: a plain "docker compose" in the project
	// directory would not run the project the updater manages: .env's
	// COMPOSE_FILE does not list compose.files and then the override file,
	// the override file is missing, or the two resolve to different
	// models. An operator's "docker compose up" would then recreate the
	// service on another image.
	codeComposePlainMismatch = "compose_plain_mismatch"
)

// The environment of every command the updater runs is built from these,
// nothing inherited: PATH holds the directories of pinnedPath that exist
// and passed dockerHost.check (as real paths), HOME is root's, and
// DOCKER_HOST names the default socket, which also overrides a docker
// context set in root's config. Without COMPOSE_* from the caller, Compose
// reads only the files the updater names.
const (
	pinnedPath       = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	pinnedDockerHost = "unix:///var/run/docker.sock"
)

// defaultCredHelpers are the credential helpers the docker CLI may run
// when config.json names no credsStore (docker/cli, credentials
// DetectDefaultStore); they are checked wherever the PATH has them.
var defaultCredHelpers = []string{"pass", "secretservice", "desktop", "osxkeychain"}

// systemPluginDirs are where the docker CLI looks for plugins such as
// docker-compose on Linux, besides $HOME/.docker/cli-plugins and the
// config's cliPluginsExtraDirs (docker/cli, cli-plugins/manager).
var systemPluginDirs = []string{
	"/usr/local/lib/docker/cli-plugins",
	"/usr/local/libexec/docker/cli-plugins",
	"/usr/lib/docker/cli-plugins",
	"/usr/libexec/docker/cli-plugins",
}

// minComposeVersion is the oldest Docker Compose the updater runs: the
// oldest the override file and the plain-Compose check (COMPOSE_FILE read
// from .env) were verified with.
var minComposeVersion = [3]int{2, 24, 0}

// Limits of the files the checks read.
const (
	maxComposeFile  = 1 << 20
	maxDockerConfig = 1 << 20
)

var (
	composeVersionRE = regexp.MustCompile(`^v?(\d{1,4})\.(\d{1,4})\.(\d{1,4})`)
	helperNameRE     = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,64}$`)
)

// trustError gives err the status code insecure when it says someone else
// could change a path, and other otherwise (a missing file, an I/O error).
func trustError(insecure, other, what string, err error) error {
	var ipe *updatestate.InsecurePathError
	var ide *updatestate.InsecureDirError
	code := other
	if errors.As(err, &ipe) || errors.As(err, &ide) {
		code = insecure
	}
	return codedError{code, fmt.Errorf("%s: %w", what, err)}
}

// checkProject checks what Compose reads for the service: the project
// directory, every compose file (and that none pulls in another file), the
// env file, and the override compose file (once it exists) and its
// directory. Each must be root's own and not writable by group or others,
// and so must every directory above it; no symlinks
// (updatestate.CheckFileTree).
func checkProject(c Compose) error {
	if err := updatestate.CheckDirTree(c.ProjectDir); err != nil {
		return trustError(codeComposeInsecure, codeComposeInvalid, "compose project directory", err)
	}
	for _, f := range c.Files {
		if err := updatestate.CheckFileTree(f); err != nil {
			return trustError(codeComposeInsecure, codeComposeInvalid, "compose file", err)
		}
		if err := checkComposeModel(f); err != nil {
			return err
		}
	}
	if err := updatestate.CheckFileTree(c.EnvFile); err != nil {
		return trustError(codeComposeInsecure, codeComposeInvalid, "compose env file", err)
	}
	if err := updatestate.CheckDirTree(filepath.Dir(c.OverrideFile)); err != nil {
		return trustError(codeComposeInsecure, codeComposeInvalid, "override file directory", err)
	}
	switch err := updatestate.CheckFile(c.OverrideFile); {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return trustError(codeComposeInsecure, codeComposeInvalid, "override file", err)
	}
	return checkComposeModel(c.OverrideFile)
}

// checkComposeModel refuses a compose file that makes Compose read a file
// the updater did not check: a top-level include, or an extends that names
// a file (extends.file). Compose's own config output does not say which
// files it read, so the updater reads the files itself, as a raw YAML node
// tree: an extends with a file anywhere in the file is refused, also in an
// anchor or a merged mapping, and an include also when a merge key brings
// it in. Anything it cannot read that way is refused.
func checkComposeModel(path string) error {
	raw, _, err := updatestate.ReadFile(path, maxComposeFile)
	if err != nil {
		return codedError{codeComposeInvalid, fmt.Errorf("compose file %s: %w", path, err)}
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil && !errors.Is(err, io.EOF) {
		return codedError{codeComposeInvalid, fmt.Errorf("compose file %s: %w", path, err)}
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return codedError{codeComposeInvalid, fmt.Errorf("compose file %s: more than one YAML document", path)}
	}
	if len(doc.Content) == 0 {
		return codedError{codeComposeInvalid, fmt.Errorf("compose file %s is empty", path)}
	}
	root := resolveAlias(doc.Content[0])
	if root.Kind != yaml.MappingNode {
		return codedError{codeComposeInvalid, fmt.Errorf("compose file %s is not a YAML mapping", path)}
	}
	if mappingValue(root, "include") != nil {
		return codedError{codeComposeInsecure, fmt.Errorf("compose file %s uses include, which reads files the updater does not check; list every file under compose.files instead", path)}
	}
	if extendsFile(root) {
		return codedError{codeComposeInsecure, fmt.Errorf("compose file %s has an extends with a file, which reads files the updater does not check; list every file under compose.files instead", path)}
	}
	return nil
}

// resolveAlias follows an alias node to its anchor.
func resolveAlias(n *yaml.Node) *yaml.Node {
	for i := 0; n != nil && n.Kind == yaml.AliasNode && i < 64; i++ {
		n = n.Alias
	}
	return n
}

// mappingValue returns the value of key in mapping m, also when a merge
// key (<<) brings it in; nil when there is none.
func mappingValue(m *yaml.Node, key string) *yaml.Node {
	return mappingValueDepth(m, key, 0)
}

func mappingValueDepth(m *yaml.Node, key string, depth int) *yaml.Node {
	m = resolveAlias(m)
	if m == nil || m.Kind != yaml.MappingNode || depth > 16 {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		k, v := m.Content[i], m.Content[i+1]
		switch {
		case k.Value == key:
			return v
		case k.Tag == "!!merge" || k.Value == "<<":
			merged := []*yaml.Node{v}
			if rv := resolveAlias(v); rv != nil && rv.Kind == yaml.SequenceNode {
				merged = rv.Content
			}
			for _, mm := range merged {
				if found := mappingValueDepth(mm, key, depth+1); found != nil {
					return found
				}
			}
		}
	}
	return nil
}

// extendsFile reports whether any mapping in the tree below n has an
// extends whose value names a file. Aliases are not followed while
// walking (their anchors are walked where they are defined), only to read
// an extends value. A value it cannot read counts as naming a file.
func extendsFile(n *yaml.Node) bool {
	if n == nil {
		return false
	}
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			if n.Content[i].Value != "extends" {
				continue
			}
			v := resolveAlias(n.Content[i+1])
			switch {
			case v == nil:
				return true
			case v.Kind == yaml.MappingNode && mappingValue(v, "file") != nil:
				return true
			case v.Kind != yaml.MappingNode && v.Kind != yaml.ScalarNode:
				return true
			}
		}
	}
	for _, c := range n.Content {
		if extendsFile(c) {
			return true
		}
	}
	return false
}

// dockerConfig is the part of the docker CLI's config.json that makes it
// run other binaries.
type dockerConfig struct {
	CredsStore          string            `json:"credsStore"`
	CredHelpers         map[string]string `json:"credHelpers"`
	CLIPluginsExtraDirs []string          `json:"cliPluginsExtraDirs"`
}

// dockerHost names what the docker CLI reads and runs besides its own
// binary: the directories of the pinned PATH (credential helpers are found
// there), root's home with .docker/config.json, and the plugin
// directories.
type dockerHost struct {
	home       string
	pathDirs   []string
	pluginDirs []string
}

// check refuses a docker installation that someone other than root could
// change: a PATH directory, the .docker directory or its config.json, a
// plugin directory or a plugin (docker-*) in it, or a credential helper
// the docker CLI could run. A directory that does not exist is safe only
// if nobody but root could create it: the nearest directory above it that
// exists is checked instead. Docker runs plugins to list them, so this
// must pass before every docker command. It returns the PATH for the
// commands: the real paths of the pinnedPath directories that exist.
func (h dockerHost) check() (path []string, err error) {
	if h.home == "" || !isAbs(h.home) {
		return nil, codedError{codeDockerInsecure, errors.New("no home directory for the docker CLI's config")}
	}
	for _, dir := range h.pathDirs {
		real, err := checkDirOrCreator(dir)
		if err != nil {
			return nil, trustError(codeDockerInsecure, codeDockerInsecure, "PATH directory", err)
		}
		if real != "" && !slices.Contains(path, real) {
			path = append(path, real)
		}
	}
	dirs := append([]string(nil), h.pluginDirs...)
	helpers := append([]string(nil), defaultCredHelpers...)
	dotDocker := filepath.Join(h.home, ".docker")
	real, err := checkDirOrCreator(dotDocker)
	if err != nil {
		return nil, trustError(codeDockerInsecure, codeDockerInsecure, "docker config directory", err)
	}
	if real != "" {
		dirs = append(dirs, filepath.Join(dotDocker, "cli-plugins"))
		cfg, err := readDockerConfig(filepath.Join(dotDocker, "config.json"))
		if err != nil {
			return nil, err
		}
		for _, d := range cfg.CLIPluginsExtraDirs {
			if !isAbs(d) {
				return nil, codedError{codeDockerInsecure, fmt.Errorf("docker config: cliPluginsExtraDirs entry %q is not an absolute path", d)}
			}
		}
		dirs = append(dirs, cfg.CLIPluginsExtraDirs...)
		if cfg.CredsStore != "" {
			helpers = append(helpers, cfg.CredsStore)
		}
		for _, name := range cfg.CredHelpers {
			helpers = append(helpers, name)
		}
	}
	for _, name := range helpers {
		if err := checkHelper(path, name); err != nil {
			return nil, err
		}
	}
	for _, dir := range dirs {
		if err := checkPluginDir(dir); err != nil {
			return nil, err
		}
	}
	return path, nil
}

func readDockerConfig(path string) (dockerConfig, error) {
	var cfg dockerConfig
	switch err := updatestate.CheckFileTree(path); {
	case errors.Is(err, fs.ErrNotExist):
		return cfg, nil
	case err != nil:
		return cfg, trustError(codeDockerInsecure, codeDockerInsecure, "docker config", err)
	}
	if _, err := updatestate.ReadJSON(path, maxDockerConfig, &cfg); err != nil {
		return cfg, codedError{codeDockerInsecure, fmt.Errorf("docker config: %w", err)}
	}
	return cfg, nil
}

// checkHelper checks every docker-credential-<name> in the PATH
// directories, so whichever one the docker CLI runs is root's own.
func checkHelper(path []string, name string) error {
	if !helperNameRE.MatchString(name) {
		return codedError{codeDockerInsecure, fmt.Errorf("docker config: credential helper %q", name)}
	}
	for _, dir := range path {
		p := filepath.Join(dir, "docker-credential-"+name)
		if _, err := os.Lstat(p); err != nil {
			continue
		}
		if _, err := realBinary(p); err != nil {
			return trustError(codeDockerInsecure, codeDockerInsecure, "credential helper", err)
		}
	}
	return nil
}

// checkPluginDir checks a plugin directory and every docker-* entry in
// it (docker runs each of them), or, if it does not exist, that nobody but
// root could create it (checkDirOrCreator).
func checkPluginDir(dir string) error {
	real, err := checkDirOrCreator(dir)
	if err != nil {
		return trustError(codeDockerInsecure, codeDockerInsecure, "docker plugin directory", err)
	}
	if real == "" {
		return nil
	}
	entries, err := os.ReadDir(real)
	if err != nil {
		return codedError{codeDockerInsecure, fmt.Errorf("docker plugin directory %s: %w", dir, err)}
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "docker-") {
			continue
		}
		if _, err := realBinary(filepath.Join(real, e.Name())); err != nil {
			return trustError(codeDockerInsecure, codeDockerInsecure, "docker plugin", err)
		}
	}
	return nil
}

// checkDirOrCreator checks dir like realDir and returns its real path. If
// dir does not exist, it returns "" after checking the nearest existing
// path above it the same way: whoever can write there could create dir
// and fill it. A symlink whose target is missing is refused.
func checkDirOrCreator(dir string) (string, error) {
	p := dir
	for {
		_, err := os.Lstat(p)
		if err == nil {
			break
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(p)
		if parent == p {
			return "", fmt.Errorf("%s: no existing directory above it", dir)
		}
		p = parent
	}
	real, err := realDir(p)
	if errors.Is(err, fs.ErrNotExist) {
		return "", &updatestate.InsecurePathError{Path: p, Why: "it is a symlink to a path that does not exist"}
	}
	if err != nil {
		return "", err
	}
	if p != dir {
		return "", nil
	}
	return real, nil
}

// realBinary resolves path's symlinks and checks the real file and every
// directory above it (updatestate.CheckFileTree). The caller runs the
// returned path, so a symlink changed later does not matter.
func realBinary(path string) (string, error) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	return real, updatestate.CheckFileTree(real)
}

// realDir is realBinary for a directory.
func realDir(path string) (string, error) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	return real, updatestate.CheckDirTree(real)
}

// parseComposeVersion reads "docker compose version --short" ("2.29.1",
// "v2.29.1", "2.29.1-desktop.1").
func parseComposeVersion(out string) ([3]int, error) {
	m := composeVersionRE.FindStringSubmatch(strings.TrimSpace(out))
	if m == nil {
		return [3]int{}, fmt.Errorf("docker compose version printed %q", strings.TrimSpace(out))
	}
	var v [3]int
	for i := range v {
		v[i], _ = strconv.Atoi(m[i+1])
	}
	return v, nil
}

func versionBelow(v, min [3]int) bool {
	for i := range v {
		if v[i] != min[i] {
			return v[i] < min[i]
		}
	}
	return false
}
