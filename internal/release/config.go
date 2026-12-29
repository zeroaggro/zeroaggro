package release

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// ConfigPath is the only place the signer command reads its settings from.
// There is deliberately no flag or environment variable for it: the sudo
// caller controls argv and must not be able to point the signer at its own
// config.
const ConfigPath = "/etc/zeroaggro-signer/config.json"

// maxConfigSize bounds the config file.
const maxConfigSize = 64 << 10

// Config is the signer's settings (config.example.json next to
// cmd/zeroaggro-sign). Every field is required unless noted.
type Config struct {
	// GitURL is the repository to mirror: an https URL, or an absolute
	// local path (tests, or a mirror the operator maintains).
	GitURL string `json:"git_url"`
	// MirrorDir is the signer's own bare mirror (created on first use).
	MirrorDir string `json:"mirror_dir"`
	// StateDir holds <channel>.json (last signed manifest) and the lock.
	StateDir string `json:"state_dir"`
	// KeysDir holds the signing keys: every *.key file (1 to 4) signs.
	KeysDir string `json:"keys_dir"`
	// APIURL is Gitea's API base, e.g. https://git.finalfactory.de/api/v1.
	APIURL string `json:"api_url"`
	// Repo is owner/name on Gitea.
	Repo string `json:"repo"`
	// WebURL is the repository's web URL (release notes links).
	WebURL string `json:"web_url"`
	// FeedBaseURL is where <channel>.json is published (used to adopt the
	// live feed when the state is missing).
	FeedBaseURL string `json:"feed_base_url"`
	// EdgeArtifactURL and StableArtifactURL are https URL templates with
	// the placeholders {version} and {file}.
	EdgeArtifactURL   string `json:"edge_artifact_url"`
	StableArtifactURL string `json:"stable_artifact_url"`
	// Components are the binaries every release must have (agent, relay).
	Components []string `json:"components"`
	// Platforms are os/arch pairs every component is built for.
	Platforms []string `json:"platforms"`
	// Images are the container images every release must have.
	Images []ImageConfig `json:"images"`
	// Tools (optional) are host tool binaries every release must have,
	// signed into the manifest's tools[] (ADR 0010, "The updater updates
	// itself"). Only the updater exists. Without it the manifest has no
	// tools key, byte for byte as before.
	Tools []ToolConfig `json:"tools,omitempty"`
	// Rebuild names the toolchains every binary is rebuilt with.
	Rebuild RebuildConfig `json:"rebuild"`
	// GiteaUser and GiteaTokenFile (optional, both or neither) are a
	// read-only Gitea credential (token scopes read:repository and
	// read:package) for a private repository and private images. It is
	// sent only to the hosts of git_url (git fetch), api_url (status API
	// and artifact URLs on that host) and to an image registry's own token
	// endpoint, and never on a command line.
	GiteaUser      string `json:"gitea_user,omitempty"`
	GiteaTokenFile string `json:"gitea_token_file,omitempty"`
}

// ImageConfig is one image to look up per release, tagged with the
// release version. The cloud image's repository is private and never
// written into the manifest.
type ImageConfig struct {
	// Component is relay or cloud.
	Component string `json:"component"`
	// Repository is registry-host/path, e.g.
	// git.finalfactory.de/finalfactory/zeroaggro-relay.
	Repository string `json:"repository"`
	// Platforms must all be in the image (os/arch[/variant]).
	Platforms []string `json:"platforms"`
}

// ToolConfig is one host tool binary per platform, published next to the
// component artifacts under the same URL template and file name scheme.
type ToolConfig struct {
	// Component is updater.
	Component string `json:"component"`
	// Platforms are os/arch pairs; the updater is Linux only.
	Platforms []string `json:"platforms"`
}

// RebuildConfig is the pinned toolchains of the signer host
// (docs/release-signing.md, "The rebuild toolchains"). They must be the
// versions the release workflows use; a commit that pins others is refused.
type RebuildConfig struct {
	// GoDir is an unpacked official Go archive, GoVersion its version
	// ("go1.27.5").
	GoDir     string `json:"go_dir"`
	GoVersion string `json:"go_version"`
	// NodeDir is an unpacked official Node.js archive, NodeVersion its
	// version ("v22.24.0").
	NodeDir     string `json:"node_dir"`
	NodeVersion string `json:"node_version"`
	// UIUser is the user the dashboard build runs as through sudo. It
	// must not be able to read the keys, so never the signer's own user.
	UIUser string `json:"ui_user"`
}

func (r RebuildConfig) validate() error {
	if r == (RebuildConfig{}) {
		return errors.New(`rebuild is missing: the signer needs the pinned toolchains (docs/release-signing.md, "The rebuild toolchains")`)
	}
	if !isAbs(r.GoDir) {
		return fmt.Errorf("rebuild.go_dir must be an absolute path, got %q", r.GoDir)
	}
	if !goToolVersionRE.MatchString(r.GoVersion) {
		return fmt.Errorf("rebuild.go_version must look like go1.27.5, got %q", r.GoVersion)
	}
	if !isAbs(r.NodeDir) {
		return fmt.Errorf("rebuild.node_dir must be an absolute path, got %q", r.NodeDir)
	}
	if !nodeVersionRE.MatchString(r.NodeVersion) {
		return fmt.Errorf("rebuild.node_version must look like v22.24.0, got %q", r.NodeVersion)
	}
	if !userRE.MatchString(r.UIUser) || r.UIUser == "root" {
		return fmt.Errorf("rebuild.ui_user must be an unprivileged user name, got %q", r.UIUser)
	}
	return nil
}

// LoadConfig reads and validates the strict JSON config at path (unknown
// fields are an error).
func LoadConfig(path string) (Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return Config{}, fmt.Errorf("release: config: %w", err)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxConfigSize+1))
	if err != nil {
		return Config{}, fmt.Errorf("release: config: %w", err)
	}
	if len(raw) > maxConfigSize {
		return Config{}, fmt.Errorf("release: config %s is larger than %d bytes", path, maxConfigSize)
	}
	var c Config
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return Config{}, fmt.Errorf("release: config %s: %w", path, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Config{}, fmt.Errorf("release: config %s: unexpected data after the JSON object", path)
	}
	if err := c.validate(); err != nil {
		return Config{}, fmt.Errorf("release: config %s: %w", path, err)
	}
	return c, nil
}

var (
	repoRE          = regexp.MustCompile(`^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`)
	platformRE      = regexp.MustCompile(`^[a-z0-9]{1,32}/[a-z0-9]{1,32}$`)
	imagePlRE       = regexp.MustCompile(`^[a-z0-9]{1,32}/[a-z0-9]{1,32}(/[a-z0-9]{1,32})?$`)
	goToolVersionRE = regexp.MustCompile(`^go1(\.[0-9]+){1,2}$`)
	nodeVersionRE   = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)
	userRE          = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	// repositoryRE: a registry host (with a dot or a port) and a lowercase
	// path of one or more components.
	repositoryRE = regexp.MustCompile(`^[a-z0-9.-]+(:[0-9]{1,5})?(/[a-z0-9]+([._-][a-z0-9]+)*)+$`)
)

func (c Config) validate() error {
	if err := validateGitURL(c.GitURL); err != nil {
		return err
	}
	for _, d := range []struct{ name, path string }{
		{"mirror_dir", c.MirrorDir}, {"state_dir", c.StateDir}, {"keys_dir", c.KeysDir},
	} {
		if !isAbs(d.path) {
			return fmt.Errorf("%s must be an absolute path, got %q", d.name, d.path)
		}
	}
	for _, u := range []struct{ name, url string }{
		{"api_url", c.APIURL}, {"web_url", c.WebURL}, {"feed_base_url", c.FeedBaseURL},
	} {
		if err := checkHTTPS(u.url); err != nil {
			return fmt.Errorf("%s: %w", u.name, err)
		}
	}
	if !repoRE.MatchString(c.Repo) {
		return fmt.Errorf("repo must be owner/name, got %q", c.Repo)
	}
	for _, t := range []struct{ name, tmpl string }{
		{"edge_artifact_url", c.EdgeArtifactURL}, {"stable_artifact_url", c.StableArtifactURL},
	} {
		if err := validateArtifactURL(t.name, t.tmpl); err != nil {
			return err
		}
	}
	if len(c.Components) == 0 {
		return errors.New("components must not be empty")
	}
	seen := map[string]bool{}
	for _, comp := range c.Components {
		if comp != update.ComponentAgent && comp != update.ComponentRelay {
			return fmt.Errorf("components: %q is not agent or relay", comp)
		}
		if seen[comp] {
			return fmt.Errorf("components: %q appears twice", comp)
		}
		seen[comp] = true
	}
	if err := validatePlatforms("platforms", c.Platforms, platformRE); err != nil {
		return err
	}
	seen = map[string]bool{}
	for i, im := range c.Images {
		if im.Component != update.ComponentRelay && im.Component != update.ComponentCloud {
			return fmt.Errorf("images[%d].component: %q is not relay or cloud", i, im.Component)
		}
		if seen[im.Component] {
			return fmt.Errorf("images[%d]: component %q appears twice", i, im.Component)
		}
		seen[im.Component] = true
		if !repositoryRE.MatchString(im.Repository) || !strings.ContainsAny(strings.SplitN(im.Repository, "/", 2)[0], ".:") {
			return fmt.Errorf("images[%d].repository must be registry-host/path, got %q", i, im.Repository)
		}
		if err := validatePlatforms(fmt.Sprintf("images[%d].platforms", i), im.Platforms, imagePlRE); err != nil {
			return err
		}
	}
	seen = map[string]bool{}
	for i, tc := range c.Tools {
		if tc.Component != update.ComponentUpdater {
			return fmt.Errorf("tools[%d].component: %q is not updater", i, tc.Component)
		}
		if seen[tc.Component] {
			return fmt.Errorf("tools[%d]: component %q appears twice", i, tc.Component)
		}
		seen[tc.Component] = true
		field := fmt.Sprintf("tools[%d].platforms", i)
		if err := validatePlatforms(field, tc.Platforms, platformRE); err != nil {
			return err
		}
		for _, p := range tc.Platforms {
			if !strings.HasPrefix(p, "linux/") {
				return fmt.Errorf("%s: %q is not linux (the updater runs under systemd)", field, p)
			}
		}
	}
	if err := c.Rebuild.validate(); err != nil {
		return err
	}
	if (c.GiteaUser == "") != (c.GiteaTokenFile == "") {
		return errors.New("gitea_user and gitea_token_file must be set together")
	}
	if strings.ContainsAny(c.GiteaUser, ":\r\n") {
		return errors.New("gitea_user must not contain ':' or line breaks")
	}
	if c.GiteaTokenFile != "" && !isAbs(c.GiteaTokenFile) {
		return fmt.Errorf("gitea_token_file must be an absolute path, got %q", c.GiteaTokenFile)
	}
	return nil
}

func validatePlatforms(field string, ps []string, re *regexp.Regexp) error {
	if len(ps) == 0 {
		return fmt.Errorf("%s must not be empty", field)
	}
	seen := map[string]bool{}
	for _, p := range ps {
		if !re.MatchString(p) {
			return fmt.Errorf("%s: %q is not os/arch", field, p)
		}
		if seen[p] {
			return fmt.Errorf("%s: %q appears twice", field, p)
		}
		seen[p] = true
	}
	return nil
}

// isAbs accepts native absolute paths and, so the Linux example config
// validates in tests everywhere, slash-rooted ones.
func isAbs(p string) bool { return filepath.IsAbs(p) || strings.HasPrefix(p, "/") }

func validateGitURL(s string) error {
	if isAbs(s) {
		return nil
	}
	if err := checkHTTPS(s); err != nil {
		return fmt.Errorf("git_url must be an https URL or an absolute path: %w", err)
	}
	return nil
}

// checkHTTPS reports whether s is an absolute https URL with a host, no
// user info, query or fragment.
func checkHTTPS(s string) error {
	u, err := url.Parse(s)
	if err != nil {
		return err
	}
	if u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("%q is not a plain https URL", s)
	}
	return nil
}

// validateArtifactURL checks an artifact URL template; name is the setting
// it came from.
func validateArtifactURL(name, tmpl string) error {
	if !strings.Contains(tmpl, "{version}") || !strings.Contains(tmpl, "{file}") {
		return fmt.Errorf("%s must contain {version} and {file}", name)
	}
	if err := checkHTTPS(expandArtifactURL(tmpl, "v0.0.0", "f")); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

// expandArtifactURL fills an artifact URL template.
func expandArtifactURL(tmpl, version, file string) string {
	return strings.NewReplacer("{version}", url.PathEscape(version), "{file}", url.PathEscape(file)).Replace(tmpl)
}
