// Package updatestate is the on-disk state toolkit shared by the agent's
// self-updater (internal/selfupdate) and the host updater
// (internal/hostupdate). Both are security boundaries, and both keep
// their state the same way:
//
//   - a private state directory (EnsureDir, CheckDir): on Unix owned by
//     the process's user and not writable by group or others (created
//     0700); on Windows owned by SYSTEM, Administrators or the process's
//     account with nobody else allowed to write (created with a protected
//     DACL). Whoever can write it could force a rollback or stop updates,
//     so it is refused, never repaired;
//   - an exclusive lock file (WithLock), so two runs never interleave;
//   - small JSON files written atomically with mode 0600 (WriteJSON) and
//     read with a size limit (ReadFile, DecodeJSON);
//   - the list of versions that failed and are never retried
//     (AddVersion, HasVersion, PruneVersions).
//
// Each updater keeps its own file layout and schema; this package holds
// only the mechanics, so a fix to one of them reaches both.
package updatestate
