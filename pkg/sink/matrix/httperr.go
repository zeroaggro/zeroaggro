package matrix

// The generic HTTP error helpers of this package: a transport error without
// the URL, and the 429 hold. They mirror package discord's and move onto
// the shared package push (#145) once it is on main.

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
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
// token; it wraps the cause, so errors.Is(err, context.Canceled) and a
// blocked-address error's own classification keep working.
type transportError struct {
	op  Op
	msg string
	err error
}

func (e *transportError) Error() string { return "matrix: " + string(e.op) + ": " + e.msg }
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

// newTransportError strips the request URL (an *url.Error quotes it) and,
// as a defence in depth, any secret.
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

// capHold caps d at MaxRetryAfter; 0 or less means none.
func capHold(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	return min(d, MaxRetryAfter)
}

// parseRetryAfter parses a Retry-After header (whole seconds, or an HTTP
// date) relative to now, capped at MaxRetryAfter. 0 means none.
func parseRetryAfter(v string, now time.Time) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if s, err := strconv.ParseInt(v, 10, 64); err == nil {
		if s >= int64(MaxRetryAfter/time.Second) {
			return MaxRetryAfter
		}
		return capHold(time.Duration(s) * time.Second)
	}
	if t, err := http.ParseTime(v); err == nil {
		return capHold(t.Sub(now))
	}
	return 0
}
