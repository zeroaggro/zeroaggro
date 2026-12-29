// Package hostupdate is the core of zeroaggro-updater (ADR 0010): one run
// that updates one Docker Compose service (the cloud or the relay) from the
// signed release feed and rolls it back when the new version is unhealthy.
//
// Run is the whole interface. It takes the lock in the private state
// directory, settles a run that was interrupted, checks the feed through
// pkg/update (the agent's trust path and policy), and when update.Evaluate
// says update it:
//
//  1. checks the host (Runtime.Preflight): nobody but root can change the
//     Compose files, the docker CLI's config and plugins, or the binaries
//     the updater runs, Compose is v2.24 or later, the compose files
//     define the service, and a plain "docker compose" in the project
//     directory reads the override file too (.env's COMPOSE_FILE), so an
//     operator's command never runs another image,
//  2. checks the service is ready now (a service that is already unhealthy
//     is never changed),
//  3. runs the backup hook,
//  4. pulls <repository>@<digest> from the verified manifest (never a tag),
//  5. records the pending update (from and to),
//  6. writes the override compose file (the service's image only),
//     checks that a plain "docker compose" now runs that image too
//     (otherwise it writes the previous file back and stops, blaming
//     nothing), and recreates the service,
//  7. waits until the service stays healthy: the container runs the
//     pulled image, has not restarted since the switch, and its readiness
//     endpoint answers the status it answered before.
//
// A version that fails step 6 or 7 is recorded as failed, never tried
// again, and the previous digest is restored the same way (pulled again
// first if it is gone). A switch that provably changed nothing
// (ErrNotSwitched) or was cut off blames nothing, and so does a switch
// after which the previous image still runs (switch_no_effect; the
// previous digest goes back into the override file). From step 5 on, the run
// no longer stops for its context: see Run. Releases whose rollback floor
// is above the running version are not installed: they need the
// backup-and-restore path (a later slice) and are only reported.
//
// Runtime is the seam to the host: Docker implements it with the docker
// CLI (fixed argv, no shell) and an HTTP readiness check; the tests use a
// fake. A run logs with slog and leaves status.json in the state
// directory; after it, SendReport reports the result to the cloud like an
// agent (ReportBatch: a heartbeat and the updater's standing issues).
package hostupdate
