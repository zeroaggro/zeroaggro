// Package selfupdate is the self-updater of the programs that run as a bare
// binary under a service manager: the agent (issue #113) and the relay
// (issue #187), selected by Options.Component (ADR 0009, decisions D1-D8).
// It follows the signed release feed of one channel, installs new versions
// of its own binary when allowed, verifies each new version after its
// restart and rolls it back when it does not prove itself. It is a security
// boundary: it replaces the binary on every machine, so every step fails
// towards "keep the running version". Containers are not updated here:
// the host updater (internal/hostupdate, ADR 0010) replaces their image.
//
// # Flow
//
//   - Check (Run): update.Client.Check with the channel's persisted
//     update.State; the new State is saved atomically right after it
//     verified. update.Evaluate decides. Mode notify, a new major version,
//     a program that is not supervised by systemd or the Windows SCM, and
//     a container only report the release (Status "available").
//   - Install, only when: the version never failed here before, the
//     maintenance window is open (security_forced releases ignore it), the
//     running version proved itself recently (ReportHealthy, within about
//     two Options.HealthInterval), and the binary directory is writable.
//     The artifact is downloaded and verified into a temp file next to the
//     binary; nothing else changes before that. The staged binary must
//     pass a smoke test ("-version" prints the manifest version,
//     "-update-selftest" exits 0), or the version is remembered as failed.
//     A smoke test that only timed out (a slow machine, a virus scanner) is
//     tried again at the next check. Options.BeforeSwap must succeed.
//   - Swap, under the state lock: the live binary is kept as <bin>.prev
//     (hard link, or a rename of the running .exe on Windows),
//     pending.json is written, the staged binary is renamed over the live
//     path, and Run asks the caller to exit with ExitRestart.
//   - Verify: the new version's Preflight counts its starts in
//     pending.json; the first ReportHealthy commits it (the agent: a
//     receiver accepted a request; the relay: its own readiness check kept
//     passing). Too many starts, or the rollback deadline
//     (update.rollback_timeout) without that proof, restore <bin>.prev,
//     remember the version as failed (it is never retried; a newer one is)
//     and restart. On Linux the previous binary's RunGuard (ExecStartPre=)
//     counts the starts too, so it also restores it when the new version
//     crashes before its own Preflight. A failed rollback stops all further
//     installs until an operator restores the binary.
//
// # Database
//
// A rollback replaces only the binary; it never touches data. That is safe
// for the agent, which has none. The relay migrates its SQLite database at
// start, so after a rollback the previous version runs on a database the
// new version has already migrated. Migrations are written so that this
// works (expand, then contract; ADR 0010), and the feed states the
// exceptions: the rollback_floor of the relay image is the oldest version
// that can still use the database after this release. The relay therefore
// installs a release only if its running version is at or above that floor.
// Every other release (also a security release, and one without a relay
// image, whose floor is unknown) is only reported: Status "available"
// with rollback_unsafe, and a standing issue. The operator updates by hand.
//
// The alternative, a snapshot of the database that a rollback restores as
// the Docker host updater does, was rejected here: the host updater is a
// separate process that stops the relay around the snapshot, while this
// updater is the relay itself. The guard would have to swap database files
// as well as binaries, every step in between would be one more crash state
// that can lose the database, and what the new version had recorded before
// it failed would be lost. Such releases are rare, and one update by hand
// is enough: the floor is then at or below the running version again.
//
// # State
//
// In the state directory (Options.Config.StateDir):
// state.json (per-channel feed State, failed versions, the last rollback)
// and pending.json (an installed update that is not committed yet), both
// 0600 and written atomically, and the lock file update.lock. The
// directory must be private to the program: on Unix owned by its uid and
// not writable by group or others (created 0700); on Windows owned by
// SYSTEM, Administrators or the program's account with no one else allowed
// to write (created with a protected DACL, since %ProgramData% lets every
// user add files). Otherwise updates stop with a standing issue and the
// Linux guard ignores it: whoever can write it could force a rollback. A
// corrupt state file is never reset automatically: updates stop and Issues
// has a standing issue naming the file. If state.json cannot be written
// when a version fails (a full disk), the failure is not remembered and the
// version may be tried again after the restart.
//
// # Failure reporting
//
// Status is a protocol.UpdateStatus (the agent sends it in its heartbeat);
// its LastError is a short code (e.g. feed_unreachable, invalid_signature,
// replay, downgrade, expired, state_corrupt, not_supervised, container,
// offline, not_ready, smoke_test_failed, rollback_unsafe, backup_failed),
// never free text. Issues lists the standing issues: only local faults (a
// failed or rolled-back update, a failed rollback, a corrupt state file, a
// state or binary directory the program cannot write, a failed backup) and,
// for the relay, a release that needs an operator.
package selfupdate
