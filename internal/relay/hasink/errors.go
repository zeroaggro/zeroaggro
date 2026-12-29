package hasink

import (
	"errors"

	"github.com/zeroaggro/zeroaggro/internal/relay/haclient"
	"github.com/zeroaggro/zeroaggro/pkg/api"
)

// Error is a failed sink call to Home Assistant. It wraps the client's
// *haclient.Error, whose text holds only our own words, HTTP status codes
// and sanitized error codes: never Home Assistant's message texts, close
// reasons or the token. It classifies itself for the helpers in package
// sink (IsPermanent, IsUnavailable, IsRateLimited) and for
// sink.ErrorKindOf.
type Error struct {
	// Op names the sink call ("open", "update", "resolve", "test").
	Op string
	// Kind is the sink error kind (see kindOf).
	Kind api.SinkErrorKind

	err error
}

func (e *Error) Error() string { return "home_assistant: " + e.Op + ": " + e.err.Error() }

// Unwrap returns the *haclient.Error.
func (e *Error) Unwrap() error { return e.err }

// SinkErrorKind implements the sink.ErrorKindOf seam.
func (e *Error) SinkErrorKind() api.SinkErrorKind { return e.Kind }

// IsPermanent reports a refusal that retrying never fixes: auth_failed,
// tls_error, not_found, rejected and invalid_config.
func (e *Error) IsPermanent() bool {
	switch e.Kind {
	case api.SinkAuthFailed, api.SinkTLSError, api.SinkNotFound, api.SinkRejected, api.SinkInvalidConfig:
		return true
	}
	return false
}

// IsUnavailable reports a failure of Home Assistant or the way to it:
// timeout, unreachable, rate_limited and server_error (every kind that is
// not permanent).
func (e *Error) IsUnavailable() bool { return !e.IsPermanent() }

// IsRateLimited reports an HTTP 429 on the upgrade.
func (e *Error) IsRateLimited() bool { return e.Kind == api.SinkRateLimited }

// answered reports whether Home Assistant answered the failed request
// (an error result with a code, an auth refusal) or it failed locally
// before anything was sent, as opposed to a transport failure, after
// which nobody knows what Home Assistant did.
func answered(err error) bool {
	var he *haclient.Error
	return errors.As(err, &he) && (he.Code != "" || he.Local)
}

// kindName returns err's sink error kind, or "unknown" if err is not an
// *Error.
func kindName(err error) api.SinkErrorKind {
	var e *Error
	if errors.As(err, &e) {
		return e.Kind
	}
	return "unknown"
}

// wrap turns err of a call into an *Error, or returns it unchanged if it
// is not a *haclient.Error (a local failure, left unclassified).
func wrap(op string, err error) error {
	var he *haclient.Error
	if err == nil || !errors.As(err, &he) {
		return err
	}
	return &Error{Op: op, Kind: kindOf(he), err: he}
}

// kindOf maps a client error to its sink error kind:
//
//   - a Local error (the request failed before it was sent: it could not
//     be encoded, or a service name is invalid) is invalid_config: Home
//     Assistant was not asked, and only a config or code change helps;
//   - auth, tls, timeout, unreachable, rate_limited, not_found and
//     server_error map one to one (a not_found that turned out to be a
//     starting Home Assistant has already become unreachable, see
//     Sink.call);
//   - rejected (invalid_format, service_validation_error) is rejected;
//   - protocol with Home Assistant's result code timeout (the service did
//     not answer in time) is timeout, so it is retried;
//   - other protocol errors are rejected when Home Assistant answered on purpose (a
//     redirect or another 3xx/4xx on the upgrade, or an error result with
//     an unknown code) and server_error otherwise (a reply the client
//     cannot use, an error result without a valid code).
func kindOf(e *haclient.Error) api.SinkErrorKind {
	if e.Local {
		return api.SinkInvalidConfig
	}
	switch e.Kind {
	case haclient.KindAuth:
		return api.SinkAuthFailed
	case haclient.KindTLS:
		return api.SinkTLSError
	case haclient.KindTimeout:
		return api.SinkTimeout
	case haclient.KindUnreachable:
		return api.SinkUnreachable
	case haclient.KindRateLimited:
		return api.SinkRateLimited
	case haclient.KindNotFound:
		return api.SinkNotFound
	case haclient.KindRejected:
		return api.SinkRejected
	case haclient.KindServerError:
		return api.SinkServerError
	}
	if e.Code == "timeout" {
		return api.SinkTimeout
	}
	if (e.Status >= 300 && e.Status < 500) || (e.Code != "" && e.Code != "invalid") {
		return api.SinkRejected
	}
	return api.SinkServerError
}
