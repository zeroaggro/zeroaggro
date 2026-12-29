package hostupdate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// The relay image's database commands (public/cmd/relay, dbcmd.go).
const (
	// dbCommandsLabel is the label a relay image carries when its binary
	// has the "db" commands (public/Dockerfile). An older relay binary reads
	// "db snapshot ..." as stray arguments and starts the relay, so the
	// updater runs them only in an image that declares them, and fails
	// closed on any other (codeRollbackPointUnsupported).
	dbCommandsLabel = "org.zeroaggro.relay.db-commands"
	// dbCommandsVersion is the version of the commands' interface this
	// updater speaks.
	dbCommandsVersion = "1"
	// relayBinary is the relay binary in the relay image.
	relayBinary = "/usr/local/bin/zeroaggro-relay"
	// dbCleanupTimeout bounds removing a database command's container
	// after a failure.
	dbCleanupTimeout = time.Minute
)

// containerUserRE is a container user as docker run --user takes it:
// name or ID, optionally with a group.
var containerUserRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}(:[A-Za-z0-9_][A-Za-z0-9_.-]{0,63})?$`)

// SQLite is the relay's RollbackPoint: the relay's SQLite file on the
// service's data volume, worked on by the relay binary's database commands
// ("zeroaggro-relay db <op>", internal/relay/relaydb). Each operation is
// one "docker run --rm" of a service image, pinned by its local image ID
// (WithImage; the previous version's for an unsafe install and its swap
// back, pulled again by digest if it was pruned meanwhile), with exactly
// the service container's volumes (--volumes-from), no network, a
// read-only root, no capabilities and the user of the container that ran
// that image. The argv is fixed and the names are validated; the commands
// print JSON.
//
// Kept files are "<db_path>.<suffix>" next to the live file: the updater's
// name relay_pre_v1_2_0 is the file <db_path>.pre_v1_2_0 (sqliteArg).
//
// The relay has no standby, so there is no replica to keep in step, and
// the snapshot is a file copy (VACUUM INTO) of the stopped relay's
// database, checked before it is published. The swap is several renames
// behind a journal the relay binary keeps (relaydb.DB.Swap); Exists with
// the service stopped first finishes a swap a crash cut off, so the core
// sees a swap either done or not.
type SQLite struct {
	d   *Docker
	cfg Config
	// image is the image the commands run in (WithImage).
	image DBImage
}

// NewSQLite returns the relay's rollback point through d. cfg must be a
// relay config with a database section.
func NewSQLite(d *Docker, cfg Config) *SQLite { return &SQLite{d: d, cfg: cfg} }

// WithImage implements RollbackPoint.
func (s *SQLite) WithImage(img DBImage) RollbackPoint {
	c := *s
	c.image = img
	return &c
}

func (s *SQLite) live() DBName { return s.cfg.Database.Name }

// containerName is the fixed name of the database command's container:
// one per Compose project and service, so two never run at once and
// StopCopy finds the one a killed run left running.
func (s *SQLite) containerName() string {
	sum := sha256.Sum256([]byte(s.cfg.Compose.ProjectDir + "\x00" + s.cfg.Compose.Service))
	return "zeroaggro-updater-db-" + hex.EncodeToString(sum[:6])
}

// sqliteArg is the relay command's name for n: "live", or the suffix of a
// kept file ("pre_v1_2_0" for relay_pre_v1_2_0).
func (s *SQLite) arg(n DBName) (string, error) {
	live := s.live()
	if n == live {
		return "live", nil
	}
	if !IsSnapshotOf(n, live) && !isKeptOf(n, live) {
		return "", fmt.Errorf("%s is not a database name of %s", n, live)
	}
	return strings.TrimPrefix(string(n), string(live)+"_"), nil
}

// dbTarget is what a database command runs against.
type dbTarget struct {
	container, image, user string
	running                bool
}

// target finds the service's container (whose volumes the command gets)
// and checks the image the command runs in, pulling a bound image again
// should it be gone.
func (s *SQLite) target(ctx context.Context) (dbTarget, error) {
	c, err := s.d.Inspect(ctx)
	switch {
	case err != nil:
		return dbTarget{}, err
	case c.ID == "":
		return dbTarget{}, fmt.Errorf("the service %s has no container to take the data volume from; create it with \"docker compose create %s\" (docs/relay-operations.md, \"swap_failed\")",
			s.cfg.Compose.Service, s.cfg.Compose.Service)
	}
	t := dbTarget{container: c.ID, image: c.ImageID, user: c.User, running: c.Running}
	if s.image.ID != "" {
		t.image, t.user = s.image.ID, s.image.User
	}
	im, err := s.d.image(ctx, t.image)
	if err != nil && s.image.ID != "" && !s.image.Ref.IsZero() {
		im, err = s.repull(ctx)
	}
	if err != nil {
		return dbTarget{}, err
	}
	if v := im.Config.Labels[dbCommandsLabel]; v != dbCommandsVersion {
		return dbTarget{}, codedError{codeRollbackPointUnsupported,
			fmt.Errorf("the relay image %s does not have the database commands this updater runs (label %s=%q, want %q): a relay older than them cannot snapshot its database",
				t.image, dbCommandsLabel, v, dbCommandsVersion)}
	}
	if t.user != "" && !containerUserRE.MatchString(t.user) {
		return dbTarget{}, fmt.Errorf("the service's container runs as %q, not a user the updater passes on", t.user)
	}
	return t, nil
}

// repull pulls the bound image again by its digest (an image prune
// removed it after the switch: nothing runs it then) and checks that the
// digest still names that image, as the restore does.
func (s *SQLite) repull(ctx context.Context) (imageJSON, error) {
	pctx, cancel := context.WithTimeout(ctx, restorePullTimeout)
	id, err := s.d.Pull(pctx, s.image.Ref)
	cancel()
	if err != nil {
		return imageJSON{}, fmt.Errorf("the image %s the database commands run in is gone, and pulling it again failed: %w", s.image.ID, err)
	}
	if id != s.image.ID {
		return imageJSON{}, fmt.Errorf("%s is image %s now, not %s as before the update; not running the database commands in another image", s.image.Ref, id, s.image.ID)
	}
	return s.d.image(ctx, id)
}

// run runs "zeroaggro-relay db <op> -config <relay_config> <args>" in t's
// image with t's volumes and returns its stdout. A failed or cut-off run's
// container is removed, so it neither keeps working nor blocks the next.
func (s *SQLite) run(ctx context.Context, timeout time.Duration, t dbTarget, op string, args ...string) ([]byte, error) {
	argv := []string{"run", "--rm", "--name", s.containerName(), "--pull", "never",
		"--network", "none", "--volumes-from", t.container, "--read-only", "--tmpfs", "/tmp",
		"--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--label", "org.zeroaggro.updater=rollback-point",
		"--env", "SQLITE_TMPDIR=/tmp", "--entrypoint", relayBinary}
	if t.user != "" {
		argv = append(argv, "--user", t.user)
	}
	argv = append(argv, t.image, "db", op, "-config", s.cfg.Database.RelayConfig)
	out, err := s.d.docker(ctx, timeout, append(argv, args...)...)
	if err != nil {
		if rerr := s.removeContainer(context.WithoutCancel(ctx)); rerr != nil {
			err = fmt.Errorf("%w; and removing its container failed: %w", err, rerr)
		}
		return nil, fmt.Errorf("relay db %s: %w", op, err)
	}
	return out, nil
}

// removeContainer removes the database command's container if it exists
// (killing it if it still runs) and returns once it is gone.
func (s *SQLite) removeContainer(ctx context.Context) error {
	_, err := s.d.docker(ctx, dbCleanupTimeout, "rm", "--force", s.containerName())
	if err != nil && strings.Contains(err.Error(), "No such container") {
		return nil
	}
	return err
}

// do runs op against the service with the image the rollback point is
// bound to, and decodes its JSON answer into v (when not nil).
func (s *SQLite) do(ctx context.Context, timeout time.Duration, needStopped bool, v any, op string, args ...string) error {
	t, err := s.target(ctx)
	if err != nil {
		return err
	}
	if needStopped && t.running {
		return fmt.Errorf("relay db %s: the service still runs", op)
	}
	if op == "exists" && !t.running {
		// Only with the relay stopped: finish a swap a crash cut off.
		args = append([]string{"-recover"}, args...)
	}
	out, err := s.run(ctx, timeout, t, op, args...)
	if err != nil {
		return err
	}
	if v == nil {
		return nil
	}
	if err := json.Unmarshal(out, v); err != nil {
		return fmt.Errorf("relay db %s: unexpected answer: %w", op, err)
	}
	return nil
}

// Space implements RollbackPoint. The backup before the snapshot is
// counted as one more copy of the database in the same volume: the shipped
// backup_command writes there (docs/relay-operations.md, "no_disk_space").
func (s *SQLite) Space(ctx context.Context) (Space, error) {
	var sp struct {
		Database *int64 `json:"database"`
		Free     *int64 `json:"free"`
	}
	if err := s.do(ctx, dbTimeout, false, &sp, "space"); err != nil {
		return Space{}, err
	}
	if sp.Database == nil || sp.Free == nil || *sp.Database < 0 || *sp.Free < 0 {
		return Space{}, errors.New("relay db space: incomplete answer")
	}
	return Space{Database: *sp.Database, Free: *sp.Free, Backup: *sp.Database}, nil
}

// Exists implements RollbackPoint.
func (s *SQLite) Exists(ctx context.Context, names ...DBName) (map[DBName]bool, error) {
	if err := checkNames(names...); err != nil {
		return nil, err
	}
	args := make([]string, len(names))
	for i, n := range names {
		a, err := s.arg(n)
		if err != nil {
			return nil, err
		}
		args[i] = a
	}
	var got map[string]bool
	if err := s.do(ctx, dbTimeout, false, &got, "exists", args...); err != nil {
		return nil, err
	}
	out := make(map[DBName]bool, len(names))
	for i, n := range names {
		ok, found := got[args[i]]
		if !found {
			return nil, fmt.Errorf("relay db exists: no answer for %s", args[i])
		}
		out[n] = ok
	}
	return out, nil
}

// Derived implements RollbackPoint. It only reads the directory, so it
// runs while the relay runs.
func (s *SQLite) Derived(ctx context.Context) ([]DBName, error) {
	var got []string
	if err := s.do(ctx, dbTimeout, false, &got, "list"); err != nil {
		return nil, err
	}
	out := make([]DBName, 0, len(got))
	for _, g := range got {
		n := DBName(string(s.live()) + "_" + g)
		if !IsSnapshotOf(n, s.live()) && !isKeptOf(n, s.live()) {
			return nil, fmt.Errorf("relay db list: unexpected name %q", g)
		}
		out = append(out, n)
	}
	slices.Sort(out)
	return out, nil
}

// Snapshot implements RollbackPoint.
func (s *SQLite) Snapshot(ctx context.Context, snap DBName) error {
	if !IsSnapshotOf(snap, s.live()) {
		return fmt.Errorf("%s is not a snapshot name of %s", snap, s.live())
	}
	a, err := s.arg(snap)
	if err != nil {
		return err
	}
	return s.do(ctx, s.cfg.Database.SnapshotTimeout, true, nil, "snapshot", a)
}

// StopCopy implements RollbackPoint: a snapshot a killed run started may
// still run in its container; removing the container ends it. Its partial
// file is never published (relaydb.DB.Snapshot) and the next snapshot
// removes it.
func (s *SQLite) StopCopy(ctx context.Context) error { return s.removeContainer(ctx) }

// Swap implements RollbackPoint. It is bounded by the snapshot timeout:
// it checks the snapshot (quick_check) before the renames.
func (s *SQLite) Swap(ctx context.Context, failed, snap DBName) error {
	if !isKeptOf(failed, s.live()) || !IsSnapshotOf(snap, s.live()) {
		return fmt.Errorf("swap %s, %s: not a kept and a snapshot name of %s", failed, snap, s.live())
	}
	f, err := s.arg(failed)
	if err != nil {
		return err
	}
	sn, err := s.arg(snap)
	if err != nil {
		return err
	}
	return s.do(ctx, s.cfg.Database.SnapshotTimeout, true, nil, "swap", f, sn)
}

// Drop implements RollbackPoint.
func (s *SQLite) Drop(ctx context.Context, snap DBName) error {
	if !IsSnapshotOf(snap, s.live()) {
		return fmt.Errorf("refusing to drop %s: not a snapshot of %s", snap, s.live())
	}
	a, err := s.arg(snap)
	if err != nil {
		return err
	}
	return s.do(ctx, dbTimeout, false, nil, "drop-snapshot", a)
}
