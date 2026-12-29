package update

import (
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Channel is a release channel.
type Channel string

const (
	// ChannelStable carries release tags (versions without pre-release).
	ChannelStable Channel = "stable"
	// ChannelEdge carries every merge to main (v<next>-edge.<height>.g<sha7>).
	ChannelEdge Channel = "edge"
)

// Valid reports whether c is a known channel.
func (c Channel) Valid() bool { return c == ChannelStable || c == ChannelEdge }

// Components named in manifests.
const (
	ComponentAgent = "agent"
	ComponentRelay = "relay"
	ComponentCloud = "cloud"
	// ComponentUpdater is the host updater, zeroaggro-updater (ADR 0010,
	// "The updater updates itself"). It appears only in Manifest.Tools,
	// never in Artifacts or Images: clients that predate Tools reject a
	// whole manifest with an artifact or image component they do not know.
	ComponentUpdater = "updater"
)

// Limits of the feed format (ADR 0009).
const (
	manifestVersion = 1
	maxEnvelopeSize = 256 << 10 // bytes
	maxArtifactSize = 256 << 20 // bytes
	maxTTL          = 45 * 24 * time.Hour
	maxFutureIssue  = time.Hour
	expirySkew      = 10 * time.Minute
)

// Manifest is the signed payload of a feed envelope: one release of one
// channel. Every field a client acts on is under the one signature, so
// parts of different releases cannot be mixed. Unknown JSON fields are
// ignored.
type Manifest struct {
	// ManifestVersion is 1.
	ManifestVersion int `json:"manifest_version"`
	// Channel is the channel this manifest was signed for.
	Channel Channel `json:"channel"`
	// Serial is > 0 and strictly increases per channel.
	Serial uint64 `json:"serial"`
	// IssuedAt and ExpiresAt are UTC; 0 < ExpiresAt-IssuedAt <= 45 days.
	IssuedAt  time.Time `json:"issued_at"`
	ExpiresAt time.Time `json:"expires_at"`
	// Version is the release version (see ParseVersion). Stable versions
	// have no pre-release; edge versions have exactly -edge.<height>.g<sha7>
	// with sha7 the first 7 digits of Commit.
	Version string `json:"version"`
	// Commit is the 40 lowercase hex digit git commit of the release.
	Commit string `json:"commit"`
	// Protocol is the wire protocol range of public/pkg/protocol at Commit.
	Protocol ProtocolCompat `json:"protocol"`
	// MinUpdateFrom, when set, is the oldest version that may auto-update
	// to this release; it is at most Version.
	MinUpdateFrom string `json:"min_update_from,omitempty"`
	// SecurityForced marks a security release.
	SecurityForced bool `json:"security_forced,omitempty"`
	// ReleaseNotesURL, when set, is an https URL.
	ReleaseNotesURL string `json:"release_notes_url,omitempty"`
	// Artifacts are the downloadable binaries, unique per (component, os,
	// arch).
	Artifacts []Artifact `json:"artifacts"`
	// Images are the container images, unique per component.
	Images []Image `json:"images,omitempty"`
	// Tools are host tool binaries (today only ComponentUpdater), with the
	// Artifact field rules and unique per (component, os, arch). They are a
	// field of their own because clients that predate it (ADR 0010, "The
	// updater updates itself") reject a whole manifest whose Artifacts or
	// Images name a component they do not know, but ignore an unknown
	// field. For the same reason a tool component this package does not
	// know is accepted: a consumer looks up only its own (Tool). Empty is
	// omitted, so a manifest without tools keeps its exact bytes.
	Tools []Artifact `json:"tools,omitempty"`
}

// ProtocolCompat is the wire protocol range a release speaks:
// 1 <= MinSupported <= Version.
type ProtocolCompat struct {
	Version      int `json:"version"`
	MinSupported int `json:"min_supported"`
}

// Artifact is one downloadable binary. Size is 1 byte to 256 MiB; SHA256 is
// 64 lowercase hex digits; URL is https.
type Artifact struct {
	Component string `json:"component"`
	OS        string `json:"os"`
	Arch      string `json:"arch"`
	URL       string `json:"url"`
	SHA256    string `json:"sha256"`
	Size      int64  `json:"size"`
}

// Image is one container image. Repository is omitted for the private
// cloud image; Digest is "sha256:" + 64 lowercase hex digits.
type Image struct {
	Component  string   `json:"component"`
	Repository string   `json:"repository,omitempty"`
	Tag        string   `json:"tag"`
	Digest     string   `json:"digest"`
	Platforms  []string `json:"platforms"`
	// RollbackFloor is the newest version, in this channel's signed history
	// up to and including this release, whose release added (or marked) a
	// rollback-unsafe migration for this component (ADR 0010: a migration
	// with the "-- zeroaggro:rollback-unsafe" header line); empty when
	// there is none. Rolling back from this release to version V on the migrated
	// database is safe only if V >= RollbackFloor (RollbackSafeTo). So an
	// updater on version C that installs this release takes the
	// rollback-unsafe path (stop, backup, restore on failure) when
	// C < RollbackFloor, also when it skipped the release that added the
	// migration. When set it is a version of the manifest's channel format
	// that is not newer than Version. The signer derives it from its own
	// git mirror and state; empty is omitted, and clients that predate the
	// field ignore it.
	RollbackFloor string `json:"rollback_floor,omitempty"`
}

// RollbackSafeTo reports whether the database this image migrated can
// still run version v: v >= RollbackFloor, or there is no floor. It is
// meant for an image of a verified manifest; a floor that does not parse
// counts as unsafe.
func (im Image) RollbackSafeTo(v Version) bool {
	if im.RollbackFloor == "" {
		return true
	}
	floor, err := ParseVersion(im.RollbackFloor)
	if err != nil {
		return false
	}
	return v.Compare(floor) >= 0
}

// Expired reports whether m is past its expiry at now: later than
// ExpiresAt plus 10 minutes of clock skew, the rule Verify applies
// (ErrManifestExpired). A consumer that keeps a verified manifest stops
// relying on it once this is true.
func (m Manifest) Expired(now time.Time) bool {
	return now.After(m.ExpiresAt.Add(expirySkew))
}

// Artifact returns the artifact for component on goos/goarch.
func (m Manifest) Artifact(component, goos, goarch string) (Artifact, bool) {
	for _, a := range m.Artifacts {
		if a.Component == component && a.OS == goos && a.Arch == goarch {
			return a, true
		}
	}
	return Artifact{}, false
}

// Tool returns the host tool binary for component on goos/goarch.
func (m Manifest) Tool(component, goos, goarch string) (Artifact, bool) {
	for _, a := range m.Tools {
		if a.Component == component && a.OS == goos && a.Arch == goarch {
			return a, true
		}
	}
	return Artifact{}, false
}

// Image returns the image for component.
func (m Manifest) Image(component string) (Image, bool) {
	for _, im := range m.Images {
		if im.Component == component {
			return im, true
		}
	}
	return Image{}, false
}

// validate checks every time-independent ADR 0009 field rule. Errors match
// ErrInvalidManifest.
func (m Manifest) validate() error {
	if m.ManifestVersion != manifestVersion {
		return manifestErr("manifest_version", "must be %d, got %d", manifestVersion, m.ManifestVersion)
	}
	if !m.Channel.Valid() {
		return manifestErr("channel", "must be stable or edge, got %q", m.Channel)
	}
	if m.Serial == 0 {
		return manifestErr("serial", "must be > 0")
	}
	if err := validateUTC("issued_at", m.IssuedAt); err != nil {
		return err
	}
	if err := validateUTC("expires_at", m.ExpiresAt); err != nil {
		return err
	}
	if ttl := m.ExpiresAt.Sub(m.IssuedAt); ttl <= 0 || ttl > maxTTL {
		return manifestErr("expires_at", "must be after issued_at by at most %s, got %s", maxTTL, ttl)
	}
	if len(m.Commit) != 40 || !isLowerHex(m.Commit) {
		return manifestErr("commit", "must be 40 lowercase hex digits")
	}
	v, err := ParseVersion(m.Version)
	if err != nil {
		return manifestErr("version", "%v", err)
	}
	switch m.Channel {
	case ChannelStable:
		if v.IsPrerelease() {
			return manifestErr("version", "stable version %s must not have a pre-release", m.Version)
		}
	case ChannelEdge:
		sha7, ok := v.edgeCommitPrefix()
		if !ok {
			return manifestErr("version", "edge version %s must end in -edge.<height>.g<sha7>", m.Version)
		}
		if sha7 != m.Commit[:7] {
			return manifestErr("version", "edge version %s does not name commit %s", m.Version, m.Commit)
		}
	}
	if p := m.Protocol; p.MinSupported < 1 || p.MinSupported > p.Version {
		return manifestErr("protocol", "must satisfy 1 <= min_supported <= version, got %d..%d", p.MinSupported, p.Version)
	}
	if m.MinUpdateFrom != "" {
		mu, err := ParseVersion(m.MinUpdateFrom)
		if err != nil {
			return manifestErr("min_update_from", "%v", err)
		}
		if mu.Compare(v) > 0 {
			return manifestErr("min_update_from", "%s is newer than version %s", m.MinUpdateFrom, m.Version)
		}
	}
	if m.ReleaseNotesURL != "" {
		if err := validateHTTPS(m.ReleaseNotesURL); err != nil {
			return manifestErr("release_notes_url", "%v", err)
		}
	}
	type platform struct{ component, os, arch string }
	seenArtifact := map[platform]bool{}
	for i, a := range m.Artifacts {
		if err := a.validate(); err != nil {
			return fmt.Errorf("artifacts[%d]: %w", i, err)
		}
		key := platform{a.Component, a.OS, a.Arch}
		if seenArtifact[key] {
			return manifestErr(fmt.Sprintf("artifacts[%d]", i), "duplicate %s %s/%s", a.Component, a.OS, a.Arch)
		}
		seenArtifact[key] = true
	}
	seenTool := map[platform]bool{}
	for i, a := range m.Tools {
		if err := a.validateTool(); err != nil {
			return fmt.Errorf("tools[%d]: %w", i, err)
		}
		key := platform{a.Component, a.OS, a.Arch}
		if seenTool[key] {
			return manifestErr(fmt.Sprintf("tools[%d]", i), "duplicate %s %s/%s", a.Component, a.OS, a.Arch)
		}
		seenTool[key] = true
	}
	seenImage := map[string]bool{}
	for i, im := range m.Images {
		if err := im.validate(); err != nil {
			return fmt.Errorf("images[%d]: %w", i, err)
		}
		if seenImage[im.Component] {
			return manifestErr(fmt.Sprintf("images[%d]", i), "duplicate component %s", im.Component)
		}
		seenImage[im.Component] = true
		if err := validateRollbackFloor(m.Channel, v, im.RollbackFloor); err != nil {
			return fmt.Errorf("images[%d]: %w", i, err)
		}
	}
	return nil
}

// validateRollbackFloor checks an image's rollback_floor against the
// manifest: a version in the channel's format (stable: no pre-release;
// edge: -edge.<height>.g<sha7>) that is not newer than version.
func validateRollbackFloor(channel Channel, version Version, floor string) error {
	if floor == "" {
		return nil
	}
	f, err := ParseVersion(floor)
	if err != nil {
		return manifestErr("rollback_floor", "%v", err)
	}
	switch channel {
	case ChannelStable:
		if f.IsPrerelease() {
			return manifestErr("rollback_floor", "stable floor %s must not have a pre-release", floor)
		}
	case ChannelEdge:
		if _, ok := f.edgeCommitPrefix(); !ok {
			return manifestErr("rollback_floor", "edge floor %s must end in -edge.<height>.g<sha7>", floor)
		}
	}
	if f.Compare(version) > 0 {
		return manifestErr("rollback_floor", "%s is newer than version %s", floor, version)
	}
	return nil
}

// validate checks the rules of an entry of Manifest.Artifacts. Errors
// match ErrInvalidManifest; a non-https URL also matches ErrInsecureURL.
func (a Artifact) validate() error {
	if a.Component != ComponentAgent && a.Component != ComponentRelay {
		return manifestErr("component", "must be agent or relay, got %q", a.Component)
	}
	return a.validateFile()
}

// validateTool checks the rules of an entry of Manifest.Tools: any
// component word but the ones with a field of their own (agent, relay,
// cloud), so a later tool does not make this package reject the manifest.
func (a Artifact) validateTool() error {
	switch {
	case !isPlatformWord(a.Component):
		return manifestErr("component", "must be 1..32 of [a-z0-9], got %q", a.Component)
	case a.Component == ComponentAgent || a.Component == ComponentRelay || a.Component == ComponentCloud:
		return manifestErr("component", "%s is not a tool (artifacts and images carry it)", a.Component)
	}
	return a.validateFile()
}

// validateDownload checks what Download relies on: an artifact or a tool.
func (a Artifact) validateDownload() error {
	if !isPlatformWord(a.Component) {
		return manifestErr("component", "must be 1..32 of [a-z0-9], got %q", a.Component)
	}
	return a.validateFile()
}

// validateFile checks the rules every downloadable binary shares.
func (a Artifact) validateFile() error {
	if !isPlatformWord(a.OS) {
		return manifestErr("os", "must be 1..32 of [a-z0-9], got %q", a.OS)
	}
	if !isPlatformWord(a.Arch) {
		return manifestErr("arch", "must be 1..32 of [a-z0-9], got %q", a.Arch)
	}
	if err := validateHTTPS(a.URL); err != nil {
		return fmt.Errorf("%w: url: %w", ErrInvalidManifest, err)
	}
	if len(a.SHA256) != 64 || !isLowerHex(a.SHA256) {
		return manifestErr("sha256", "must be 64 lowercase hex digits")
	}
	if a.Size < 1 || a.Size > maxArtifactSize {
		return manifestErr("size", "must be in [1, %d], got %d", maxArtifactSize, a.Size)
	}
	return nil
}

func (im Image) validate() error {
	if im.Component != ComponentRelay && im.Component != ComponentCloud {
		return manifestErr("component", "must be relay or cloud, got %q", im.Component)
	}
	if im.Repository != "" && !isRefText(im.Repository, 255) {
		return manifestErr("repository", "must be 1..255 printable characters without spaces")
	}
	if !isRefText(im.Tag, 128) {
		return manifestErr("tag", "must be 1..128 printable characters without spaces")
	}
	hexPart, ok := strings.CutPrefix(im.Digest, "sha256:")
	if !ok || len(hexPart) != 64 || !isLowerHex(hexPart) {
		return manifestErr("digest", `must be "sha256:" and 64 lowercase hex digits`)
	}
	if len(im.Platforms) == 0 {
		return manifestErr("platforms", "must not be empty")
	}
	for _, p := range im.Platforms {
		if !isRefText(p, 64) || !strings.Contains(p, "/") {
			return manifestErr("platforms", "entries must look like os/arch[/variant], got %q", p)
		}
	}
	return nil
}

func validateUTC(field string, t time.Time) error {
	if t.IsZero() {
		return manifestErr(field, "must be set")
	}
	if _, off := t.Zone(); off != 0 {
		return manifestErr(field, "must be UTC")
	}
	return nil
}

// validateHTTPS reports whether s is an absolute https URL with a host and
// no user info. Errors match ErrInsecureURL.
func validateHTTPS(s string) error {
	u, err := url.Parse(s)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInsecureURL, err)
	}
	if u.Scheme != "https" || u.Host == "" || u.User != nil {
		return fmt.Errorf("%w: %q is not an https URL", ErrInsecureURL, s)
	}
	return nil
}

func isPlatformWord(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// isRefText reports whether s is 1..max printable ASCII characters other
// than space.
func isRefText(s string, max int) bool {
	if s == "" || len(s) > max {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] <= ' ' || s[i] > '~' {
			return false
		}
	}
	return true
}
