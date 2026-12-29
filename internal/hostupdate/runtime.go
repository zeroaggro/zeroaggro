package hostupdate

import (
	"context"
	"errors"
	"fmt"
)

// Runtime is the seam between the updater's decisions and the host: the
// Compose service it manages. Docker (NewDocker) is the real adapter; the
// tests use a fake. Every method is bounded by ctx and by its own timeout.
//
// An error may carry a status code (codedError: compose_insecure,
// docker_insecure, binary_insecure, compose_unsupported, compose_invalid);
// the updater reports it instead of the step's generic code.
type Runtime interface {
	// Preflight checks everything an install needs before anything is
	// changed: that nobody but root can change what the updater and
	// Compose read or run, that Compose is recent enough, and that the
	// backup hook's binary is root's own. A failure stops the run without
	// a backup, a pull or a pending record.
	Preflight(ctx context.Context) error
	// Inspect describes the service's container. Container.ID is "" when
	// the service has none.
	Inspect(ctx context.Context) (Container, error)
	// Pull makes sure ref is present locally, pulling it by digest when
	// it is not, and returns its local image ID. It never resolves a tag.
	Pull(ctx context.Context, ref ImageRef) (imageID string, err error)
	// Switch points the service at ref (the override compose file sets
	// only the service's image to ref) and recreates the service's container with it. An error that
	// matches ErrNotSwitched means nothing was changed: neither the
	// override file nor the service.
	Switch(ctx context.Context, ref ImageRef) error
	// Stop stops the service's container and keeps it ("docker compose
	// stop <service>"): no other service, and Docker's restart policy
	// leaves a stopped container stopped, also across a reboot. A later
	// Switch starts the service again. Stopping a stopped service
	// succeeds.
	Stop(ctx context.Context) error
	// Ready asks the readiness endpoint once; it returns the status of a
	// 200 answer ({"status":"ok"}, {"status":"standby"}) and an error
	// otherwise.
	Ready(ctx context.Context) (status string, err error)
	// Backup runs the backup hook and returns once it finished.
	Backup(ctx context.Context) error
}

// ErrNotSwitched is matched by a Switch error when Switch changed nothing:
// a check before the override write failed, or the write itself did. The
// new version never ran, so it is not blamed.
var ErrNotSwitched = errors.New("nothing was switched")

// notSwitched wraps err so that it matches ErrNotSwitched and keeps err's
// status code.
func notSwitched(err error) error { return fmt.Errorf("%w: %w", ErrNotSwitched, err) }

// Container is the service's running (or stopped) container.
type Container struct {
	// ID is the container ID; "" when the service has no container.
	ID string
	// ImageID is the local ID of the container's image.
	ImageID string
	// Running reports whether the container runs.
	Running bool
	// RestartCount counts restarts by Docker's restart policy over the
	// container's life.
	RestartCount int
	// RepoDigests are the image's "<repository>@<digest>" names.
	RepoDigests []string
	// Version is the image's org.opencontainers.image.version label.
	Version string
	// User is the container's user (its Config.User): the image's USER
	// unless Compose sets one. "" is the image's default.
	User string
}
