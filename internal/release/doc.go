// Package release is the release feed signer behind cmd/zeroaggro-sign
// (ADR 0009 "Signing", docs/release-signing.md). It runs on the dedicated
// signing runner as the zeroaggro-signer user and is told nothing but a
// channel and a commit (edge) or tag (stable). Everything it signs it
// derives itself:
//
//   - from its own bare git mirror of the repository: the commit is on
//     refs/heads/main (a stable tag is annotated and peels to a commit on
//     main), the version (the tag, or EdgeVersion for edge), the wire
//     protocol range (the integer constants protocol.Version and
//     protocol.MinSupportedVersion in public/pkg/protocol at that commit),
//     and the release trailers Security-Forced and Min-Update-From from the
//     tag message (stable) or commit message (edge);
//   - from Gitea's public API: the commit's "ci / gate" status is success;
//   - from the published bytes: it downloads every artifact
//     (component × platform) from its configured URL and hashes it, and
//     looks up every configured image's digest and platforms in the OCI
//     registry;
//   - from source: it checks out the commit, rebuilds every binary with its
//     own pinned Go and Node and refuses unless each one is identical to
//     the published bytes (Rebuilder). Images are not rebuilt.
//
// It keeps the last signed manifest per channel in its own state directory
// and enforces the order there: an older version than the last signed one
// is ErrSuperseded, the same version with another commit is refused, a
// commit that does not descend from the last signed one is refused (a
// higher version alone does not rule out a rollback), and serials strictly increase (max(unix seconds, last + 1)). Without state it
// adopts the live feed (verified with its own keys) as the floor. Runs are
// serialized by a lock file. Every envelope is verified with update.Verify
// against the signer's own public keys and previous state before it is
// stored and returned.
//
// Signer.Sign and Signer.Refresh are the two operations; Refresh re-signs
// the last manifest with a new serial and expiry (ErrNothingToRefresh when
// there is none). Config is read only from ConfigPath by the command; tests
// build a Signer from a Config directly.
package release
