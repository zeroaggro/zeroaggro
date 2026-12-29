package hostupdate

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/updatestate"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// Files in the state directory.
const (
	stateName   = "state.json"
	pendingName = "pending.json"
	statusName  = "status.json"
	lockName    = "updater.lock"

	schemaVersion = 1
	// pendingSchemaUnsafe is the schema of a pending.json of a
	// rollback-unsafe install (pendingFile.Unsafe set). An updater that
	// does not know it refuses the file (state_corrupt) instead of settling
	// it as a plain install, which would start the previous version on the
	// migrated database.
	pendingSchemaUnsafe = 2
	// maxFailedVersions caps the remembered failed versions; the oldest
	// entry is dropped first.
	maxFailedVersions = 16
	// maxDatabases caps the remembered snapshots and failed databases.
	maxDatabases = 16
	// maxStateFile bounds what is read from a state file.
	maxStateFile = 1 << 20
)

// Rollback reasons (stateFile.LastRollback.Reason).
const (
	reasonUnhealthy    = "unhealthy"     // the health check failed
	reasonSwitchFailed = "switch_failed" // compose could not start it
	reasonInterrupted  = "interrupted"   // a run died mid-update; settled later
	// reasonPrimaryRolledBack: a standby skips (or left) a version whose
	// failed database the primary's rollback replicated (standby.go).
	reasonPrimaryRolledBack = "primary_rolled_back"
)

// codeRE is a status code (Status.LastError).
var codeRE = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)

// stateFile is state.json: what the updater keeps across runs.
type stateFile struct {
	SchemaVersion int `json:"schema_version"`
	// Component guards against a state directory reused for another
	// component.
	Component string `json:"component"`
	// Channels holds the feed State per channel (update.Client.Check).
	Channels map[update.Channel]update.State `json:"channels"`
	// FailedVersions are versions that failed here; never tried again
	// (oldest first, at most maxFailedVersions).
	FailedVersions []string `json:"failed_versions"`
	// Installed is the last release this updater installed or found
	// running by its verified digest.
	Installed *installedRecord `json:"installed,omitempty"`
	// Previous is the release Installed replaced, recorded when an install
	// commits: what a standby switches back to when the primary rolled
	// Installed back (standby.go).
	Previous *installedRecord `json:"previous,omitempty"`
	// UnsafeBackoff is the last rollback-unsafe install that failed after
	// it stopped the service, blaming nothing: that version's next attempt
	// waits unsafeBackoffPeriod, so a failing snapshot or backup does not
	// cost an outage on every run. A healthy install clears it, and so does
	// "zeroaggro-updater -clear-backoff" (ClearBackoff).
	UnsafeBackoff *backoffRecord `json:"unsafe_backoff,omitempty"`
	// LastRollback is the last failed update.
	LastRollback *rollbackRecord `json:"last_rollback,omitempty"`
	// Snapshots are the database snapshots this updater created and
	// keeps, oldest first: the one taken before the last rollback-unsafe
	// install, kept until the next one proves healthy, and older ones whose
	// drop failed. The updater drops no database that is not listed here.
	Snapshots []snapshotRecord `json:"snapshots,omitempty"`
	// FailedDatabases are the databases failed rollback-unsafe installs
	// left behind (the migrated database, renamed): reported until the
	// operator drops them. The updater never drops one.
	FailedDatabases []DBName `json:"failed_databases,omitempty"`
}

// snapshotRecord is a snapshot the updater created.
type snapshotRecord struct {
	Name DBName `json:"name"`
	// Version is the release installed on top of it.
	Version string    `json:"version"`
	At      time.Time `json:"at"`
}

type installedRecord struct {
	Version string    `json:"version"`
	Digest  string    `json:"digest"`
	At      time.Time `json:"at"`
}

// valid reports whether r is a release version and digest (never "dev").
func (r installedRecord) valid() bool {
	_, err := update.ParseVersion(r.Version)
	return err == nil && ValidateDigest(r.Digest) == nil
}

// backoffRecord is stateFile.UnsafeBackoff.
type backoffRecord struct {
	Version string `json:"version"`
	// Code is the status code the attempt failed with.
	Code string    `json:"code"`
	At   time.Time `json:"at"`
}

type rollbackRecord struct {
	From   string    `json:"from"`
	To     string    `json:"to"`
	At     time.Time `json:"at"`
	Reason string    `json:"reason"`
}

// pendingFile is pending.json: an update in flight. It is written after
// the pull and before the switch, and removed once the update committed,
// the previous image runs healthy again, or the switch provably changed
// nothing (ErrNotSwitched), so a run that dies at any point in between is
// settled by the next run.
type pendingFile struct {
	SchemaVersion int    `json:"schema_version"`
	Repository    string `json:"repository"`
	FromVersion   string `json:"from_version"`
	FromDigest    string `json:"from_digest"`
	FromImageID   string `json:"from_image_id"`
	ToVersion     string `json:"to_version"`
	ToDigest      string `json:"to_digest"`
	ToImageID     string `json:"to_image_id"`
	// FromContainerID and FromRestarts are the container that ran before
	// the switch and its restart count then: the health check's baseline
	// should Compose keep that container.
	FromContainerID string `json:"from_container_id"`
	FromRestarts    int    `json:"from_restarts"`
	// FromUser is that container's user: the relay's database commands for
	// the swap back run as it (fromImage), not as the new release's.
	FromUser string `json:"from_user,omitempty"`
	// ExpectStatus is the readiness status before the switch; the new
	// version (and a rollback) must answer the same.
	ExpectStatus string    `json:"expect_status"`
	StartedAt    time.Time `json:"started_at"`
	// Unsafe is set for a rollback-unsafe install (schema 2): where it
	// got to, and the names of its databases.
	Unsafe *unsafeRecord `json:"unsafe,omitempty"`
}

// unsafePhase is how far a rollback-unsafe install got. Each phase is
// written before the step it allows, so a run that dies in a step finds the
// phase of that step (docs/host-updater.md, "Interrupted runs").
type unsafePhase string

const (
	// phaseStop: the service may be stopped, and the backup and the
	// snapshot may run. The new version has not run; a snapshot may be
	// half made.
	phaseStop unsafePhase = "stop"
	// phaseSnapshotted: the snapshot is complete, and the switch to the new
	// version may have started.
	phaseSnapshotted unsafePhase = "snapshotted"
	// phaseSwap: the new version is blamed, and the service may be stopped
	// and the databases swapped (the swap is one transaction).
	phaseSwap unsafePhase = "swap"
	// phaseSwapped: the live database is the snapshot again and the
	// migrated one is kept as Failed; the previous version is to start.
	phaseSwapped unsafePhase = "swapped"
)

func (ph unsafePhase) valid() bool {
	switch ph {
	case phaseStop, phaseSnapshotted, phaseSwap, phaseSwapped:
		return true
	}
	return false
}

// unsafeRecord is the rollback-unsafe part of pending.json.
type unsafeRecord struct {
	Phase unsafePhase `json:"phase"`
	// Database is the live database; Snapshot and Failed are its
	// snapshot and the name the migrated database gets in a swap back
	// (SnapshotName, and FailedName of ToVersion, or UnverifiedName for an
	// unverified swap: keptName).
	Database DBName `json:"database"`
	Snapshot DBName `json:"snapshot"`
	Failed   DBName `json:"failed"`
	// Unverified marks a swap back without proof that the new version
	// failed: a settle found the service's container gone, or the previous
	// image in another container, so the new version may have run and
	// migrated the database. The version is not blamed (codeRestoredUnverified),
	// and the migrated database is kept as UnverifiedName.
	Unverified bool `json:"unverified,omitempty"`
}

// Status is status.json, rewritten at the end of every run: the result a
// later reporting step (ADR 0010, slice 3) turns into a heartbeat. Codes
// are open [a-z0-9_] values, never free text.
type Status struct {
	Component string               `json:"component"`
	Mode      protocol.UpdateMode  `json:"mode"`
	Channel   update.Channel       `json:"channel"`
	State     protocol.UpdateState `json:"state"`
	// LastError is a short code (e.g. feed_unreachable, unhealthy,
	// rollback_unsafe); empty when the run went well.
	LastError        string    `json:"last_error,omitempty"`
	CurrentVersion   string    `json:"current_version,omitempty"`
	AvailableVersion string    `json:"available_version,omitempty"`
	SecurityForced   bool      `json:"security_forced,omitempty"`
	RolledBackFrom   string    `json:"rolled_back_from,omitempty"`
	CheckedAt        time.Time `json:"checked_at"`
	// Self is the updater's own update (self.go); nil when the run did not
	// look at it.
	Self *SelfStatus `json:"self_update,omitempty"`
}

// corruptError reports a state file that exists but cannot be used. It is
// never reset automatically: the operator removes the file.
type corruptError = updatestate.CorruptError

// loadState reads state.json; a missing file is the empty state.
func loadState(dir, component string) (stateFile, error) {
	path := filepath.Join(dir, stateName)
	st := stateFile{SchemaVersion: schemaVersion, Component: component, Channels: map[update.Channel]update.State{}}
	ok, err := updatestate.ReadJSON(path, maxStateFile, &st)
	if err != nil || !ok {
		return st, err
	}
	if err := st.validate(component); err != nil {
		return st, &corruptError{Path: path, Err: err}
	}
	if st.Channels == nil {
		st.Channels = map[update.Channel]update.State{}
	}
	return st, nil
}

func (st stateFile) validate(component string) error {
	if st.SchemaVersion != schemaVersion {
		return fmt.Errorf("schema_version %d, want %d", st.SchemaVersion, schemaVersion)
	}
	if st.Component != component {
		return fmt.Errorf("component %q, but the config names %q", st.Component, component)
	}
	for c := range st.Channels {
		if !c.Valid() {
			return fmt.Errorf("unknown channel %q", c)
		}
	}
	if len(st.FailedVersions) > maxFailedVersions {
		return fmt.Errorf("%d failed_versions, at most %d", len(st.FailedVersions), maxFailedVersions)
	}
	for _, v := range st.FailedVersions {
		if _, err := update.ParseVersion(v); err != nil {
			return fmt.Errorf("failed_versions: %v", err)
		}
	}
	for field, in := range map[string]*installedRecord{"installed": st.Installed, "previous": st.Previous} {
		if in == nil {
			continue
		}
		if _, err := update.ParseVersion(in.Version); err != nil {
			return fmt.Errorf("%s.version: %v", field, err)
		}
		if err := ValidateDigest(in.Digest); err != nil {
			return fmt.Errorf("%s.digest: %v", field, err)
		}
	}
	if b := st.UnsafeBackoff; b != nil {
		if _, err := update.ParseVersion(b.Version); err != nil {
			return fmt.Errorf("unsafe_backoff.version: %v", err)
		}
		if !codeRE.MatchString(b.Code) {
			return fmt.Errorf("unsafe_backoff.code %q", b.Code)
		}
	}
	if len(st.Snapshots) > maxDatabases || len(st.FailedDatabases) > maxDatabases {
		return fmt.Errorf("%d snapshots and %d failed_databases, at most %d each", len(st.Snapshots), len(st.FailedDatabases), maxDatabases)
	}
	for _, s := range st.Snapshots {
		if !s.Name.Valid() || !strings.Contains(string(s.Name), snapshotInfix) {
			return fmt.Errorf("snapshots: %q is not a snapshot name", s.Name)
		}
	}
	for _, n := range st.FailedDatabases {
		if !n.Valid() {
			return fmt.Errorf("failed_databases: %q is not a database name", n)
		}
	}
	return nil
}

// clearBackoffWait is how long ClearBackoff waits for a run that holds
// the state lock.
const clearBackoffWait = 5 * time.Minute

// ClearBackoff forgets the wait after a failed rollback-unsafe attempt
// (stateFile.UnsafeBackoff), so the next run tries the release again
// ("zeroaggro-updater -clear-backoff"). It takes the state lock, waiting
// up to clearBackoffWait for a run that holds it, and then fails with
// updatestate.ErrLocked. It reports the version that waited; "" when none
// did.
func ClearBackoff(cfg Config) (version string, err error) {
	return clearBackoff(cfg, clearBackoffWait)
}

func clearBackoff(cfg Config, wait time.Duration) (version string, err error) {
	if err := updatestate.CheckAncestors(cfg.StateDir); err != nil {
		return "", err
	}
	err = updatestate.WithLock(filepath.Join(cfg.StateDir, lockName), wait, func() error {
		st, err := loadState(cfg.StateDir, cfg.Component)
		if err != nil || st.UnsafeBackoff == nil {
			return err
		}
		version = st.UnsafeBackoff.Version
		st.UnsafeBackoff = nil
		return saveState(cfg.StateDir, st)
	})
	if err != nil {
		return "", err
	}
	return version, nil
}

func saveState(dir string, st stateFile) error {
	st.SchemaVersion = schemaVersion
	if st.FailedVersions == nil {
		st.FailedVersions = []string{}
	}
	return updatestate.WriteJSON(filepath.Join(dir, stateName), st)
}

// loadPending reads pending.json; nil when there is none.
func loadPending(dir string) (*pendingFile, error) {
	path := filepath.Join(dir, pendingName)
	var p pendingFile
	ok, err := updatestate.ReadJSON(path, maxStateFile, &p)
	if err != nil || !ok {
		return nil, err
	}
	if err := p.validate(); err != nil {
		return nil, &corruptError{Path: path, Err: err}
	}
	return &p, nil
}

func (p pendingFile) validate() error {
	switch {
	case p.SchemaVersion == schemaVersion && p.Unsafe == nil:
	case p.SchemaVersion == pendingSchemaUnsafe && p.Unsafe != nil:
		u := p.Unsafe
		if !u.Phase.valid() {
			return fmt.Errorf("unsafe.phase %q", u.Phase)
		}
		if err := checkNames(u.Database, u.Snapshot, u.Failed); err != nil {
			return fmt.Errorf("unsafe: %v", err)
		}
		if u.Snapshot != SnapshotName(u.Database, p.ToVersion) || u.Failed != keptName(u.Database, p.ToVersion, u.Unverified) {
			return fmt.Errorf("unsafe: snapshot %s and failed %s are not the names of %s for %s", u.Snapshot, u.Failed, u.Database, p.ToVersion)
		}
	default:
		return fmt.Errorf("schema_version %d with unsafe=%v, want %d (or %d with unsafe)", p.SchemaVersion, p.Unsafe != nil, schemaVersion, pendingSchemaUnsafe)
	}
	if _, err := p.from(); err != nil {
		return fmt.Errorf("from: %v", err)
	}
	if _, err := p.to(); err != nil {
		return fmt.Errorf("to: %v", err)
	}
	for _, v := range []string{p.FromVersion, p.ToVersion} {
		if _, err := update.ParseVersion(v); err != nil {
			return err
		}
	}
	for _, id := range []string{p.FromImageID, p.ToImageID} {
		if err := ValidateDigest(id); err != nil {
			return fmt.Errorf("image id: %v", err)
		}
	}
	if p.FromContainerID != "" && !containerIDRE.MatchString(p.FromContainerID) {
		return fmt.Errorf("from_container_id %q", p.FromContainerID)
	}
	if p.FromRestarts < 0 {
		return fmt.Errorf("from_restarts %d", p.FromRestarts)
	}
	if !statusRE.MatchString(p.ExpectStatus) {
		return fmt.Errorf("expect_status %q", p.ExpectStatus)
	}
	if p.StartedAt.IsZero() {
		return errors.New("started_at is not set")
	}
	return nil
}

func (p pendingFile) from() (ImageRef, error) { return NewImageRef(p.Repository, p.FromDigest) }

// fromImage is the previous version's image for the rollback point: its
// local ID, its digest reference to pull it by should it be gone, and the
// previous container's user.
func (p pendingFile) fromImage() DBImage {
	ref, _ := p.from() // no digest (none recorded): the image is not pulled again
	return DBImage{ID: p.FromImageID, Ref: ref, User: p.FromUser}
}

func (p pendingFile) to() (ImageRef, error) { return NewImageRef(p.Repository, p.ToDigest) }

func savePending(dir string, p pendingFile) error {
	p.SchemaVersion = schemaVersion
	if p.Unsafe != nil {
		p.SchemaVersion = pendingSchemaUnsafe
	}
	return updatestate.WriteJSON(filepath.Join(dir, pendingName), p)
}

func removePending(dir string) error { return updatestate.Remove(filepath.Join(dir, pendingName)) }

func saveStatus(dir string, s Status) error {
	return updatestate.WriteJSON(filepath.Join(dir, statusName), s)
}
