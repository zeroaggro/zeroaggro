package update

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// DefaultFeedBaseURL is where the signed feed lives (ADR 0009); the channel
// envelope is <base>/<channel>.json. It is permanent: every released client
// asks here. The host only redirects to where the files are stored today.
const DefaultFeedBaseURL = "https://zeroaggro.com/feed/v1"

const (
	maxRedirects = 5
	// defaultRetryDelay is the pause before the one retry of a feed GET
	// that answered 404 or 5xx (a package file being replaced).
	defaultRetryDelay = 2 * time.Second
	// checkTimeout bounds one feed GET including its retry.
	checkTimeout = time.Minute
	// tempPattern names Download's temp files.
	tempPattern = ".zeroaggro-update-*"
	// downloadIdleTimeout aborts a download that receives no byte for this
	// long (also while waiting for the response headers).
	downloadIdleTimeout = time.Minute
	// A download may take downloadBaseTimeout plus one second per
	// downloadMinRate bytes of the signed size, so a server trickling bytes
	// cannot hold it forever either.
	downloadBaseTimeout = 10 * time.Minute
	downloadMinRate     = 32 << 10
)

// Options configures a Client.
type Options struct {
	// FeedBaseURL is the https base of the feed; empty means
	// DefaultFeedBaseURL.
	FeedBaseURL string
	// Channel is the channel to check. Required.
	Channel Channel
	// Keys are the trusted signing keys; nil means TrustedKeys(). A non-nil
	// empty slice trusts nothing, so every check fails.
	Keys []PublicKey
	// HTTPClient is used for every request; nil means a client with
	// connect, TLS and response-header timeouts. Its CheckRedirect is
	// wrapped (on a shallow copy) to enforce https on every hop.
	HTTPClient *http.Client
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// Client fetches and verifies the feed of one channel and downloads
// artifacts. It is safe for concurrent use; the caller owns the State.
type Client struct {
	feedURL    string
	channel    Channel
	keys       []PublicKey
	http       *http.Client
	now        func() time.Time
	retryDelay time.Duration
	idle       time.Duration // downloadIdleTimeout; tests shorten it
}

// NewClient validates opts and returns a Client.
func NewClient(opts Options) (*Client, error) {
	if !opts.Channel.Valid() {
		return nil, fmt.Errorf("update: unknown channel %q", opts.Channel)
	}
	base := opts.FeedBaseURL
	if base == "" {
		base = DefaultFeedBaseURL
	}
	if err := ValidateFeedBaseURL(base); err != nil {
		return nil, fmt.Errorf("update: feed base URL: %w", err)
	}
	keys := opts.Keys
	if keys == nil {
		keys = TrustedKeys()
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	return &Client{
		feedURL:    strings.TrimRight(base, "/") + "/" + string(opts.Channel) + ".json",
		channel:    opts.Channel,
		keys:       keys,
		http:       secureClient(opts.HTTPClient),
		now:        now,
		retryDelay: defaultRetryDelay,
		idle:       downloadIdleTimeout,
	}, nil
}

// ValidateFeedBaseURL reports whether s can serve as Options.FeedBaseURL:
// an absolute https URL with a host and without user info, query or
// fragment (the client appends "/<channel>.json" to it). Errors match
// ErrInsecureURL and never repeat s, which could carry credentials.
func ValidateFeedBaseURL(s string) error {
	u, err := url.Parse(s)
	switch {
	case err != nil:
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // url.Error repeats the raw URL
		}
		return fmt.Errorf("%w: not a valid URL: %v", ErrInsecureURL, err)
	case u.Scheme != "https":
		return fmt.Errorf("%w: must be an absolute https URL", ErrInsecureURL)
	case u.Hostname() == "":
		return fmt.Errorf("%w: must have a host", ErrInsecureURL)
	case u.User != nil:
		return fmt.Errorf("%w: must not contain user info", ErrInsecureURL)
	case u.RawQuery != "" || u.ForceQuery || u.Fragment != "":
		return fmt.Errorf("%w: must not have a query or fragment", ErrInsecureURL)
	}
	return nil
}

// drillRootCAs is nil in every release build: the default client then
// trusts the system roots. Only a build with the zeroaggro_drill tag
// (keys_drill.go, never used by a release workflow) sets it, so a local
// update drill can serve its feed with a throwaway CA.
var drillRootCAs *x509.CertPool

// secureClient returns a copy of base (or a default client) whose
// redirects stay on https and stop after maxRedirects hops.
func secureClient(base *http.Client) *http.Client {
	var c http.Client
	if base != nil {
		c = *base
	} else {
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.DialContext = (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext
		t.TLSHandshakeTimeout = 15 * time.Second
		t.ResponseHeaderTimeout = 30 * time.Second
		if drillRootCAs != nil {
			t.TLSClientConfig = &tls.Config{RootCAs: drillRootCAs, MinVersion: tls.VersionTLS12}
		}
		c.Transport = t
	}
	inner := c.CheckRedirect
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > maxRedirects {
			return fmt.Errorf("%w: more than %d redirects", ErrInsecureURL, maxRedirects)
		}
		if req.URL.Scheme != "https" {
			return fmt.Errorf("%w: redirect to %s", ErrInsecureURL, req.URL.Redacted())
		}
		if inner != nil {
			return inner(req, via)
		}
		return nil
	}
	return &c
}

// Check fetches <base>/<channel>.json and verifies it against prev with
// Verify (see there for the rules and errors). A 404 or 5xx answer is
// retried once after 2 s; any other non-200 status, or the retry failing
// too, yields an *HTTPError. A body over 256 KiB yields ErrTooLarge. On
// error the returned State is prev.
func (c *Client) Check(ctx context.Context, prev State) (Manifest, State, error) {
	man, st, _, err := c.CheckEnvelope(ctx, prev)
	return man, st, err
}

// CheckEnvelope is Check that also returns the envelope it verified, so a
// caller can hand exactly those bytes to another verifier (the host
// updater's staged binary verifies them again with its own keys). On error
// the envelope is nil.
func (c *Client) CheckEnvelope(ctx context.Context, prev State) (Manifest, State, []byte, error) {
	body, err := c.fetchFeed(ctx)
	if err != nil {
		return Manifest{}, prev, nil, err
	}
	man, st, err := Verify(body, c.channel, c.keys, prev, c.now())
	if err != nil {
		return man, st, nil, err
	}
	return man, st, body, nil
}

func (c *Client) fetchFeed(ctx context.Context) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	body, err := c.getFeed(ctx)
	var he *HTTPError
	if errors.As(err, &he) && (he.Status == http.StatusNotFound || he.Status >= 500) {
		t := time.NewTimer(c.retryDelay)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, fmt.Errorf("update: GET %s: %w", c.feedURL, ctx.Err())
		case <-t.C:
		}
		body, err = c.getFeed(ctx)
	}
	return body, err
}

func (c *Client) getFeed(ctx context.Context) ([]byte, error) {
	resp, err := c.get(ctx, c.feedURL)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &HTTPError{Status: resp.StatusCode, URL: c.feedURL}
	}
	if resp.ContentLength > maxEnvelopeSize {
		return nil, fmt.Errorf("%w: feed announces %d bytes, limit %d", ErrTooLarge, resp.ContentLength, maxEnvelopeSize)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxEnvelopeSize+1))
	if err != nil {
		return nil, fmt.Errorf("update: GET %s: %w", c.feedURL, err)
	}
	if len(body) > maxEnvelopeSize {
		return nil, fmt.Errorf("%w: feed is over %d bytes", ErrTooLarge, maxEnvelopeSize)
	}
	return body, nil
}

func (c *Client) get(ctx context.Context, url string) (*http.Response, error) {
	if err := validateHTTPS(url); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("update: GET %s: %w", url, err)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("update: GET %s: %w", url, err)
	}
	return resp, nil
}

// Download streams artifact a into a new private (0600) temp file in dir
// and returns its path once the file holds exactly a.Size bytes with
// SHA-256 a.SHA256 and has been synced. It checks the bytes against a, so
// pass an Artifact or a Tools entry taken from a manifest that Verify or
// Check accepted. Pick dir on the target's filesystem so the caller can
// rename the file into place atomically; the caller owns (and removes)
// the returned file.
//
// A download that receives no byte for a minute, or takes longer than 10
// minutes plus one second per 32 KiB of a.Size, is aborted with
// ErrDownloadTimeout.
//
// Errors: an invalid artifact (ErrInvalidManifest; a non-https URL also
// ErrInsecureURL), an insecure redirect (ErrInsecureURL), a non-200 status
// (*HTTPError), an announced or actual length other than a.Size
// (ErrSizeMismatch), more bytes than a.Size (ErrTooLarge), a wrong hash
// (ErrHashMismatch), ErrDownloadTimeout, or a transport, context or file
// error. On every error the temp file is removed, so Download never leaves
// a file that does not match a.
func (c *Client) Download(ctx context.Context, a Artifact, dir string) (path string, err error) {
	if err := a.validateDownload(); err != nil {
		return "", err
	}
	total := downloadBaseTimeout + time.Duration(a.Size/downloadMinRate)*time.Second
	ctx, cancelTotal := context.WithTimeoutCause(ctx, total,
		fmt.Errorf("%w: not done after %s", ErrDownloadTimeout, total))
	defer cancelTotal()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	idle := time.AfterFunc(c.idle, func() {
		cancel(fmt.Errorf("%w: no data for %s", ErrDownloadTimeout, c.idle))
	})
	defer idle.Stop()
	defer func() {
		// A read or dial cut off by our own deadlines reports a context
		// error; name the timeout instead. Any other error stays, with the
		// context's error added to its chain when the context is done
		// (net/http may report only the caller's cancel cause).
		if err == nil || ctx.Err() == nil {
			return
		}
		cause := context.Cause(ctx)
		switch {
		case errors.Is(cause, ErrDownloadTimeout) && (errors.Is(err, context.Canceled) ||
			errors.Is(err, context.DeadlineExceeded) || errors.Is(err, cause)):
			err = fmt.Errorf("update: download %s: %w", a.URL, cause)
		case !errors.Is(err, ctx.Err()):
			err = fmt.Errorf("%w (%w)", err, ctx.Err())
		}
	}()

	resp, err := c.get(ctx, a.URL)
	if err != nil {
		return "", err
	}
	idle.Reset(c.idle) // the idle window restarts once the headers are in
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", &HTTPError{Status: resp.StatusCode, URL: a.URL}
	}
	if resp.ContentLength >= 0 && resp.ContentLength != a.Size {
		return "", fmt.Errorf("%w: server announces %d bytes, want %d", ErrSizeMismatch, resp.ContentLength, a.Size)
	}
	f, err := os.CreateTemp(dir, tempPattern)
	if err != nil {
		return "", fmt.Errorf("update: download: %w", err)
	}
	name := f.Name()
	if err := writeVerified(f, idleReader{resp.Body, idle, c.idle}, a); err != nil {
		f.Close()
		os.Remove(name)
		return "", err
	}
	return name, nil
}

// idleReader restarts the idle timer whenever bytes arrive.
type idleReader struct {
	r     io.Reader
	timer *time.Timer
	d     time.Duration
}

func (r idleReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if n > 0 {
		r.timer.Reset(r.d)
	}
	return n, err
}

// writeVerified copies at most a.Size+1 bytes of r into f, checks length
// and hash, then syncs and closes f.
func writeVerified(f *os.File, r io.Reader, a Artifact) error {
	if err := f.Chmod(0o600); err != nil && !errors.Is(err, errors.ErrUnsupported) {
		return fmt.Errorf("update: download: %w", err)
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(r, a.Size+1))
	switch {
	case errors.Is(err, io.ErrUnexpectedEOF):
		return fmt.Errorf("%w: body ended after %d of %d bytes", ErrSizeMismatch, n, a.Size)
	case err != nil:
		return fmt.Errorf("update: download %s: %w", a.URL, err)
	case n > a.Size:
		return fmt.Errorf("%w: body is over %d bytes", ErrTooLarge, a.Size)
	case n < a.Size:
		return fmt.Errorf("%w: body has %d of %d bytes", ErrSizeMismatch, n, a.Size)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != a.SHA256 {
		return fmt.Errorf("%w: got %s, want %s", ErrHashMismatch, got, a.SHA256)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("update: download: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("update: download: %w", err)
	}
	return nil
}
