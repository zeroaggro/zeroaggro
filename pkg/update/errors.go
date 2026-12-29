package update

import (
	"errors"
	"fmt"
)

// Sentinel errors. Every error this package returns for one of these
// conditions matches the sentinel with errors.Is and carries the detail
// (field, URL, numbers) in its message.
var (
	// ErrInvalidEnvelope: the feed document is not a well-formed version 1
	// envelope (JSON shape, schema_version, base64, key ID or signature
	// format, 1 to 4 signatures, trailing data).
	ErrInvalidEnvelope = errors.New("update: invalid envelope")
	// ErrInvalidSignature: no signature in the envelope is a valid signature
	// by a trusted key. Also returned when no key is trusted at all.
	ErrInvalidSignature = errors.New("update: no valid signature by a trusted key")
	// ErrInvalidManifest: the signed payload is not a valid manifest
	// (ADR 0009 field rules: also object keys must be unique lowercase
	// [a-z0-9_]), or its issued_at is more than 1 h ahead of the local clock
	// (the message then says to check the clock).
	ErrInvalidManifest = errors.New("update: invalid manifest")
	// ErrChannelMismatch: the manifest is for another channel than the one
	// asked for (e.g. edge served as stable).
	ErrChannelMismatch = errors.New("update: manifest is for another channel")
	// ErrManifestExpired: the manifest's expires_at (plus 10 min of clock
	// skew) has passed.
	ErrManifestExpired = errors.New("update: manifest expired")
	// ErrReplay: the manifest is older than the last accepted one (lower
	// serial or issued_at), reuses its serial with a different payload, or
	// names the last accepted version with another commit.
	ErrReplay = errors.New("update: replayed or equivocating manifest")
	// ErrDowngrade: the manifest names an older version than the last
	// accepted one.
	ErrDowngrade = errors.New("update: manifest version is older than the last accepted one")
	// ErrInvalidVersion: a version string is not a valid ZeroAggro version
	// (v-prefixed SemVer 2.0.0 without build metadata).
	ErrInvalidVersion = errors.New("update: invalid version")
	// ErrTooLarge: a feed document or artifact is larger than allowed.
	ErrTooLarge = errors.New("update: response too large")
	// ErrSizeMismatch: a downloaded artifact is shorter than its signed
	// size, or the server announced another length.
	ErrSizeMismatch = errors.New("update: artifact size mismatch")
	// ErrHashMismatch: a downloaded artifact's SHA-256 differs from the
	// signed one.
	ErrHashMismatch = errors.New("update: artifact hash mismatch")
	// ErrInsecureURL: a feed, artifact or redirect URL is not https, or a
	// request was redirected more than 5 times.
	ErrInsecureURL = errors.New("update: insecure or disallowed URL")
	// ErrDownloadTimeout: an artifact download stalled (no byte for a
	// minute) or ran past its overall deadline.
	ErrDownloadTimeout = errors.New("update: download timed out")
	// ErrInvalidState: the State passed in is corrupt (e.g. LastVersion is
	// not a version). Every check fails until the caller resets it to the
	// zero State, which only weakens replay protection for one check.
	ErrInvalidState = errors.New("update: invalid saved state")
)

// HTTPError is returned by Client.Check when the feed answers with a status
// other than 200 (after the one retry for 404 and 5xx). It matches none of
// the sentinel errors.
type HTTPError struct {
	Status int
	URL    string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("update: GET %s: HTTP %d", e.URL, e.Status)
}

// manifestErr builds an ErrInvalidManifest error for a field.
func manifestErr(field, format string, args ...any) error {
	return fmt.Errorf("%w: %s: %s", ErrInvalidManifest, field, fmt.Sprintf(format, args...))
}
