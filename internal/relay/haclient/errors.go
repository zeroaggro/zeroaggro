package haclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"

	"github.com/coder/websocket"

	"github.com/zeroaggro/zeroaggro/internal/relay/collector"
)

// Kind says why a call to Home Assistant failed.
type Kind string

// Error kinds.
const (
	// KindAuth: the token was refused (auth_invalid, HTTP 401/403 on the
	// upgrade, or error code unauthorized).
	KindAuth Kind = "auth"
	// KindTLS: no acceptable TLS session.
	KindTLS Kind = "tls"
	// KindTimeout: the ctx deadline (or a network timeout) ended the call.
	KindTimeout Kind = "timeout"
	// KindUnreachable: no connection, the server closed it, ctx was
	// cancelled, or Home Assistant is not RUNNING (see CheckRunning).
	KindUnreachable Kind = "unreachable"
	// KindRateLimited: the upgrade was answered with HTTP 429.
	KindRateLimited Kind = "rate_limited"
	// KindNotFound: HTTP 404 on the upgrade, or error code not_found /
	// service_not_found.
	KindNotFound Kind = "not_found"
	// KindRejected: Home Assistant refused the request's content (error
	// code invalid_format / service_validation_error), or the caller passed
	// an invalid service name.
	KindRejected Kind = "rejected"
	// KindServerError: HTTP 5xx on the upgrade (Status is set), or error
	// code home_assistant_error / unknown_error (Status is 0).
	KindServerError Kind = "server_error"
	// KindProtocol: anything else the client cannot use (redirects, odd
	// messages, unknown error codes, oversized messages).
	KindProtocol Kind = "protocol"
)

// Error is a failed call to Home Assistant. Its text holds only our own
// words, the stage, HTTP status codes, sanitized error codes and the text
// of underlying net/TLS/ctx errors: never Home Assistant's message texts
// (they may echo the request), close reasons, response bodies or the
// token. It is safe to log.
type Error struct {
	Kind Kind
	// Stage is "connect", "authenticate" or the command type
	// ("get_config", "call_service", …).
	Stage string
	// Status is the HTTP status of a refused upgrade, else 0.
	Status int
	// Code is Home Assistant's error.code ("invalid" if it was missing or
	// not a short [a-z0-9_] code), set only for an error result.
	Code string
	// Local is set when the request failed here, before anything was sent
	// (it could not be encoded, or the service name is invalid): Home
	// Assistant was not asked, and retrying the same request cannot help.
	Local bool

	msg string
	err error
}

func (e *Error) Error() string { return e.msg }

// Unwrap returns the underlying net, TLS or ctx error, if any.
func (e *Error) Unwrap() error { return e.err }

func newErr(kind Kind, stage string, cause error, format string, args ...any) *Error {
	return &Error{Kind: kind, Stage: stage, msg: fmt.Sprintf(format, args...), err: cause}
}

// localErr is an Error of a request that failed before it was sent.
func localErr(kind Kind, stage string, format string, args ...any) *Error {
	e := newErr(kind, stage, nil, format, args...)
	e.Local = true
	return e
}

var codeRe = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)

// safeCode returns s if it is a short [a-z0-9_] code, else "invalid".
func safeCode(s string) string {
	if codeRe.MatchString(s) {
		return s
	}
	return "invalid"
}

// ctxKind is the kind of a call that ended because ctx is done.
func ctxKind(ctx context.Context) Kind {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return KindTimeout
	}
	return KindUnreachable
}

// netKind classifies a transport error: TLS, timeout, unreachable, or ""
// when it is none of these.
func netKind(err error) Kind {
	switch collector.Classify(err) {
	case collector.KindTLS:
		return KindTLS
	case collector.KindUnreachable:
		var ne net.Error
		if errors.Is(err, os.ErrDeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
			return KindTimeout
		}
		return KindUnreachable
	}
	return ""
}

// resultErr maps an error result of a command.
func resultErr(stage, code string) *Error {
	kind := KindProtocol
	switch code {
	case "unauthorized":
		e := newErr(KindAuth, stage, nil, "%s: the access token may not run this command (unauthorized)", stage)
		e.Code = code
		return e
	case "not_found", "service_not_found":
		kind = KindNotFound
	case "invalid_format", "service_validation_error":
		kind = KindRejected
	case "home_assistant_error", "unknown_error":
		kind = KindServerError
	}
	e := newErr(kind, stage, nil, "%s: Home Assistant answered error %s", stage, code)
	e.Code = code
	return e
}

func dialErr(ctx context.Context, origin string, resp *http.Response, err error) error {
	const stage = "connect"
	if ctx.Err() != nil {
		return newErr(ctxKind(ctx), stage, ctx.Err(), "%s to %s: %v", stage, origin, ctx.Err())
	}
	if errors.Is(err, websocket.ErrBadStatus) && resp != nil {
		code := resp.StatusCode
		var e *Error
		switch {
		case code == http.StatusUnauthorized || code == http.StatusForbidden:
			e = newErr(KindAuth, stage, nil, "%s to %s: upgrade refused (HTTP %d)", stage, origin, code)
		case code >= 500:
			e = newErr(KindServerError, stage, nil, "%s to %s: server error (HTTP %d)", stage, origin, code)
		case code >= 300 && code < 400:
			e = newErr(KindProtocol, stage, nil, "%s to %s: redirect (HTTP %d) not followed; check url", stage, origin, code)
		default:
			kind := KindProtocol
			switch code {
			case http.StatusTooManyRequests:
				kind = KindRateLimited
			case http.StatusNotFound:
				kind = KindNotFound
			}
			e = newErr(kind, stage, nil, "%s to %s: no WebSocket API here (HTTP %d); check url", stage, origin, code)
		}
		e.Status = code
		return e
	}
	if k := netKind(err); k != "" {
		return newErr(k, stage, err, "%s to %s: %v", stage, origin, err)
	}
	return newErr(KindProtocol, stage, nil, "%s to %s: WebSocket handshake failed", stage, origin)
}

// connErr classifies a failed read or write on the open connection.
func connErr(ctx context.Context, stage string, err error) error {
	if ctx.Err() != nil {
		return newErr(ctxKind(ctx), stage, ctx.Err(), "%s: %v", stage, ctx.Err())
	}
	if errors.Is(err, websocket.ErrMessageTooBig) {
		return newErr(KindProtocol, stage, nil, "%s: message larger than %d bytes", stage, MaxMessageBytes)
	}
	if st := websocket.CloseStatus(err); st != -1 {
		// The close reason is server text: only the status goes out.
		return newErr(KindUnreachable, stage, nil, "%s: connection closed by the server (status %d)", stage, int(st))
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) {
		return newErr(KindUnreachable, stage, nil, "%s: connection closed by the server", stage)
	}
	if k := netKind(err); k != "" {
		return newErr(k, stage, err, "%s: %v", stage, err)
	}
	return newErr(KindProtocol, stage, nil, "%s: invalid WebSocket frame", stage)
}
