package analytics

import "errors"

// ErrInvalid is matched (via errors.Is) by every error caused by the input:
// every *ValidationError, including the one for an oversized body. A failure
// of the reader itself (DecodeBatch) does not match it. Receivers answer it
// with 400 invalid_request (ErrBatchTooLarge: 413).
var ErrInvalid = errors.New("analytics: invalid input")

// ErrBatchTooLarge is matched (via errors.Is) by the *ValidationError with
// Code CodeTooLarge: the body is larger than MaxBatchBytes. It also matches
// ErrInvalid. Receivers answer it with 413.
var ErrBatchTooLarge = errors.New("analytics: batch exceeds MaxBatchBytes")

// Code is the machine-readable class of a validation error. Codes are part
// of the contract: the golden fixtures in testdata/invalid_cases.json pin the
// (Field, Code) pair of every rejection, so client-side validators (the
// official SDKs and third-party clients) can assert they reject the same
// input for the same reason without matching English text.
type Code string

// Validation error codes.
const (
	// CodeTooLarge: the body is larger than MaxBatchBytes (HTTP 413).
	CodeTooLarge Code = "too_large"
	// CodeMalformedJSON: not exactly one syntactically valid JSON value in
	// valid UTF-8 (syntax error, invalid UTF-8, a byte order mark, empty
	// input, or anything but whitespace after the batch object).
	CodeMalformedJSON Code = "malformed_json"
	// CodeWrongType: a value has the wrong JSON type, e.g. null, a string
	// where a number belongs, a fractional or exponent number where an
	// integer belongs, or an object/array as a prop value.
	CodeWrongType Code = "wrong_type"
	// CodeUnknownField: an object has a key the contract does not define.
	// Field names the enclosing object, never the unknown key.
	CodeUnknownField Code = "unknown_field"
	// CodeDuplicateKey: an object repeats a key.
	CodeDuplicateKey Code = "duplicate_key"
	// CodeMissing: a required field is absent.
	CodeMissing Code = "missing"
	// CodeUnsupportedVersion: v is an integer other than SchemaVersion.
	CodeUnsupportedVersion Code = "unsupported_version"
	// CodeBadFormat: a string is not in its allowed pattern, character set
	// or enum.
	CodeBadFormat Code = "bad_format"
	// CodeTooLong: a string is longer than its limit (in UTF-8 bytes).
	CodeTooLong Code = "too_long"
	// CodeOutOfRange: an integer is outside its allowed range, or does not
	// fit its type (int32 seq, int64 elapsed_ms).
	CodeOutOfRange Code = "out_of_range"
	// CodeNotIncreasing: an event's seq is not greater than the previous
	// event's seq in the same batch.
	CodeNotIncreasing Code = "not_increasing"
	// CodeNotFinite: a prop number is NaN or infinite (e.g. 1e400).
	CodeNotFinite Code = "not_finite"
	// CodeBadCount: an array or object has too few or too many entries
	// (events: 1..MaxEventsPerBatch, props: 0..MaxPropsPerEvent).
	CodeBadCount Code = "bad_count"
)

// ValidationError describes why input violates the wire contract.
//
// Field is the JSON path of the offending value, e.g. "events[3].seq" or
// "events[0].props"; it is empty for the body as a whole. Field and Reason
// are built only from the contract's own field names, array indexes and
// fixed text, never from input bytes: unknown and repeated keys are reported
// on their object, and every prop key or value error on the props object.
// A receiver may return the error text to the client or log it without
// echoing what the client sent.
type ValidationError struct {
	Field  string
	Code   Code
	Reason string
}

// Error formats the error as "analytics: <field>: <reason>".
func (e *ValidationError) Error() string {
	if e.Field == "" {
		return "analytics: " + e.Reason
	}
	return "analytics: " + e.Field + ": " + e.Reason
}

// Is reports true for ErrInvalid, and for ErrBatchTooLarge when Code is
// CodeTooLarge.
func (e *ValidationError) Is(target error) bool {
	return target == ErrInvalid || target == ErrBatchTooLarge && e.Code == CodeTooLarge
}

func invalid(field string, code Code, reason string) *ValidationError {
	return &ValidationError{Field: field, Code: code, Reason: reason}
}

// join builds a JSON path: join("events[0]", "seq") is "events[0].seq".
func join(parent, child string) string {
	if parent == "" {
		return child
	}
	return parent + "." + child
}
