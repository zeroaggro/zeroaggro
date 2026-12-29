package hostupdate

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/updatestate"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// Files in the self state directory (SelfOptions.StateDir), which every
// updater instance of the host shares: there is one binary.
const (
	selfStateName   = "self.json"
	selfPendingName = "self-pending.json"
	// selfLockName guards the two files above: short holds only.
	selfLockName = "self.lock"
	// hostLockName is the host-wide run lock: every run holds it shared,
	// and only a swap of the binary (an install, the guard's restore) holds
	// it exclusively, so the binary never changes while another instance
	// runs a service update.
	hostLockName = "host.lock"
	// selfInstallLockName is held (tried once) by the run that installs a
	// new binary, from the download to the swap: one install at a time.
	selfInstallLockName = "install.lock"
	// selfStagingName is the directory the download lands in, and
	// selfEnvelopeName the run's verified feed envelope in it, for the
	// staged binary's self-check.
	selfStagingName  = "staging"
	selfEnvelopeName = "envelope.json"
	// selfGuardName is self-guard.json: what the last start guard did.
	selfGuardName = "self-guard.json"

	selfSchemaVersion = 1
)

// Rollback reasons of the updater's own binary (selfState.LastRollback).
const (
	// reasonSelfCheck: the staged binary failed its self-check, so it was
	// never swapped in.
	reasonSelfCheck = "self_check"
	// reasonStartFailed: the new binary started maxSelfStarts times without
	// completing a run, and the guard put the previous one back.
	reasonStartFailed = "start_failed"
)

// SelfStatus is the updater's own update in status.json (Status.Self):
// the same states as the service's, with codes of their own (self_*).
type SelfStatus struct {
	State protocol.UpdateState `json:"state"`
	// LastError is a short code (self_hash_mismatch, self_unguarded, a feed
	// code, ...); empty when all went well.
	LastError        string `json:"last_error,omitempty"`
	CurrentVersion   string `json:"current_version,omitempty"`
	AvailableVersion string `json:"available_version,omitempty"`
	SecurityForced   bool   `json:"security_forced,omitempty"`
	RolledBackFrom   string `json:"rolled_back_from,omitempty"`
	// GuardError is the code of the last start guard's failure
	// (self-guard.json); empty when it last did its job. The unit starts
	// whatever the guard found, so this and the journal are where a broken
	// guard shows.
	GuardError string `json:"guard_error,omitempty"`
}

// guardRecord is self-guard.json: what the last start guard did, written
// by the guard after every start it could check the directory for.
type guardRecord struct {
	SchemaVersion int         `json:"schema_version"`
	At            time.Time   `json:"at"`
	Result        GuardResult `json:"result"`
	// Error is a status code (self_*), set when Result is GuardFailed.
	Error string `json:"error,omitempty"`
}

// selfState is self.json.
type selfState struct {
	SchemaVersion int `json:"schema_version"`
	// FailedVersions are updater versions that failed here; never tried
	// again (oldest first, at most maxFailedVersions).
	FailedVersions []string `json:"failed_versions"`
	// Installed is the last version this updater installed of itself and
	// saw complete a run.
	Installed *selfInstalled `json:"installed,omitempty"`
	// LastRollback is the last failed self-update, kept until a later one
	// commits.
	LastRollback *rollbackRecord `json:"last_rollback,omitempty"`
}

type selfInstalled struct {
	Version string    `json:"version"`
	SHA256  string    `json:"sha256"`
	At      time.Time `json:"at"`
}

// selfPending is self-pending.json: a swapped-in binary that has not yet
// completed a run. It is written after everything is prepared and before
// the staged binary is renamed over the live one (binswap.Swap), and
// removed when the new binary completes a run (commit), when the guard
// puts the previous one back, or when the live binary shows the swap never
// happened or was undone by hand.
type selfPending struct {
	SchemaVersion int    `json:"schema_version"`
	FromVersion   string `json:"from_version"`
	ToVersion     string `json:"to_version"`
	// FromSHA256 and ToSHA256 identify the live binary before and after the
	// swap, so a binary replaced by hand is told apart from either.
	FromSHA256 string `json:"from_sha256"`
	ToSHA256   string `json:"to_sha256"`
	// Starts counts the guard's runs since the swap (unit starts), less the
	// refunded ones.
	Starts    int       `json:"starts"`
	StartedAt time.Time `json:"started_at"`
	// Refundable holds the systemd INVOCATION_IDs of the counted starts whose
	// run may still refund them (settleSelf): one per start, so two
	// instances' starts never take each other's slot, and each is refunded
	// at most once. Only the guard adds to it, and only inside the refund
	// window (openRefund).
	Refundable []string `json:"refundable,omitempty"`
	// LastStartAt is the latest clock reading of a counted start, and
	// RefundsEnded is set for good once the refund window has closed: see
	// openRefund.
	LastStartAt  time.Time `json:"last_start_at,omitzero"`
	RefundsEnded bool      `json:"refunds_ended,omitempty"`
}

// openRefund is the guard's check, at a counted start at now, whether that
// start may be refunded: only for maxSelfRefundAge after the swap. The old
// binary's guard enforces it, so a new binary cannot stretch it, and the
// comparison is clamped: a clock before the swap or before an earlier
// counted start (stepped back) ends the window for good, as does its end,
// so a clock stepped back never reopens it.
func (p *selfPending) openRefund(now time.Time) bool {
	age := now.Sub(p.StartedAt)
	if age < 0 || age >= maxSelfRefundAge || now.Before(p.LastStartAt) {
		p.RefundsEnded = true
	}
	if now.After(p.LastStartAt) {
		p.LastStartAt = now.UTC()
	}
	return !p.RefundsEnded
}

// takeRefund is the run's side: it refunds the start with INVOCATION_ID id
// if the guard left it refundable, once.
func (p *selfPending) takeRefund(id string) bool {
	i := slices.Index(p.Refundable, id)
	if id == "" || i < 0 || p.Starts == 0 {
		return false
	}
	p.Refundable = slices.Delete(p.Refundable, i, i+1)
	p.Starts--
	return true
}

func (s selfState) validate() error {
	if s.SchemaVersion != selfSchemaVersion {
		return fmt.Errorf("schema_version %d, want %d", s.SchemaVersion, selfSchemaVersion)
	}
	if len(s.FailedVersions) > maxFailedVersions {
		return fmt.Errorf("%d failed versions, at most %d", len(s.FailedVersions), maxFailedVersions)
	}
	for _, v := range s.FailedVersions {
		if _, err := update.ParseVersion(v); err != nil {
			return fmt.Errorf("failed_versions: %w", err)
		}
	}
	if in := s.Installed; in != nil {
		if _, err := update.ParseVersion(in.Version); err != nil {
			return fmt.Errorf("installed: %w", err)
		}
		if !validSHA256(in.SHA256) {
			return fmt.Errorf("installed: sha256 %q", in.SHA256)
		}
	}
	if r := s.LastRollback; r != nil {
		if _, err := update.ParseVersion(r.From); err != nil {
			return fmt.Errorf("last_rollback: %w", err)
		}
		if !codeRE.MatchString(r.Reason) {
			return fmt.Errorf("last_rollback: reason %q", r.Reason)
		}
	}
	return nil
}

func (p selfPending) validate() error {
	if p.SchemaVersion != selfSchemaVersion {
		return fmt.Errorf("schema_version %d, want %d", p.SchemaVersion, selfSchemaVersion)
	}
	if _, err := update.ParseVersion(p.ToVersion); err != nil {
		return fmt.Errorf("to_version: %w", err)
	}
	// The running version may be "dev" only in tests; a release build
	// installs from a release version.
	if p.FromVersion == "" {
		return errors.New("from_version is empty")
	}
	if !validSHA256(p.FromSHA256) || !validSHA256(p.ToSHA256) {
		return errors.New("from_sha256 or to_sha256 is not a SHA-256")
	}
	if p.Starts < 0 || p.Starts > 1000 {
		return fmt.Errorf("starts %d", p.Starts)
	}
	// Every refundable start is a counted one, and the guard counts at most
	// maxSelfStarts before it restores.
	if len(p.Refundable) > p.Starts || len(p.Refundable) > maxSelfStarts {
		return fmt.Errorf("%d refundable starts of %d", len(p.Refundable), p.Starts)
	}
	for i, id := range p.Refundable {
		if !validInvocationID(id) || slices.Contains(p.Refundable[:i], id) {
			return fmt.Errorf("refundable %q", id)
		}
	}
	return nil
}

// validInvocationID accepts a systemd INVOCATION_ID: 128 bits as 32
// lower-case hex digits.
func validInvocationID(s string) bool {
	_, err := hex.DecodeString(s)
	return err == nil && len(s) == 32 && s == strings.ToLower(s)
}

// validSHA256 accepts a lower-case hex SHA-256, as manifests carry it.
func validSHA256(s string) bool {
	_, err := hex.DecodeString(s)
	return err == nil && len(s) == 64 && s == strings.ToLower(s)
}

// hasher is a SHA-256 that reports its sum as lower-case hex.
type hasher struct{ hash.Hash }

func newSHA256() hasher { return hasher{sha256.New()} }

func (h hasher) hex() string { return hex.EncodeToString(h.Sum(nil)) }

// loadSelfState reads self.json; a missing file is the empty state.
func loadSelfState(dir string) (selfState, error) {
	path := filepath.Join(dir, selfStateName)
	st := selfState{SchemaVersion: selfSchemaVersion}
	ok, err := updatestate.ReadJSON(path, maxStateFile, &st)
	if err != nil || !ok {
		return st, err
	}
	if err := st.validate(); err != nil {
		return st, &corruptError{Path: path, Err: err}
	}
	return st, nil
}

func saveSelfState(dir string, st selfState) error {
	return updatestate.WriteJSON(filepath.Join(dir, selfStateName), st)
}

// loadSelfPending reads self-pending.json; nil when there is none.
func loadSelfPending(dir string) (*selfPending, error) {
	path := filepath.Join(dir, selfPendingName)
	var p selfPending
	ok, err := updatestate.ReadJSON(path, maxStateFile, &p)
	if err != nil || !ok {
		return nil, err
	}
	if err := p.validate(); err != nil {
		return nil, &corruptError{Path: path, Err: err}
	}
	return &p, nil
}

// loadGuardRecord reads self-guard.json; nil when there is none.
func loadGuardRecord(dir string) (*guardRecord, error) {
	path := filepath.Join(dir, selfGuardName)
	var r guardRecord
	ok, err := updatestate.ReadJSON(path, maxStateFile, &r)
	if err != nil || !ok {
		return nil, err
	}
	if r.SchemaVersion != selfSchemaVersion {
		return nil, &corruptError{Path: path, Err: fmt.Errorf("schema_version %d, want %d", r.SchemaVersion, selfSchemaVersion)}
	}
	if r.Error != "" && !codeRE.MatchString(r.Error) {
		return nil, &corruptError{Path: path, Err: fmt.Errorf("error %q", r.Error)}
	}
	return &r, nil
}

func saveSelfPending(dir string, p selfPending) error {
	return updatestate.WriteJSON(filepath.Join(dir, selfPendingName), p)
}

func removeSelfPending(dir string) error {
	return updatestate.Remove(filepath.Join(dir, selfPendingName))
}

// blameSelf records version as failed for reason, rolled back to to.
func (st *selfState) blame(version, to, reason string, now time.Time) {
	st.FailedVersions = updatestate.AddVersion(st.FailedVersions, version, maxFailedVersions)
	st.LastRollback = &rollbackRecord{From: version, To: to, At: now.UTC(), Reason: reason}
}

// fileSHA256 is the SHA-256 of the file at path, hex.
func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
