package release

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// CI signing: SignCI and RefreshCI run inside a job of the private
// repository's CI, with the key in a file the job wrote from a secret. They
// share the derivations and order rules of Signer, but nothing here is
// reachable from Sign or Refresh, and they keep no state: the live feed is
// the only floor. What the dedicated runner adds (the key out of reach of
// jobs, the rebuild, the "ci / gate" check, image digests) is missing;
// docs/release-signing.md, "CI signing mode".

const (
	// DefaultCIArtifactURL is where the public release files are.
	DefaultCIArtifactURL = ciWebURL + "/releases/download/{version}/{file}"
	// ciWebURL is the public repository (release notes links).
	ciWebURL = "https://github.com/zeroaggro/zeroaggro"

	// ciOriginMain is main as the CI checkout fetched it.
	ciOriginMain = "refs/remotes/origin/main"

	checksumsFile    = "SHA256SUMS"
	maxChecksumsSize = 64 << 10
)

// What every stable release has. config.example.json lists the same for the
// dedicated runner (TestCIReleaseSetMatchesExampleConfig).
var (
	ciComponents = []string{update.ComponentAgent, update.ComponentRelay}
	ciPlatforms  = []string{"linux/amd64", "linux/arm64", "windows/amd64"}
	ciTools      = []ToolConfig{{Component: update.ComponentUpdater, Platforms: []string{"linux/amd64", "linux/arm64"}}}
	// ciDatabases are the components whose migrations a release is checked
	// for (rollbackFloors).
	ciDatabases = []string{update.ComponentRelay, update.ComponentCloud}
)

// ciFeedRetryDelay is the pause before a 404 of the live feed is believed:
// replacing the published file leaves a moment without it.
var ciFeedRetryDelay = 2 * time.Second

// ciTrustedKeys are the keys compiled into this binary.
var ciTrustedKeys = update.TrustedKeys

// DefaultLiveFeedURL is the public address of a channel's envelope.
func DefaultLiveFeedURL(c update.Channel) string {
	return update.DefaultFeedBaseURL + "/" + string(c) + ".json"
}

// CISignRequest is what SignCI signs. Every field is required.
type CISignRequest struct {
	// Tag is the stable release, v<major>.<minor>.<patch>.
	Tag string
	// ArtifactsDir holds the release files and their SHA256SUMS.
	ArtifactsDir string
	// ArtifactURL is the https template ({version}, {file}) clients
	// download from.
	ArtifactURL string
	// LiveFeedURL is the published stable envelope.
	LiveFeedURL string
	// KeyFile is a private key written by GenerateKeyFile, mode 0400 or
	// 0600.
	KeyFile string
	// RepoDir is a full clone with main and the annotated tag.
	RepoDir string
}

// Validate checks the request's shape.
func (r CISignRequest) Validate() error {
	if err := (Request{Channel: update.ChannelStable, Tag: r.Tag}).Validate(); err != nil {
		return err
	}
	for _, p := range []struct{ name, path string }{
		{"artifacts dir", r.ArtifactsDir}, {"key file", r.KeyFile}, {"repo dir", r.RepoDir},
	} {
		if p.path == "" {
			return fmt.Errorf("release: %s is missing", p.name)
		}
	}
	if err := validateArtifactURL("artifact URL template", r.ArtifactURL); err != nil {
		return fmt.Errorf("release: %w", err)
	}
	return validateLiveFeedURL(r.LiveFeedURL)
}

// CIRefreshRequest is what RefreshCI re-signs. Every field is required.
type CIRefreshRequest struct {
	Channel update.Channel
	// LiveFeedURL is the channel's published envelope.
	LiveFeedURL string
	// KeyFile is as in CISignRequest.
	KeyFile string
}

// Validate checks the request's shape.
func (r CIRefreshRequest) Validate() error {
	if err := validChannel(r.Channel); err != nil {
		return err
	}
	if r.KeyFile == "" {
		return errors.New("release: key file is missing")
	}
	return validateLiveFeedURL(r.LiveFeedURL)
}

func validateLiveFeedURL(s string) error {
	if err := checkHTTPS(s); err != nil {
		return fmt.Errorf("release: live feed URL: %w", err)
	}
	return nil
}

// SignCI signs the stable release req.Tag from the files in
// req.ArtifactsDir and returns the feed envelope. The live feed, verified
// with the signing key or the keys compiled into this binary, is the floor:
// an older version is ErrSuperseded, and serials, commits and versions only
// go forward. Only a live feed that answers 404 counts as none; any other
// failure to read or verify it refuses.
//
// The manifest has no images: the job has no digest to vouch for. So the
// rollback floors have nowhere to go, and deriving them only applies the
// signer's refusals (a misspelt header, a moved migrations directory).
func SignCI(ctx context.Context, req CISignRequest, opts Options) ([]byte, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	priv, pub, err := readCIKey(req.KeyFile)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeoutCause(ctx, runTimeout, errRunTimeout)
	defer cancel()
	s := newCISigner(opts)
	prev, err := s.ciFloor(ctx, req.LiveFeedURL, update.ChannelStable, s.ciFloorKeys(pub))
	if err != nil {
		return nil, err
	}

	s.mirror = gitRepo{dir: req.RepoDir}
	// A CI checkout has main only as origin's; a local main may be behind
	// or ahead of it.
	switch ok, err := s.mirror.hasCommit(ctx, ciOriginMain); {
	case err != nil:
		return nil, err
	case ok:
		s.mirror.main = ciOriginMain
	}
	rel, err := s.resolve(ctx, Request{Channel: update.ChannelStable, Tag: req.Tag})
	if err != nil {
		return nil, err
	}
	if err := checkOrder(prev, rel); err != nil {
		return nil, err
	}
	if err := s.checkDescends(ctx, prev, rel); err != nil {
		return nil, err
	}
	s.log.Info("release", "channel", update.ChannelStable, "version", rel.version, "commit", rel.commit)
	srcs, err := s.mirror.protocolSources(ctx, rel.commit)
	if err != nil {
		return nil, err
	}
	proto, err := protocolConsts(srcs)
	if err != nil {
		return nil, err
	}
	var prevManifest *update.Manifest
	if prev != nil {
		prevManifest = &prev.Manifest
	}
	floors, err := rollbackFloors(ctx, s.mirror, prevManifest, rel.version, rel.commit, ciDatabases)
	if err != nil {
		return nil, err
	}
	s.log.Info("no images in the manifest, so no rollback_floor either", "relay_floor", floors[update.ComponentRelay], "cloud_floor", floors[update.ComponentCloud])

	files, err := checkedFiles(req.ArtifactsDir)
	if err != nil {
		return nil, err
	}
	pick := func(comp string, platforms []string) ([]update.Artifact, error) {
		var out []update.Artifact
		for _, p := range platforms {
			goos, goarch, _ := strings.Cut(p, "/")
			name := ArtifactFileName(comp, rel.version, goos, goarch)
			f, ok := files[name]
			if !ok {
				return nil, fmt.Errorf("release: artifact missing: %s does not list %s", checksumsFile, name)
			}
			s.log.Info("file", "name", name, "sha256", f.sha256, "size", f.size)
			out = append(out, update.Artifact{Component: comp, OS: goos, Arch: goarch,
				URL: expandArtifactURL(req.ArtifactURL, rel.version, name), SHA256: f.sha256, Size: f.size})
		}
		return out, nil
	}
	var artifacts, tools []update.Artifact
	for _, comp := range ciComponents {
		as, err := pick(comp, ciPlatforms)
		if err != nil {
			return nil, err
		}
		artifacts = append(artifacts, as...)
	}
	for _, tc := range ciTools {
		as, err := pick(tc.Component, tc.Platforms)
		if err != nil {
			return nil, err
		}
		tools = append(tools, as...)
	}
	return s.ciSeal(update.Manifest{
		ManifestVersion: 1,
		Channel:         update.ChannelStable,
		Version:         rel.version,
		Commit:          rel.commit,
		Protocol:        proto,
		MinUpdateFrom:   rel.trailers.minUpdateFrom,
		SecurityForced:  rel.trailers.securityForced,
		ReleaseNotesURL: rel.notesURL,
		Artifacts:       artifacts,
		Tools:           tools,
	}, prev, priv, pub)
}

// RefreshCI re-signs the live manifest with a new serial, issued_at and
// expires_at; nothing else changes. The live feed is verified as in SignCI,
// so after a change of the signing key it re-signs the feed of the old one.
// Without a live feed (404) it fails with ErrNothingToRefresh.
func RefreshCI(ctx context.Context, req CIRefreshRequest, opts Options) ([]byte, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	priv, pub, err := readCIKey(req.KeyFile)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeoutCause(ctx, runTimeout, errRunTimeout)
	defer cancel()
	s := newCISigner(opts)
	prev, err := s.ciFloor(ctx, req.LiveFeedURL, req.Channel, s.ciFloorKeys(pub))
	if err != nil {
		return nil, err
	}
	if prev == nil {
		return nil, fmt.Errorf("%w: no %s manifest signed yet", ErrNothingToRefresh, req.Channel)
	}
	return s.ciSeal(prev.Manifest, prev, priv, pub)
}

// newCISigner is a Signer without config, keys directory, state or
// rebuilder: only what the shared derivations use.
func newCISigner(opts Options) *Signer {
	s := &Signer{cfg: Config{WebURL: ciWebURL}, http: secureClient(opts.HTTPClient), now: opts.Now, log: opts.Log}
	if s.now == nil {
		s.now = time.Now
	}
	if s.log == nil {
		s.log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return s
}

// ciFloorKeys are the keys the live feed may be signed with: the signing
// key and the keys compiled into this binary.
func (s *Signer) ciFloorKeys(pub update.PublicKey) []update.PublicKey {
	keys := []update.PublicKey{pub}
	inBuild := false
	for _, k := range ciTrustedKeys() {
		if k.ID == pub.ID {
			inBuild = true
			continue
		}
		keys = append(keys, k)
	}
	if !inBuild {
		s.log.Warn("the signing key is not one this build trusts: clients built from this commit refuse the feed", "key_id", pub.ID)
	}
	return keys
}

// ciFloor returns the live feed at url, or nil when it answers 404 twice.
func (s *Signer) ciFloor(ctx context.Context, url string, c update.Channel, pubs []update.PublicKey) (*channelState, error) {
	for attempt := 1; ; attempt++ {
		live, err := s.feedAt(ctx, url, c, pubs)
		switch {
		case err != nil:
			return nil, fmt.Errorf("release: %w", err)
		case live != nil:
			s.log.Info("live feed", "channel", c, "serial", live.Manifest.Serial, "version", live.Manifest.Version)
			return live, nil
		case attempt == 2:
			s.log.Info("no live feed yet", "channel", c, "url", url)
			return nil, nil
		}
		select {
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		case <-time.After(ciFeedRetryDelay):
		}
	}
}

// ciSeal signs m and logs the result.
func (s *Signer) ciSeal(m update.Manifest, prev *channelState, priv ed25519.PrivateKey, pub update.PublicKey) ([]byte, error) {
	env, st, err := s.seal(m, prev, []ed25519.PrivateKey{priv}, []update.PublicKey{pub})
	if err != nil {
		return nil, err
	}
	s.log.Info("signed", "channel", m.Channel, "serial", st.Manifest.Serial, "version", m.Version, "key_id", pub.ID)
	return env, nil
}

// readCIKey reads the key file of a CI job. On unix its mode must be 0400
// or 0600.
func readCIKey(path string) (ed25519.PrivateKey, update.PublicKey, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, update.PublicKey{}, fmt.Errorf("release: key: %w", err)
	}
	if perm := fi.Mode().Perm(); runtime.GOOS != "windows" && perm != 0o400 && perm != 0o600 {
		return nil, update.PublicKey{}, fmt.Errorf("release: key %s has mode %04o; it must be 0400 or 0600", path, perm)
	}
	priv, err := ReadKeyFile(path)
	if err != nil {
		return nil, update.PublicKey{}, err
	}
	return priv, PublicKeyOf(priv), nil
}

// checkedFile is a release file whose bytes match SHA256SUMS.
type checkedFile struct {
	sha256 string
	size   int64
}

// checksumLineRE is a line of sha256sum: the hash, a space, a space or
// "*", and a plain file name.
var checksumLineRE = regexp.MustCompile(`^([0-9a-f]{64}) [ *]([A-Za-z0-9][A-Za-z0-9._-]*)$`)

// checkedFiles hashes every file that dir/SHA256SUMS lists and returns them
// by name. One that is missing or differs refuses all of them.
func checkedFiles(dir string) (map[string]checkedFile, error) {
	f, err := os.Open(filepath.Join(dir, checksumsFile))
	if err != nil {
		return nil, fmt.Errorf("release: checksums: %w", err)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxChecksumsSize+1))
	if err != nil {
		return nil, fmt.Errorf("release: checksums: %w", err)
	}
	if len(raw) > maxChecksumsSize {
		return nil, fmt.Errorf("release: %s is larger than %d bytes", checksumsFile, maxChecksumsSize)
	}
	out := map[string]checkedFile{}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		m := checksumLineRE.FindStringSubmatch(sc.Text())
		if m == nil {
			return nil, fmt.Errorf("release: %s: malformed line %q", checksumsFile, sc.Text())
		}
		want, name := m[1], m[2]
		if _, dup := out[name]; dup {
			return nil, fmt.Errorf("release: %s lists %s twice", checksumsFile, name)
		}
		got, err := hashFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		if got.sha256 != want {
			return nil, fmt.Errorf("release: %s has SHA-256 %s, but %s says %s", name, got.sha256, checksumsFile, want)
		}
		out[name] = got
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("release: checksums: %w", err)
	}
	return out, nil
}

// hashFile returns the SHA-256 and size of a regular file of 1 byte to
// maxArtifactSize.
func hashFile(path string) (checkedFile, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return checkedFile{}, fmt.Errorf("release: artifact missing: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return checkedFile{}, fmt.Errorf("release: artifact %s is not a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return checkedFile{}, fmt.Errorf("release: artifact: %w", err)
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, maxArtifactSize+1))
	switch {
	case err != nil:
		return checkedFile{}, fmt.Errorf("release: artifact %s: %w", path, err)
	case n == 0:
		return checkedFile{}, fmt.Errorf("release: artifact %s is empty", path)
	case n > maxArtifactSize:
		return checkedFile{}, fmt.Errorf("release: artifact %s is larger than %d bytes", path, maxArtifactSize)
	}
	return checkedFile{sha256: hex.EncodeToString(h.Sum(nil)), size: n}, nil
}
