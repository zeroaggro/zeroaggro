package hostupdate

import (
	"fmt"
	"regexp"
	"strings"
)

// maxRepositoryLen bounds a repository name (Docker's own limit).
const maxRepositoryLen = 255

var (
	// repositoryRE is Docker's reference name grammar with a mandatory
	// registry host: <host>[:<port>]/<path>[/<path>...]. The host must
	// contain a dot or a port, or be "localhost", so Docker never fills in
	// a default registry. Paths are lowercase.
	repositoryRE = regexp.MustCompile(`^` + hostPart + `(/` + pathPart + `)+$`)
	digestRE     = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

const (
	hostLabel = `[a-zA-Z0-9](?:[a-zA-Z0-9-]*[a-zA-Z0-9])?`
	hostPart  = `(?:` + hostLabel + `(?:\.` + hostLabel + `)+(?::[0-9]{1,5})?|` + hostLabel + `:[0-9]{1,5}|localhost)`
	pathPart  = `[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*`
)

// ValidateRepository reports whether s is an image repository the updater
// accepts: a registry host, then lowercase path components, no tag and no
// digest (e.g. "git.example.com/acme/zeroaggro-cloud").
func ValidateRepository(s string) error {
	if len(s) > maxRepositoryLen || !repositoryRE.MatchString(s) {
		return fmt.Errorf("repository %q must be <registry host>/<path> (lowercase, no tag or digest), at most %d bytes", s, maxRepositoryLen)
	}
	return nil
}

// ValidateDigest reports whether s is "sha256:" and 64 lowercase hex digits.
func ValidateDigest(s string) error {
	if !digestRE.MatchString(s) {
		return fmt.Errorf("digest %q must be sha256: and 64 lowercase hex digits", s)
	}
	return nil
}

// ImageRef is "<repository>@sha256:<hex>", the only kind of image
// reference the updater pulls or installs: content-addressed, so neither
// the registry nor a mirror can swap the bytes the signed manifest names
// (ADR 0010). The zero ImageRef is not valid; build one with NewImageRef.
type ImageRef struct {
	repository, digest string
}

// NewImageRef validates repository and digest and joins them.
func NewImageRef(repository, digest string) (ImageRef, error) {
	if err := ValidateRepository(repository); err != nil {
		return ImageRef{}, err
	}
	if err := ValidateDigest(digest); err != nil {
		return ImageRef{}, err
	}
	return ImageRef{repository: repository, digest: digest}, nil
}

// Repository and Digest return the parts of r.
func (r ImageRef) Repository() string { return r.repository }
func (r ImageRef) Digest() string     { return r.digest }

// IsZero reports whether r is the zero ImageRef.
func (r ImageRef) IsZero() bool { return r.digest == "" }

// String returns "<repository>@<digest>".
func (r ImageRef) String() string { return r.repository + "@" + r.digest }

// digestOf returns the digest of repository in repoDigests (an image's
// RepoDigests, "<repository>@sha256:..."), the lowest one when there are
// several, or "" when none is valid.
func digestOf(repository string, repoDigests []string) string {
	best := ""
	for _, rd := range repoDigests {
		repo, d, ok := strings.Cut(rd, "@")
		if !ok || repo != repository || ValidateDigest(d) != nil {
			continue
		}
		if best == "" || d < best {
			best = d
		}
	}
	return best
}

// hasDigest reports whether repoDigests holds repository@digest.
func hasDigest(repository, digest string, repoDigests []string) bool {
	for _, rd := range repoDigests {
		if rd == repository+"@"+digest {
			return true
		}
	}
	return false
}
