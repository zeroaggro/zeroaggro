package selfupdate

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/updatestate"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// File names in the state directory.
const (
	stateName   = "state.json"
	pendingName = "pending.json"
	lockName    = "update.lock"

	schemaVersion = 1
	// maxFailedVersions caps the remembered failed versions; the oldest
	// entry is dropped first.
	maxFailedVersions = 16
	// maxStateFile bounds what is read from state.json and pending.json.
	maxStateFile = 1 << 20
)

// Rollback reasons recorded in stateFile.LastRollback.
const (
	reasonDeadline  = "deadline"       // no accepted heartbeat before the deadline
	reasonAttempts  = "start_attempts" // the new version kept failing to start
	reasonGuard     = "guard"          // the old binary's -update-guard restored it
	reasonSmokeTest = "smoke_test"     // the staged binary failed its smoke test; never installed
)

// stateFile is state.json: what the updater keeps across restarts.
type stateFile struct {
	SchemaVersion int `json:"schema_version"`
	// Channels holds the feed State per channel (update.Client.Check).
	Channels map[update.Channel]update.State `json:"channels"`
	// FailedVersions are versions that failed to install or verify; they
	// are never tried again (oldest first, at most maxFailedVersions).
	FailedVersions []string `json:"failed_versions"`
	// LastRollback is the last failed update, cleared when a later update
	// commits.
	LastRollback *rollbackRecord `json:"last_rollback,omitempty"`
}

// rollbackRecord describes a failed update.
type rollbackRecord struct {
	// From is the version that failed; To the version that kept running or
	// was restored.
	From   string    `json:"from"`
	To     string    `json:"to"`
	At     time.Time `json:"at"`
	Reason string    `json:"reason"`
}

// pendingFile is pending.json: an installed update that has not proven
// itself yet. It exists from just before the swap until the new version
// commits or is rolled back.
type pendingFile struct {
	SchemaVersion int       `json:"schema_version"`
	From          string    `json:"from"`
	To            string    `json:"to"`
	StartedAt     time.Time `json:"started_at"`
	Deadline      time.Time `json:"deadline"`
	// Attempts counts the starts of the new version (its Preflight).
	Attempts int `json:"attempts"`
	// GuardStarts counts the starts the Linux guard (RunGuard, run by
	// systemd before every start) let through, so a new version that dies
	// before its own Preflight is rolled back after maxStartAttempts too.
	GuardStarts int `json:"guard_starts,omitempty"`
}

// corruptError reports a state file that exists but cannot be used. It is
// never reset automatically (decisions D8): the operator removes the file.
type corruptError = updatestate.CorruptError

// loadState reads state.json from dir. A missing file is the empty state
// (fresh install); anything unusable is a *corruptError.
func loadState(dir string) (stateFile, error) {
	path := filepath.Join(dir, stateName)
	st := stateFile{SchemaVersion: schemaVersion, Channels: map[update.Channel]update.State{}}
	ok, err := updatestate.ReadJSON(path, maxStateFile, &st)
	if err != nil || !ok {
		return st, err
	}
	if err := st.validate(); err != nil {
		return st, &corruptError{Path: path, Err: err}
	}
	if st.Channels == nil {
		st.Channels = map[update.Channel]update.State{}
	}
	return st, nil
}

func (st stateFile) validate() error {
	if st.SchemaVersion != schemaVersion {
		return fmt.Errorf("schema_version %d, want %d", st.SchemaVersion, schemaVersion)
	}
	for c := range st.Channels {
		if c != update.ChannelStable && c != update.ChannelEdge {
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
	if r := st.LastRollback; r != nil {
		if _, err := update.ParseVersion(r.From); err != nil {
			return fmt.Errorf("last_rollback.from: %v", err)
		}
		if _, err := update.ParseVersion(r.To); err != nil {
			return fmt.Errorf("last_rollback.to: %v", err)
		}
		switch r.Reason {
		case reasonDeadline, reasonAttempts, reasonGuard, reasonSmokeTest:
		default:
			return fmt.Errorf("last_rollback.reason %q is unknown", r.Reason)
		}
	}
	return nil
}

// loadPending reads pending.json from dir; nil when there is none.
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
	case p.SchemaVersion != schemaVersion:
		return fmt.Errorf("schema_version %d, want %d", p.SchemaVersion, schemaVersion)
	case p.Attempts < 0 || p.GuardStarts < 0:
		return errors.New("attempts or guard_starts is negative")
	case p.StartedAt.IsZero() || !p.Deadline.After(p.StartedAt):
		return errors.New("deadline must be after started_at")
	}
	if _, err := update.ParseVersion(p.From); err != nil {
		return fmt.Errorf("from: %v", err)
	}
	if _, err := update.ParseVersion(p.To); err != nil {
		return fmt.Errorf("to: %v", err)
	}
	return nil
}

func saveState(dir string, st stateFile) error {
	st.SchemaVersion = schemaVersion
	if st.FailedVersions == nil {
		st.FailedVersions = []string{}
	}
	return updatestate.WriteJSON(filepath.Join(dir, stateName), st)
}

func savePending(dir string, p pendingFile) error {
	p.SchemaVersion = schemaVersion
	return updatestate.WriteJSON(filepath.Join(dir, pendingName), p)
}

func removePending(dir string) error { return updatestate.Remove(filepath.Join(dir, pendingName)) }

// addFailed records v as failed (once), dropping the oldest entries beyond
// maxFailedVersions.
func (st *stateFile) addFailed(v string) {
	st.FailedVersions = updatestate.AddVersion(st.FailedVersions, v, maxFailedVersions)
}

func (st stateFile) failed(v string) bool { return slices.Contains(st.FailedVersions, v) }

// pruneFailed drops failed versions at or below current: they can never
// be offered again.
func (st *stateFile) pruneFailed(current string) {
	st.FailedVersions = updatestate.PruneVersions(st.FailedVersions, current)
}
