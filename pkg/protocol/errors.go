package protocol

import (
	"errors"
	"strings"
)

// ErrInvalid is matched (via errors.Is) by every validation error and by
// every DecodeBatch error except a failure of the reader itself. Receivers
// answer it with a client error (HTTP 400; ErrBatchTooLarge: 413).
var ErrInvalid = errors.New("protocol: invalid input")

// ErrUnsupportedVersion is matched (via errors.Is) when a Batch carries a
// version outside the supported range. It also matches ErrInvalid.
// Receivers may answer it differently from other validation errors, e.g. with
// a hint that the agent must be upgraded.
var ErrUnsupportedVersion = &sentinel{msg: "protocol: unsupported protocol version"}

// ErrUpgradeRequired is matched (via errors.Is) when a Batch carries a
// version older than the oldest one the receiver accepts: only upgrading the
// agent helps. It also matches ErrUnsupportedVersion and ErrInvalid, so code
// that predates it still treats it as an unsupported version. Receivers
// answer it with HTTP 426 upgrade_required (ADR 0002 §3), and check it
// before ErrUnsupportedVersion.
var ErrUpgradeRequired error = upgradeRequired{}

type upgradeRequired struct{}

func (upgradeRequired) Error() string { return "protocol: protocol version too old, upgrade required" }
func (upgradeRequired) Is(target error) bool {
	return target == ErrInvalid || target == ErrUnsupportedVersion
}

// refusedVersion is the cause of the *ValidationError a refused batch
// version yields: it matches ErrUpgradeRequired and carries the versions.
type refusedVersion struct{ version, min int }

func (refusedVersion) Error() string { return ErrUpgradeRequired.Error() }
func (refusedVersion) Is(target error) bool {
	return target == ErrUpgradeRequired || target == ErrInvalid || target == ErrUnsupportedVersion
}

// RefusedVersion reports the batch version an error matching
// ErrUpgradeRequired refused and the oldest version the decoder accepted
// (DecodeBatchWithRange's minVersion); ok is false for any other error.
// version is in [1, min-1]. Receivers record a refusal with it (ADR 0002
// §8); it comes from the request body, so it says only what the sender
// claims to speak.
func RefusedVersion(err error) (version, min int, ok bool) {
	var r refusedVersion
	if !errors.As(err, &r) {
		return 0, 0, false
	}
	return r.version, r.min, true
}

// ErrBatchTooLarge is matched (via errors.Is) when DecodeBatch reads more than
// MaxBatchBytes. It also matches ErrInvalid. Receivers answer it with HTTP
// 413, and agents split the batch.
var ErrBatchTooLarge = &sentinel{msg: "protocol: batch exceeds MaxBatchBytes"}

// sentinel is an error that also matches ErrInvalid.
type sentinel struct{ msg string }

func (s *sentinel) Error() string        { return s.msg }
func (s *sentinel) Is(target error) bool { return target == ErrInvalid }

// ValidationError describes why a value violates the wire contract.
//
// Field is the JSON path of the offending value relative to the validated
// root, e.g. "snapshots[0].issues[2].stable_key". It is empty when the error
// concerns the input as a whole (e.g. malformed JSON).
type ValidationError struct {
	Field  string
	Reason string

	cause error // optional wrapped cause (e.g. ErrUnsupportedVersion)
}

// Error formats the error as "protocol: <field>: <reason>".
func (e *ValidationError) Error() string {
	if e.Field == "" {
		return "protocol: " + e.Reason
	}
	return "protocol: " + e.Field + ": " + e.Reason
}

// Is reports true for ErrInvalid, so errors.Is(err, ErrInvalid) holds for
// every validation error.
func (e *ValidationError) Is(target error) bool { return target == ErrInvalid }

// Unwrap returns the wrapped cause, if any.
func (e *ValidationError) Unwrap() error { return e.cause }

// invalid builds a *ValidationError.
func invalid(field, reason string) *ValidationError {
	return &ValidationError{Field: field, Reason: reason}
}

// within prefixes the field path of err with path. Non-validation errors pass
// through unchanged; nil stays nil.
func within(path string, err error) error {
	if err == nil {
		return nil
	}
	var ve *ValidationError
	if !errors.As(err, &ve) {
		return err
	}
	field := path
	switch {
	case ve.Field == "":
	case strings.HasPrefix(ve.Field, "["):
		field = path + ve.Field
	default:
		field = path + "." + ve.Field
	}
	return &ValidationError{Field: field, Reason: ve.Reason, cause: ve.cause}
}
