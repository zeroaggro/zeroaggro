package slack

// The generic HTTP error parts of this package: the transport error and
// Retry-After parsing. They have nothing Slack-specific and move onto the
// shared package sink/push once that lands (issue #145); keep them small
// and keep Slack rules out of this file.

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/api"
)

// MaxRetryAfter caps the hold a 429 can ask for.
const MaxRetryAfter = time.Hour

// transportError is a failed round trip (connection refused or reset, DNS,
// TLS, timeout, a reply that could not be read). Its text has no URL and no
// secret; it wraps the cause, so errors.Is(err, context.Canceled) and a
// blocked-address error's own classification keep working.
type transportError struct {
	op  Op
	msg string
	err error
}

func (e *transportError) Error() string { return "slack: " + string(e.op) + ": " + e.msg }
func (e *transportError) Unwrap() error { return e.err }

// IsPermanent reports a certificate that does not verify, or a cause that
// is itself permanent (e.g. an address the SSRF guard blocks).
func (e *transportError) IsPermanent() bool {
	var perm interface{ IsPermanent() bool }
	if errors.As(e.err, &perm) && perm.IsPermanent() {
		return true
	}
	var (
		cve *tls.CertificateVerificationError
		ua  x509.UnknownAuthorityError
		he  x509.HostnameError
		ci  x509.CertificateInvalidError
	)
	return errors.As(e.err, &cve) || errors.As(e.err, &ua) || errors.As(e.err, &he) || errors.As(e.err, &ci)
}

// IsUnavailable reports every other transport failure; sink.IsUnavailable
// excludes a cancellation by the caller.
func (e *transportError) IsUnavailable() bool { return !e.IsPermanent() }

// SinkErrorKind is "": the cause decides (timeout, TLS, blocked address).
func (e *transportError) SinkErrorKind() api.SinkErrorKind { return "" }

// newTransportError strips the request URL (an *url.Error quotes it, and a
// webhook URL holds the secret in its path) and, as a defence in depth,
// every secret.
func newTransportError(op Op, err error, secrets ...string) error {
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		err = ue.Err
	}
	msg := err.Error()
	for _, s := range secrets {
		if s != "" {
			msg = strings.ReplaceAll(msg, s, "<redacted>")
		}
	}
	return &transportError{op: op, msg: msg, err: err}
}

// secondsHold turns a number of seconds into a hold, rounded up to the
// millisecond and capped at MaxRetryAfter. 0 means none.
func secondsHold(s float64) time.Duration {
	if math.IsNaN(s) || s <= 0 {
		return 0
	}
	if s >= MaxRetryAfter.Seconds() {
		return MaxRetryAfter
	}
	return time.Duration(math.Ceil(s*1000)) * time.Millisecond
}

// parseRetryAfter parses a Retry-After header (seconds, possibly with a
// fraction, or an HTTP date) relative to now, capped at MaxRetryAfter. 0
// means none.
func parseRetryAfter(v string, now time.Time) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if s, err := strconv.ParseFloat(v, 64); err == nil {
		return secondsHold(s)
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := t.Sub(now); d > 0 {
			return min(d, MaxRetryAfter)
		}
	}
	return 0
}
