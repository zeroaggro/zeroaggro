package release

import (
	"context"
	"crypto/ed25519"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// manifestTTL is how long a signed manifest is valid; feed-refresh
// re-signs weekly (ADR 0009).
const manifestTTL = 30 * 24 * time.Hour

// runTimeout bounds one Sign or Refresh, lock wait included, so a hung
// git or HTTP call (or a run orphaned by a killed job) cannot hold the
// lock past it. It stays below the sign jobs' timeout-minutes (20).
const runTimeout = 18 * time.Minute

// errRunTimeout is the cause when runTimeout ends a run.
var errRunTimeout = fmt.Errorf("release: the run took longer than %s", runTimeout)

// Options are the Signer's dependencies.
type Options struct {
	// HTTPClient is used for every request; nil means a client with
	// connect, TLS and header timeouts. Redirects are limited to https
	// either way.
	HTTPClient *http.Client
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// Log receives progress; nil discards it.
	Log *slog.Logger
	// Rebuilder rebuilds the published binaries; nil means the toolchains
	// of Config.Rebuild.
	Rebuilder Rebuilder
}

// Signer signs release manifests (see the package doc).
type Signer struct {
	cfg       Config
	http      *http.Client
	now       func() time.Time
	log       *slog.Logger
	mirror    gitRepo
	rebuilder Rebuilder
}

// New validates cfg and returns a Signer.
func New(cfg Config, opts Options) (*Signer, error) {
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("release: config: %w", err)
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	log := opts.Log
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	rebuilder := opts.Rebuilder
	if rebuilder == nil {
		rebuilder = newToolchains(cfg.Rebuild, cfg.StateDir)
	}
	return &Signer{
		cfg:       cfg,
		http:      secureClient(opts.HTTPClient),
		now:       now,
		log:       log,
		mirror:    gitRepo{dir: filepath.Clean(cfg.MirrorDir)},
		rebuilder: rebuilder,
	}, nil
}

// release is everything the signer derived about the requested release.
type release struct {
	commit   string
	version  string
	trailers trailers
	notesURL string
}

// Sign signs the release named by req and returns the feed envelope. It
// fails with ErrSuperseded when the channel already has a newer version,
// and with an error (nothing signed, state unchanged) whenever a check
// fails.
func (s *Signer) Sign(ctx context.Context, req Request) ([]byte, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	privs, pubs, err := loadKeys(s.cfg.KeysDir)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeoutCause(ctx, runTimeout, errRunTimeout)
	defer cancel()
	unlock, err := lockFile(ctx, filepath.Join(s.cfg.StateDir, "signer.lock"))
	if err != nil {
		return nil, err
	}
	defer unlock()

	prev, err := s.loadOrAdopt(ctx, req.Channel, pubs)
	if err != nil {
		return nil, err
	}
	s.log.Info("updating the mirror", "dir", s.mirror.dir)
	var gitAuth string
	if strings.HasPrefix(s.cfg.GitURL, "https://") {
		if gitAuth, err = s.basicAuth(); err != nil {
			return nil, err
		}
	}
	if err := s.mirror.updateMirror(ctx, s.cfg.GitURL, gitAuth); err != nil {
		return nil, err
	}
	rel, err := s.resolve(ctx, req)
	if err != nil {
		return nil, err
	}
	if err := checkOrder(prev, rel); err != nil {
		return nil, err
	}
	if err := s.checkDescends(ctx, prev, rel); err != nil {
		return nil, err
	}
	s.log.Info("release", "channel", req.Channel, "version", rel.version, "commit", rel.commit)
	if err := s.checkCI(ctx, rel.commit); err != nil {
		return nil, err
	}
	if err := s.checkPins(ctx, req.Channel, rel.commit); err != nil {
		return nil, err
	}
	srcs, err := s.mirror.protocolSources(ctx, rel.commit)
	if err != nil {
		return nil, err
	}
	proto, err := protocolConsts(srcs)
	if err != nil {
		return nil, err
	}
	artifacts, err := s.artifacts(ctx, req.Channel, rel.version)
	if err != nil {
		return nil, err
	}
	tools, err := s.tools(ctx, req.Channel, rel.version)
	if err != nil {
		return nil, err
	}
	var prevManifest *update.Manifest
	if prev != nil {
		prevManifest = &prev.Manifest
	}
	comps := make([]string, 0, len(s.cfg.Images))
	for _, im := range s.cfg.Images {
		comps = append(comps, im.Component)
	}
	floors, err := rollbackFloors(ctx, s.mirror, prevManifest, rel.version, rel.commit, comps)
	if err != nil {
		return nil, err
	}
	images := make([]update.Image, 0, len(s.cfg.Images))
	for _, im := range s.cfg.Images {
		img, err := s.lookupImage(ctx, im, rel.version)
		if err != nil {
			return nil, err
		}
		img.RollbackFloor = floors[img.Component]
		s.log.Info("image", "component", img.Component, "digest", img.Digest, "platforms", strings.Join(img.Platforms, ","),
			"rollback_floor", img.RollbackFloor)
		images = append(images, img)
	}
	// Last, because it takes minutes: everything cheaper has passed.
	if err := s.verifyRebuild(ctx, rel, slices.Concat(artifacts, tools)); err != nil {
		return nil, err
	}
	m := update.Manifest{
		ManifestVersion: 1,
		Channel:         req.Channel,
		Version:         rel.version,
		Commit:          rel.commit,
		Protocol:        proto,
		MinUpdateFrom:   rel.trailers.minUpdateFrom,
		SecurityForced:  rel.trailers.securityForced,
		ReleaseNotesURL: rel.notesURL,
		Artifacts:       artifacts,
		Images:          images,
		Tools:           tools,
	}
	return s.signAndStore(m, prev, privs, pubs)
}

// Refresh re-signs the channel's last manifest with a new serial,
// issued_at and expires_at; nothing else changes. Without a signed
// manifest (state or live feed) it fails with ErrNothingToRefresh.
func (s *Signer) Refresh(ctx context.Context, channel update.Channel) ([]byte, error) {
	if err := validChannel(channel); err != nil {
		return nil, err
	}
	privs, pubs, err := loadKeys(s.cfg.KeysDir)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeoutCause(ctx, runTimeout, errRunTimeout)
	defer cancel()
	unlock, err := lockFile(ctx, filepath.Join(s.cfg.StateDir, "signer.lock"))
	if err != nil {
		return nil, err
	}
	defer unlock()
	prev, err := s.loadOrAdopt(ctx, channel, pubs)
	if err != nil {
		return nil, err
	}
	if prev == nil {
		return nil, fmt.Errorf("%w: no %s manifest signed yet", ErrNothingToRefresh, channel)
	}
	s.log.Info("refresh", "channel", channel, "version", prev.Manifest.Version, "commit", prev.Manifest.Commit)
	return s.signAndStore(prev.Manifest, prev, privs, pubs)
}

// resolve checks the request against the mirror and derives commit,
// version, trailers and release notes link.
func (s *Signer) resolve(ctx context.Context, req Request) (release, error) {
	web := strings.TrimRight(s.cfg.WebURL, "/")
	var rel release
	var msg string
	switch req.Channel {
	case update.ChannelStable:
		commit, tagMsg, err := s.mirror.annotatedTag(ctx, req.Tag)
		if err != nil {
			return release{}, err
		}
		if err := s.mirror.onMain(ctx, commit); err != nil {
			return release{}, fmt.Errorf("release: tag %s: %w", req.Tag, err)
		}
		rel = release{commit: commit, version: req.Tag, notesURL: web + "/releases/tag/" + req.Tag}
		msg = tagMsg
	default:
		if err := s.mirror.onMain(ctx, req.Commit); err != nil {
			return release{}, err
		}
		v, err := edgeVersion(ctx, s.mirror, req.Commit)
		if err != nil {
			return release{}, err
		}
		cm, err := s.mirror.commitMessage(ctx, req.Commit)
		if err != nil {
			return release{}, err
		}
		rel = release{commit: req.Commit, version: v, notesURL: web + "/commit/" + req.Commit}
		msg = cm
	}
	t, err := parseTrailers(msg)
	if err != nil {
		return release{}, err
	}
	rel.trailers = t
	return rel, nil
}

// checkOrder enforces the channel's version order against the last
// signed manifest: older → ErrSuperseded, the same version again only for
// the same commit (a re-run).
func checkOrder(prev *channelState, rel release) error {
	if prev == nil {
		return nil
	}
	v, err := update.ParseVersion(rel.version)
	if err != nil {
		return err
	}
	last, err := update.ParseVersion(prev.Manifest.Version)
	if err != nil {
		return err
	}
	switch c := v.Compare(last); {
	case c < 0:
		return fmt.Errorf("%w: %s < last signed %s", ErrSuperseded, rel.version, prev.Manifest.Version)
	case c == 0 && rel.commit != prev.Manifest.Commit:
		return fmt.Errorf("release: %s was already signed for commit %s, refusing commit %s", rel.version, prev.Manifest.Commit, rel.commit)
	}
	return nil
}

// checkDescends refuses a release whose commit does not descend from the
// channel's last signed commit. A version alone does not order commits:
// an edge version counts from the newest stable tag the commit reaches,
// so an older commit of main can get a higher version once a stable tag
// lands on it, and a stable tag can name an older commit. Either would
// roll clients back to older code. (An older version was already
// superseded by checkOrder.)
func (s *Signer) checkDescends(ctx context.Context, prev *channelState, rel release) error {
	if prev == nil || rel.commit == prev.Manifest.Commit {
		return nil
	}
	last := prev.Manifest.Commit
	ok, err := s.mirror.hasCommit(ctx, last)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("release: the last signed %s commit %s is not in the mirror (was main rewritten?); "+
			"refusing until an operator checks it (docs/release-signing.md, \"Exit codes and refusals\")", prev.Manifest.Channel, last)
	}
	ok, err = s.mirror.isAncestor(ctx, last, rel.commit)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("release: %s (commit %s) does not descend from the last signed %s %s (commit %s); refusing a rollback to older code",
			rel.version, rel.commit, prev.Manifest.Channel, prev.Manifest.Version, last)
	}
	return nil
}

// artifacts downloads and hashes every component × platform artifact.
func (s *Signer) artifacts(ctx context.Context, channel update.Channel, version string) ([]update.Artifact, error) {
	var out []update.Artifact
	for _, comp := range s.cfg.Components {
		as, err := s.hashAll(ctx, "artifact", channel, version, comp, s.cfg.Platforms)
		if err != nil {
			return nil, err
		}
		out = append(out, as...)
	}
	return out, nil
}

// tools downloads and hashes every tool × platform binary. Without tools
// in the config it returns nil, which the manifest omits.
func (s *Signer) tools(ctx context.Context, channel update.Channel, version string) ([]update.Artifact, error) {
	var out []update.Artifact
	for _, tc := range s.cfg.Tools {
		as, err := s.hashAll(ctx, "tool", channel, version, tc.Component, tc.Platforms)
		if err != nil {
			return nil, err
		}
		out = append(out, as...)
	}
	return out, nil
}

// hashAll downloads and hashes comp's binary for every platform from the
// channel's artifact URL template.
func (s *Signer) hashAll(ctx context.Context, kind string, channel update.Channel, version, comp string, platforms []string) ([]update.Artifact, error) {
	tmpl := s.cfg.EdgeArtifactURL
	if channel == update.ChannelStable {
		tmpl = s.cfg.StableArtifactURL
	}
	out := make([]update.Artifact, 0, len(platforms))
	for _, p := range platforms {
		goos, goarch, _ := strings.Cut(p, "/")
		file := ArtifactFileName(comp, version, goos, goarch)
		url := expandArtifactURL(tmpl, version, file)
		sum, size, err := s.hashArtifact(ctx, url)
		if err != nil {
			return nil, err
		}
		s.log.Info(kind, "file", file, "sha256", sum, "size", size)
		out = append(out, update.Artifact{Component: comp, OS: goos, Arch: goarch, URL: url, SHA256: sum, Size: size})
	}
	return out, nil
}

// ArtifactFileName is the published file name of a release binary:
// zeroaggro-<component>_<version>_<os>_<arch>[.exe].
func ArtifactFileName(component, version, goos, goarch string) string {
	name := "zeroaggro-" + component + "_" + version + "_" + goos + "_" + goarch
	if goos == "windows" {
		name += ".exe"
	}
	return name
}

// signAndStore stamps m with the next serial and a fresh validity window,
// signs it with every key, verifies the envelope like a client holding
// prev would, and stores it as the channel's new state.
func (s *Signer) signAndStore(m update.Manifest, prev *channelState, privs []ed25519.PrivateKey, pubs []update.PublicKey) ([]byte, error) {
	env, st, err := s.seal(m, prev, privs, pubs)
	if err != nil {
		return nil, err
	}
	if err := s.saveState(m.Channel, st); err != nil {
		return nil, err
	}
	s.log.Info("signed", "channel", m.Channel, "serial", st.Manifest.Serial, "version", m.Version, "keys", len(privs))
	return env, nil
}

// seal is signAndStore without the storing: it returns the envelope and the
// channel state that follows from it.
func (s *Signer) seal(m update.Manifest, prev *channelState, privs []ed25519.PrivateKey, pubs []update.PublicKey) ([]byte, channelState, error) {
	now := s.now().UTC().Truncate(time.Second)
	serial := uint64(now.Unix())
	var prevVerify update.State
	if prev != nil {
		prevVerify = prev.Verify
		if now.Before(prev.Manifest.IssuedAt) {
			return nil, channelState{}, fmt.Errorf("release: the signer's clock (%s) is behind the last signed manifest (%s)",
				now.Format(time.RFC3339), prev.Manifest.IssuedAt.Format(time.RFC3339))
		}
		if serial <= prev.Manifest.Serial {
			serial = prev.Manifest.Serial + 1
		}
	}
	m.Serial = serial
	m.IssuedAt = now
	m.ExpiresAt = now.Add(manifestTTL)
	env, err := update.Sign(m, privs...)
	if err != nil {
		return nil, channelState{}, err
	}
	signed, vs, err := update.Verify(env, m.Channel, pubs, prevVerify, now)
	if err != nil {
		return nil, channelState{}, fmt.Errorf("release: self-verification failed: %w", err)
	}
	return env, channelState{Manifest: signed, Verify: vs}, nil
}
