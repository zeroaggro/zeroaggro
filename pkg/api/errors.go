package api

import (
	"encoding/json"
	"net/http"
	"strconv"
)

// ErrorCode is the machine-readable code of an ErrorResponse. Clients switch
// on the code, never on the message.
type ErrorCode string

// Error codes and the HTTP status each one is sent with (see HTTPStatus).
const (
	// CodeUnauthorized: missing or unknown bearer token (401).
	CodeUnauthorized ErrorCode = "unauthorized"
	// CodeForbidden: the caller is authenticated and may see the project but
	// lacks the role for the action, e.g. a viewer mutating or signup is
	// closed (403). A project the caller is not a member of is not_found.
	CodeForbidden ErrorCode = "forbidden"
	// CodeForbiddenSource: a batch names a source bound to another agent
	// (403); Field names the source ID.
	CodeForbiddenSource ErrorCode = "forbidden_source"
	// CodeSourceCapExceeded: a batch would raise the agent's bound sources
	// above protocol.MaxAutoSourcesPerAgent (403).
	CodeSourceCapExceeded ErrorCode = "source_cap_exceeded"
	// CodeReservedSource: a batch names a receiver-owned source (403);
	// Field names the source ID.
	CodeReservedSource ErrorCode = "reserved_source"
	// CodeEmailUnverified: the cloud account has not verified its email
	// address yet, and the action needs more than read access (403). An
	// unverified account cannot sign in, so a session normally never meets
	// this; it is defense in depth (cloud ADR 0005).
	CodeEmailUnverified ErrorCode = "email_unverified"
	// CodePlanLimitExceeded: the action would take the project over a
	// limit of its plan, e.g. one agent more than the plan allows (403).
	// Cloud only.
	CodePlanLimitExceeded ErrorCode = "plan_limit_exceeded"
	// CodeInvalidBatch: the batch violates the wire contract (400); Field
	// is the protocol.ValidationError path when there is one.
	CodeInvalidBatch ErrorCode = "invalid_batch"
	// CodeUnsupportedVersion: the batch version is newer than the receiver
	// supports (400); the receiver is older than the agent.
	CodeUnsupportedVersion ErrorCode = "unsupported_version"
	// CodeUpgradeRequired: the batch version is older than the oldest the
	// receiver accepts (426, protocol.ErrUpgradeRequired); only upgrading
	// the agent helps. Field is "version"; the body is an
	// UpgradeRequiredError naming the oldest accepted version
	// (WriteUpgradeRequired). ADR 0002 §3.
	CodeUpgradeRequired ErrorCode = "upgrade_required"
	// CodeBatchTooLarge: the batch exceeds protocol.MaxBatchBytes (413).
	CodeBatchTooLarge ErrorCode = "batch_too_large"
	// CodeInvalidQuery: a query parameter is malformed or out of range
	// (400); Field names the parameter.
	CodeInvalidQuery ErrorCode = "invalid_query"
	// CodeInvalidRequest: a request body is malformed or a field is invalid
	// (400); Field is the JSON field name.
	CodeInvalidRequest ErrorCode = "invalid_request"
	// CodeNotFound: unknown path, node or resource; a project the caller is
	// not a member of; an object of another project (404).
	CodeNotFound ErrorCode = "not_found"
	// CodeMethodNotAllowed: the path exists but not for this method (405).
	CodeMethodNotAllowed ErrorCode = "method_not_allowed"
	// CodeConflict: the request conflicts with the current state, e.g. the
	// email is taken, the ID exists, or it would remove the last owner
	// (409).
	CodeConflict ErrorCode = "conflict"
	// CodeUnsupportedMediaType: a mutating request's body is not
	// Content-Type application/json (415). Requiring JSON is part of the
	// CSRF defence: a cross-site form cannot send it without a preflight.
	CodeUnsupportedMediaType ErrorCode = "unsupported_media_type"
	// CodeRateLimited: too many requests; retry after the Retry-After
	// header (429).
	CodeRateLimited ErrorCode = "rate_limited"
	// CodeInternalError: an unexpected server failure (500).
	CodeInternalError ErrorCode = "internal_error"
	// CodeUnavailable: temporarily unable to serve, e.g. the database is
	// busy; retry after the Retry-After header (503).
	CodeUnavailable ErrorCode = "unavailable"
)

// HTTPStatus returns the HTTP status code that c is sent with. An unknown
// code maps to 500.
func (c ErrorCode) HTTPStatus() int {
	switch c {
	case CodeUnauthorized:
		return http.StatusUnauthorized
	case CodeForbidden, CodeForbiddenSource, CodeSourceCapExceeded, CodeReservedSource, CodeEmailUnverified, CodePlanLimitExceeded:
		return http.StatusForbidden
	case CodeInvalidBatch, CodeUnsupportedVersion, CodeInvalidQuery, CodeInvalidRequest:
		return http.StatusBadRequest
	case CodeBatchTooLarge:
		return http.StatusRequestEntityTooLarge
	case CodeUpgradeRequired:
		return http.StatusUpgradeRequired
	case CodeNotFound:
		return http.StatusNotFound
	case CodeMethodNotAllowed:
		return http.StatusMethodNotAllowed
	case CodeConflict:
		return http.StatusConflict
	case CodeUnsupportedMediaType:
		return http.StatusUnsupportedMediaType
	case CodeRateLimited:
		return http.StatusTooManyRequests
	case CodeUnavailable:
		return http.StatusServiceUnavailable
	}
	return http.StatusInternalServerError
}

// ErrorBody is the content of an ErrorResponse.
type ErrorBody struct {
	Code    ErrorCode `json:"code"`
	Message string    `json:"message"`
	// Field names the offending input (query parameter, request JSON field,
	// batch field path or source ID) when there is one; omitted otherwise.
	Field string `json:"field,omitempty"`
}

// ErrorResponse is the body of every 4xx and 5xx response:
// {"error":{"code","message","field"?}}.
type ErrorResponse struct {
	Error ErrorBody `json:"error"`
}

// MaxProtocolVersion bounds UpgradeRequiredError.MinProtocolVersion as a
// client reads it: a larger value is no protocol version a ZeroAggro
// receiver could name.
const MaxProtocolVersion = 1_000_000

// UpgradeRequiredError is the 426 body of CodeUpgradeRequired: the error
// envelope plus the oldest protocol version the receiver accepts
// (WriteUpgradeRequired, ADR 0002 §3):
// {"error":{...},"min_protocol_version":N}.
type UpgradeRequiredError struct {
	ErrorResponse
	// MinProtocolVersion is the oldest batch version the receiver accepts,
	// >= 1.
	MinProtocolVersion int `json:"min_protocol_version"`
}

// OldestAccepted is MinProtocolVersion if it is a plausible protocol
// version (1..MaxProtocolVersion), else 0 (unknown). A client reads the
// body of an untrusted answer, so it uses this instead of the raw field.
func (e UpgradeRequiredError) OldestAccepted() int {
	if e.MinProtocolVersion < 1 || e.MinProtocolVersion > MaxProtocolVersion {
		return 0
	}
	return e.MinProtocolVersion
}

// ParseOldestAccepted reads min_protocol_version from a 426
// upgrade_required body, a step apart from its envelope: a client decodes
// the ErrorResponse for the code first, so a malformed field never costs it
// the code. The result is OldestAccepted of a JSON integer, and 0 (unknown)
// for a field that is absent, null, a string, a fraction, an exponent, out
// of range, or in a body that is no JSON object (ADR 0002 §3).
func ParseOldestAccepted(body []byte) int {
	var f struct {
		V json.RawMessage `json:"min_protocol_version"`
	}
	if json.Unmarshal(body, &f) != nil {
		return 0
	}
	n, err := strconv.Atoi(string(f.V))
	if err != nil {
		return 0
	}
	return UpgradeRequiredError{MinProtocolVersion: n}.OldestAccepted()
}

// NewError builds an ErrorResponse.
func NewError(code ErrorCode, message, field string) ErrorResponse {
	return ErrorResponse{Error: ErrorBody{Code: code, Message: message, Field: field}}
}

// QueryError is returned by the Parse* helpers for a bad query parameter.
// Serve it as CodeInvalidQuery with Field = Param.
type QueryError struct {
	Param  string
	Reason string
}

func (e *QueryError) Error() string { return "api: query parameter " + e.Param + ": " + e.Reason }

// Response converts e to the error envelope.
func (e *QueryError) Response() ErrorResponse {
	return NewError(CodeInvalidQuery, e.Error(), e.Param)
}
