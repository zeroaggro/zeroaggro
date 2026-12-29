package ingest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/api"
)

// Transport posts one JSON body to a receiver. Post returns nil on a 2xx
// response, a *HTTPError for any other status, and another error when no
// response arrived (network failure, timeout, cancelled ctx).
type Transport interface {
	Post(ctx context.Context, url, token string, body []byte) error
}

// HTTPError is a non-2xx receiver response.
type HTTPError struct {
	Status int
	// Code is the error code of an api.ErrorResponse body; empty when the
	// body is none (a proxy's error page, an older receiver).
	Code api.ErrorCode
	// RetryAfter is the parsed Retry-After header (0 when absent or invalid).
	RetryAfter time.Duration
	// MinVersion is the oldest protocol version the receiver accepts, from
	// the body of a 426 upgrade_required
	// (api.ParseOldestAccepted); 0 when absent or invalid.
	// The Upgrade header is never read.
	MinVersion int
	// Body is the start of the response body, for logs.
	Body string
}

// UpgradeRequired reports whether the receiver no longer accepts the
// agent's protocol version: 426 with code upgrade_required. A bare 426 (no
// such body) is an ordinary rejection, so a proxy cannot trigger the
// upgrade-required backoff by accident.
func (e *HTTPError) UpgradeRequired() bool {
	return e.Status == http.StatusUpgradeRequired && e.Code == api.CodeUpgradeRequired
}

// Is makes errors.Is(err, ErrUpgradeRequired) hold for an upgrade-required
// answer.
func (e *HTTPError) Is(target error) bool {
	return target == ErrUpgradeRequired && e.UpgradeRequired()
}

// IsUpgradeRequired reports whether err is (or wraps) a receiver's 426
// upgrade_required answer, or the client's refusal to send while waiting
// out its backoff (ErrUpgradeRequired).
func IsUpgradeRequired(err error) bool { return errors.Is(err, ErrUpgradeRequired) }

// OnlyUpgradeRequired reports whether every failure in err is
// upgrade-required (IsUpgradeRequired): unlike IsUpgradeRequired it is
// false for a join (errors.Join, several %w) that holds any other error
// beside one, such as a batch the fallback refused while the primary
// answered 426. False for nil.
func OnlyUpgradeRequired(err error) bool {
	switch {
	case err == nil:
		return false
	case err == ErrUpgradeRequired:
		return true
	}
	if x, ok := err.(interface{ Is(error) bool }); ok && x.Is(ErrUpgradeRequired) {
		return true
	}
	switch u := err.(type) {
	case interface{ Unwrap() []error }:
		errs := u.Unwrap()
		for _, e := range errs {
			if !OnlyUpgradeRequired(e) {
				return false
			}
		}
		return len(errs) > 0
	case interface{ Unwrap() error }:
		return OnlyUpgradeRequired(u.Unwrap())
	}
	return false
}

func (e *HTTPError) Error() string {
	msg := fmt.Sprintf("HTTP %d %s", e.Status, http.StatusText(e.Status))
	if e.Body != "" {
		msg += ": " + e.Body
	}
	return msg
}

// maxErrorBody is how much of a non-2xx response body is kept for logs.
const maxErrorBody = 512

// maxDrainBody is how much of any response body is read so the connection
// can be reused; anything longer is abandoned.
const maxDrainBody = 4 << 10

// HTTPTransport is the production Transport.
type HTTPTransport struct {
	client    *http.Client
	userAgent string
	// now is the agent clock (time.Now; tests replace it).
	now func() time.Time
	// onAck, if set, receives every 2xx answer's server time.
	onAck AckObserver
}

// AckObserver receives the receiver's clock from an accepted request:
// receiver is the request's origin (scheme://host[:port], no path, query
// or credentials), sent and received are the agent's clock right before the
// request and right after the answer arrived, server the answer's
// server_time (api.IngestAck). clockskew.Monitor.Observe is one.
type AckObserver func(receiver string, sent, received, server time.Time)

// NewHTTPTransport returns a Transport that identifies as
// "zeroaggro-agent/<version>" and gives every request at most timeout.
// Redirects are not followed: a 3xx is returned as an *HTTPError, so a
// misconfigured base URL shows up in the log instead of silently turning
// the POST into a GET or leaking the token to another host.
func NewHTTPTransport(version string, timeout time.Duration) *HTTPTransport {
	return NewProductTransport("zeroaggro-agent", version, timeout)
}

// NewProductTransport is NewHTTPTransport for another sender that reports
// like an agent (the host updater): it identifies as "<product>/<version>".
func NewProductTransport(product, version string, timeout time.Duration) *HTTPTransport {
	return &HTTPTransport{
		client: &http.Client{
			Timeout: timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		userAgent: product + "/" + version,
		now:       time.Now,
	}
}

// ObserveAcks makes t pass the server_time of every 2xx answer to fn. An
// answer without a usable server_time (an empty or non-JSON body, a zero or
// missing time: older receivers, proxies) is skipped silently. fn may be
// called concurrently and must not block. Call it before the first Post.
func (t *HTTPTransport) ObserveAcks(fn AckObserver) { t.onAck = fn }

// Post implements Transport.
func (t *HTTPTransport) Post(ctx context.Context, url, token string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", t.userAgent)
	sent := t.now()
	resp, err := t.client.Do(req)
	if err != nil {
		return err
	}
	received := t.now()
	defer resp.Body.Close()
	head, _ := io.ReadAll(io.LimitReader(resp.Body, maxDrainBody))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if t.onAck != nil {
			var ack api.IngestAck
			if json.Unmarshal(head, &ack) == nil && !ack.ServerTime.IsZero() {
				t.onAck(req.URL.Scheme+"://"+req.URL.Host, sent, received, ack.ServerTime)
			}
		}
		return nil
	}
	he := &HTTPError{
		Status:     resp.StatusCode,
		RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After"), time.Now()),
	}
	// Every error body decodes into its envelope first. The 426 body
	// (api.UpgradeRequiredError) adds the oldest accepted version, read as
	// its own step: a malformed min_protocol_version reads as 0 and never
	// costs the upgrade_required code. It comes from the body only: the
	// Upgrade header is hop by hop, and HTTP/2 and proxies drop it.
	var env api.ErrorResponse
	if json.Unmarshal(head, &env) == nil {
		he.Code = env.Error.Code
		if he.UpgradeRequired() {
			he.MinVersion = api.ParseOldestAccepted(head)
		}
	}
	if len(head) > maxErrorBody {
		head = head[:maxErrorBody]
	}
	he.Body = strings.ToValidUTF8(strings.TrimSpace(string(head)), "?")
	return he
}

// parseRetryAfter reads delay-seconds or an HTTP date. Invalid or past
// values give 0.
func parseRetryAfter(v string, now time.Time) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if secs, err := strconv.ParseInt(v, 10, 64); err == nil {
		if secs <= 0 {
			return 0
		}
		if secs > int64(time.Hour/time.Second) {
			secs = int64(time.Hour / time.Second)
		}
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := t.Sub(now); d > 0 {
			return d
		}
	}
	return 0
}
