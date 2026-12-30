// Package update verifies ZeroAggro's signed release feed and downloads
// release artifacts (ADR 0009, docs/adr/0009-signed-release-feed.md). It is
// the one verification path for every self-updating component: agent
// self-update, the relay and cloud host updaters, and the fleet check.
//
// # Trust
//
// Each channel (ChannelStable, ChannelEdge) has one feed document, an
// envelope holding the manifest bytes and 1 to 4 Ed25519 signatures over
// "zeroaggro/release-manifest/v1\x00" || payload. Verify checks the
// signatures over the exact payload bytes before decoding them; one valid
// signature by a trusted key suffices and signatures by unknown key IDs are
// ignored. TrustedKeys returns the current and next release keys compiled
// into the binary. Without a trusted key, Verify fails closed with
// ErrInvalidSignature.
// The manifest binds version, commit, protocol range, artifacts (URL,
// SHA-256, size per component/os/arch) and image digests under that one
// signature, and expires at most 45 days after it was issued.
//
// # State
//
// Verify and Client.Check take the State of the last manifest accepted on
// the same channel and return the State to keep. Callers keep one State per
// channel and persist it atomically after each successful check; the zero
// State means "first check". With it the package rejects replayed or
// equivocating manifests and a version re-signed with another commit
// (ErrReplay), and version downgrades (ErrDowngrade); expired manifests
// fail with ErrManifestExpired. A client whose clock is set back can accept
// the manifest it already has again after it expired (ADR 0009: a freeze
// only). Losing the State only weakens replay protection to what signature
// and expiry give; a corrupt State fails every check with ErrInvalidState
// until the caller resets it.
//
// # Decisions
//
// Evaluate turns a verified manifest, the running version and a Policy
// into an Action: none for a "dev" build or no newer release, blocked when
// the running version is older than min_update_from, notify for a new major
// version or under PolicyNotify, update otherwise. Policy "off" is the
// caller not checking at all.
//
// # Downloads
//
// Client.Download streams an artifact (take it from a verified manifest)
// into a private temp file in a caller-chosen directory (pick the target's
// filesystem, then rename it into place), capped at the artifact's size and
// bounded in time (ErrDownloadTimeout). It returns a path only when the
// file holds exactly the bytes the artifact names; on any error
// (ErrSizeMismatch, ErrTooLarge, ErrHashMismatch, ErrDownloadTimeout,
// transport or context errors) the file is removed. Feed, artifacts and every redirect hop must be https
// (ErrInsecureURL), with at most 5 redirects.
//
// # Errors
//
// Every rejection matches one of the Err* sentinels with errors.Is; the
// message carries the detail. A non-200 feed or artifact answer is an
// *HTTPError. All of them mean "no update this time": report them, keep the
// running version and the previous State, and check again later.
//
// Package updatetest provides a fake TLS feed with a test signing key for
// consumers' tests.
package update
