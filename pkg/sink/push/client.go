package push

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// RequestTimeout is the default bound of one request, response included.
const RequestTimeout = 10 * time.Second

// DefaultMaxResponseBytes is the default for ClientOptions.MaxResponseBytes.
const DefaultMaxResponseBytes = 4 << 10

// NoRedirects returns a shallow copy of c whose CheckRedirect refuses every
// redirect: a 3xx comes back as the response, and its Location is never
// followed. c itself is not changed; the copy shares its transport.
func NoRedirects(c *http.Client) *http.Client {
	cp := *c
	cp.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &cp
}

// ClientOptions configures a Client.
type ClientOptions struct {
	// Service names the sink kind in error texts ("ntfy"). Required.
	Service string
	// UserAgent is sent with every request; "" sends Go's default.
	UserAgent string
	// Timeout bounds one request, response included; 0 = RequestTimeout.
	Timeout time.Duration
	// MaxResponseBytes bounds how much of a response body is read; the
	// rest is dropped unread and Response.Truncated is set. A kind that
	// decodes its answer sets it above the largest answer the service can
	// give (Gotify echoes the whole message). 0 = DefaultMaxResponseBytes.
	MaxResponseBytes int64
	// Now returns the current time (for Retry-After dates); time.Now if
	// nil.
	Now func() time.Time
}

// Client sends the requests of one sink through a caller-supplied
// *http.Client that never follows redirects, bounds each request with a
// timeout and reads at most a few KiB of each answer. It is safe for
// concurrent use.
type Client struct {
	http      *http.Client
	service   string
	userAgent string
	timeout   time.Duration
	maxBody   int64
	now       func() time.Time
}

// NewClient returns a Client sending through NoRedirects(hc). hc is
// required: the caller decides the transport (the cloud's SSRF guard, the
// relay's LAN client); a nil Transport means http.DefaultTransport, which
// takes HTTP(S)_PROXY from the environment.
func NewClient(hc *http.Client, o ClientOptions) (*Client, error) {
	switch {
	case hc == nil:
		return nil, errors.New("push: http client is required")
	case o.Service == "":
		return nil, errors.New("push: service name is required")
	case o.Timeout < 0:
		return nil, errors.New("push: timeout must not be negative")
	case o.MaxResponseBytes < 0:
		return nil, errors.New("push: max response bytes must not be negative")
	}
	c := &Client{
		http:      NoRedirects(hc),
		service:   o.Service,
		userAgent: o.UserAgent,
		timeout:   o.Timeout,
		maxBody:   o.MaxResponseBytes,
		now:       o.Now,
	}
	if c.timeout == 0 {
		c.timeout = RequestTimeout
	}
	if c.maxBody == 0 {
		c.maxBody = DefaultMaxResponseBytes
	}
	if c.now == nil {
		c.now = time.Now
	}
	return c, nil
}

// Request is one request to send.
type Request struct {
	// Method is the HTTP method.
	Method string
	// URL is the absolute URL. It never appears in an error.
	URL string
	// Header holds extra headers (credentials, say). It never appears in
	// an error.
	Header http.Header
	// JSON, if not nil, is encoded as the body with Content-Type
	// application/json.
	JSON any
	// Form, if not nil, is encoded as the body with Content-Type
	// application/x-www-form-urlencoded. At most one of JSON and Form.
	Form url.Values
}

// Response is a service's answer.
type Response struct {
	// StatusCode is the HTTP status.
	StatusCode int
	// Body is the start of the body, at most MaxResponseBytes. Never put
	// it into an error text or a log.
	Body []byte
	// Truncated is set when the body was longer than MaxResponseBytes, so
	// Body is only its start. DecodeJSON refuses such a body.
	Truncated bool
}

// Do sends r and reads the answer. op names the call in error texts.
//
//   - A 2xx returns the response and nil.
//   - Any other status returns the response and an *HTTPError with
//     StatusCode set (and RetryAfter from a 429's Retry-After header), so
//     the caller can read the body and adjust the error.
//   - A transport failure (connection, DNS, TLS, timeout, a cancelled ctx)
//     returns nil and an *HTTPError wrapping the cause.
//   - A request that cannot be built or encoded returns nil and a plain
//     error: it never reached the service.
func (c *Client) Do(ctx context.Context, op string, r Request) (*Response, error) {
	var body io.Reader
	if r.JSON != nil && r.Form != nil {
		return nil, errors.New(c.service + ": " + op + ": request has both a JSON and a form body")
	}
	if r.Form != nil {
		body = strings.NewReader(r.Form.Encode())
	}
	if r.JSON != nil {
		b, err := json.Marshal(r.JSON)
		if err != nil {
			return nil, errors.New(c.service + ": " + op + ": encode request failed")
		}
		body = bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, r.Method, r.URL, body)
	if err != nil {
		return nil, errors.New(c.service + ": " + op + ": build request failed")
	}
	for k, vs := range r.Header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	switch {
	case r.JSON != nil:
		req.Header.Set("Content-Type", "application/json")
	case r.Form != nil:
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if c.userAgent != "" {
		req.Header.Set("User-Agent", c.userAgent)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, &HTTPError{Service: c.service, Op: op, Err: err}
	}
	defer resp.Body.Close()
	// One byte more than the limit tells a cut body from one that fits.
	b, err := io.ReadAll(io.LimitReader(resp.Body, c.maxBody+1))
	out := &Response{StatusCode: resp.StatusCode, Body: b}
	if int64(len(b)) > c.maxBody {
		out.Body, out.Truncated = b[:c.maxBody], true
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		e := &HTTPError{Service: c.service, Op: op, StatusCode: resp.StatusCode}
		if resp.StatusCode == http.StatusTooManyRequests {
			e.RetryAfter = ParseRetryAfter(resp.Header.Get("Retry-After"), c.now())
		}
		return out, e
	}
	if err != nil {
		// The 2xx body broke off: the request arrived, but its answer
		// cannot be trusted.
		return out, c.Unexpected(op, resp.StatusCode)
	}
	return out, nil
}

// DecodeJSON decodes a 2xx answer's body into v. A body that was cut off
// (Response.Truncated) or is not valid JSON for v is an unexpected answer
// (Unexpected), never a partly decoded value.
func (c *Client) DecodeJSON(op string, resp *Response, v any) error {
	if resp.Truncated || json.Unmarshal(resp.Body, v) != nil {
		return c.Unexpected(op, resp.StatusCode)
	}
	return nil
}

// Unexpected returns the *HTTPError for a 2xx answer that is not what the
// service promises (ErrUnexpectedResponse): not permanent, server_error.
func (c *Client) Unexpected(op string, status int) *HTTPError {
	return &HTTPError{Service: c.service, Op: op, StatusCode: status, Err: ErrUnexpectedResponse}
}
