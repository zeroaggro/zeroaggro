package sink

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"os"

	"github.com/zeroaggro/zeroaggro/pkg/api"
)

// kindError is an error that knows its sink error kind. A wrapper that
// adds nothing to its cause's kind (a transport failure, say) returns ""
// so the cause decides.
type kindError interface {
	SinkErrorKind() api.SinkErrorKind
}

// ErrorKindOf reduces a sink call's error to its api.SinkErrorKind, the
// one classification the sinks API shows (status, test results). It is
// the only classifier: the error values of each kind (and of the cloud's
// SSRF guard, which public/ cannot import) say their kind through a
// SinkErrorKind() method, like the IsPermanent seam above.
//
//   - nil is api.SinkOK.
//   - The first error in err's tree, depth first and outermost first, whose
//     SinkErrorKind is not "" decides.
//   - Otherwise generic causes: a deadline or a network timeout is
//     timeout; a TLS handshake or certificate failure is tls_error; then
//     IsRateLimited is rate_limited and IsPermanent is rejected.
//   - Anything else (connection refused or reset, DNS, an unclassified
//     error) is unreachable.
func ErrorKindOf(err error) api.SinkErrorKind {
	if err == nil {
		return api.SinkOK
	}
	if k := walkKind(err); k != "" {
		return k
	}
	var (
		ne  net.Error
		cve *tls.CertificateVerificationError
		rhe tls.RecordHeaderError
		ae  tls.AlertError
		ua  x509.UnknownAuthorityError
		he  x509.HostnameError
		ci  x509.CertificateInvalidError
	)
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded),
		errors.As(err, &ne) && ne.Timeout():
		return api.SinkTimeout
	case errors.As(err, &cve), errors.As(err, &rhe), errors.As(err, &ae),
		errors.As(err, &ua), errors.As(err, &he), errors.As(err, &ci):
		return api.SinkTLSError
	case IsRateLimited(err):
		return api.SinkRateLimited
	case IsPermanent(err):
		return api.SinkRejected
	}
	return api.SinkUnreachable
}

// walkKind returns the first non-empty SinkErrorKind in err's tree (depth
// first, as errors.As walks it), or "".
func walkKind(err error) api.SinkErrorKind {
	for err != nil {
		if k, ok := err.(kindError); ok {
			if kind := k.SinkErrorKind(); kind != "" {
				return kind
			}
		}
		switch u := err.(type) {
		case interface{ Unwrap() error }:
			err = u.Unwrap()
		case interface{ Unwrap() []error }:
			for _, e := range u.Unwrap() {
				if kind := walkKind(e); kind != "" {
					return kind
				}
			}
			return ""
		default:
			return ""
		}
	}
	return ""
}
