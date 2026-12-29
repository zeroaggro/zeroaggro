package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/ratelimit"
)

// internalErrorBody is what WriteJSON sends when v cannot be encoded.
const internalErrorBody = `{"error":{"code":"internal_error","message":"internal error"}}` + "\n"

// WriteJSON writes v as JSON (one line, HTML characters escaped, trailing
// newline) with status and Content-Type application/json. If v cannot be
// encoded it writes 500 internal_error instead, so a client never gets a
// truncated body.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(v); err != nil {
		status = http.StatusInternalServerError
		buf.Reset()
		buf.WriteString(internalErrorBody)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// ErrorPayload is the body of an error response: an ErrorResponse, or a
// type that embeds one and adds detail fields (e.g. DeleteAccountConflict).
type ErrorPayload interface {
	// Envelope returns the error envelope; its code sets the HTTP status.
	Envelope() ErrorResponse
}

// Envelope returns e; it makes ErrorResponse, and every type embedding it,
// an ErrorPayload.
func (e ErrorResponse) Envelope() ErrorResponse { return e }

// WriteError writes the error envelope NewError(code, message, field) with
// code.HTTPStatus(). An empty field is omitted. To ask the client to wait,
// call SetRetryAfter first.
func WriteError(w http.ResponseWriter, code ErrorCode, message, field string) {
	WriteJSON(w, code.HTTPStatus(), NewError(code, message, field))
}

// WriteErrorPayload writes p, which may carry detail fields beside the
// envelope, with the HTTP status of its envelope's code.
func WriteErrorPayload(w http.ResponseWriter, p ErrorPayload) {
	WriteJSON(w, p.Envelope().Error.Code.HTTPStatus(), p)
}

// WriteQueryError answers a bad query parameter: a *QueryError (from the
// Parse* helpers) as invalid_query with Field = the parameter, any other
// error as invalid_query with its message and no field.
func WriteQueryError(w http.ResponseWriter, err error) {
	var qe *QueryError
	if errors.As(err, &qe) {
		WriteErrorPayload(w, qe.Response())
		return
	}
	WriteError(w, CodeInvalidQuery, err.Error(), "")
}

// UpgradeProtocol is the protocol name in the Upgrade header of a 426
// upgrade_required answer: "Upgrade: zeroaggro-protocol/<oldest accepted
// version>". The header is best effort only (RFC 9110 §7.8): it is hop by
// hop, so HTTP/2 and proxies drop it. UpgradeRequiredError.MinProtocolVersion
// in the body is what clients read.
const UpgradeProtocol = "zeroaggro-protocol"

// WriteUpgradeRequired answers a batch whose protocol version the receiver
// no longer accepts (protocol.ErrUpgradeRequired): 426 upgrade_required with
// Field "version", the body's min_protocol_version = minVersion (the oldest
// version the receiver accepts) and, best effort, the Upgrade header.
// Connection: upgrade is not sent: it is invalid on HTTP/2, and the agent
// never switches protocols.
func WriteUpgradeRequired(w http.ResponseWriter, message string, minVersion int) {
	w.Header().Set("Upgrade", UpgradeProtocol+"/"+strconv.Itoa(minVersion))
	WriteErrorPayload(w, UpgradeRequiredError{
		ErrorResponse:      NewError(CodeUpgradeRequired, message, "version"),
		MinProtocolVersion: minVersion,
	})
}

// SetRetryAfter sets the Retry-After header to d in whole seconds, rounded
// up, at least 1 (ratelimit.RetryAfter). Call it before WriteError, e.g.
// with rate_limited (429) or unavailable (503).
func SetRetryAfter(w http.ResponseWriter, d time.Duration) {
	w.Header().Set("Retry-After", strconv.Itoa(ratelimit.RetryAfter(d)))
}
