package release

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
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

const (
	maxRedirects = 5
	// requestTimeout bounds one API, feed or registry request.
	requestTimeout = time.Minute
	// artifactTimeout bounds one artifact download.
	artifactTimeout = 15 * time.Minute
	maxArtifactSize = 256 << 20
	maxAPIBody      = 1 << 20
	maxFeedBody     = 256 << 10
	// ciContext is the required status check; the context is
	// "ci / gate (push)" on main, so it is matched as ciContext or
	// ciContext + " (…)".
	ciContext = "ci / gate"
)

// secureClient returns a copy of base (or a client with connect, TLS and
// header timeouts) whose redirects stay on https and stop after
// maxRedirects hops.
func secureClient(base *http.Client) *http.Client {
	var c http.Client
	if base != nil {
		c = *base
	} else {
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.Proxy = nil // no proxy from the environment
		t.DialContext = (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext
		t.TLSHandshakeTimeout = 15 * time.Second
		t.ResponseHeaderTimeout = 30 * time.Second
		c.Transport = t
	}
	inner := c.CheckRedirect
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > maxRedirects {
			return fmt.Errorf("more than %d redirects", maxRedirects)
		}
		if req.URL.Scheme != "https" {
			return fmt.Errorf("redirect to non-https %s", req.URL.Redacted())
		}
		if inner != nil {
			return inner(req, via)
		}
		return nil
	}
	return &c
}

// httpStatusError is a non-200 answer.
type httpStatusError struct {
	url  string
	code int
}

func (e *httpStatusError) Error() string { return fmt.Sprintf("GET %s: HTTP %d", e.url, e.code) }

func isNotFound(err error) bool {
	var he *httpStatusError
	return errors.As(err, &he) && he.code == http.StatusNotFound
}

// basicAuth returns the Authorization header value for the configured
// Gitea credential, or "" when there is none. The token file is read on
// every use, so a rotated token needs no restart.
func (s *Signer) basicAuth() (string, error) {
	if s.cfg.GiteaUser == "" {
		return "", nil
	}
	tok, err := os.ReadFile(s.cfg.GiteaTokenFile)
	if err != nil {
		return "", fmt.Errorf("release: gitea token: %w", err)
	}
	t := strings.TrimSpace(string(tok))
	if t == "" || strings.ContainsAny(t, "\r\n") {
		return "", fmt.Errorf("release: gitea token file %s must hold one token", s.cfg.GiteaTokenFile)
	}
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(s.cfg.GiteaUser+":"+t)), nil
}

// giteaHeader returns request headers carrying the Gitea credential when
// rawURL is on the api_url host (nil otherwise).
func (s *Signer) giteaHeader(rawURL string) (http.Header, error) {
	if !sameHost(rawURL, s.cfg.APIURL) {
		return nil, nil
	}
	auth, err := s.basicAuth()
	if err != nil || auth == "" {
		return nil, err
	}
	return http.Header{"Authorization": {auth}}, nil
}

func sameHost(a, b string) bool {
	ua, err1 := url.Parse(a)
	ub, err2 := url.Parse(b)
	return err1 == nil && err2 == nil && ua.Scheme == "https" && ua.Host != "" && ua.Host == ub.Host
}

// getBody GETs an https URL and returns its 200 body, at most max bytes.
func (s *Signer) getBody(ctx context.Context, url string, max int64, header http.Header) ([]byte, http.Header, error) {
	if err := checkHTTPSURL(url); err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, nil, err
	}
	for k, v := range header {
		req.Header[k] = v
	}
	resp, err := s.http.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, resp.Header, &httpStatusError{url: url, code: resp.StatusCode}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return nil, nil, fmt.Errorf("GET %s: %w", url, err)
	}
	if int64(len(body)) > max {
		return nil, nil, fmt.Errorf("GET %s: body larger than %d bytes", url, max)
	}
	return body, resp.Header, nil
}

// checkHTTPSURL accepts any https URL with a host (query allowed).
func checkHTTPSURL(s string) error {
	if !strings.HasPrefix(s, "https://") || len(s) == len("https://") {
		return fmt.Errorf("release: %q is not an https URL", s)
	}
	return nil
}

// checkCI requires the commit's combined status to have a "ci / gate"
// context, all of them in state success.
func (s *Signer) checkCI(ctx context.Context, commit string) error {
	url := strings.TrimRight(s.cfg.APIURL, "/") + "/repos/" + s.cfg.Repo + "/commits/" + commit + "/status?limit=100"
	h, err := s.giteaHeader(url)
	if err != nil {
		return err
	}
	body, _, err := s.getBody(ctx, url, maxAPIBody, h)
	if err != nil {
		return fmt.Errorf("release: ci status: %w", err)
	}
	var combined struct {
		Statuses []struct {
			Context string `json:"context"`
			Status  string `json:"status"`
		} `json:"statuses"`
	}
	if err := json.Unmarshal(body, &combined); err != nil {
		return fmt.Errorf("release: ci status: %w", err)
	}
	found := false
	for _, st := range combined.Statuses {
		if st.Context != ciContext && !strings.HasPrefix(st.Context, ciContext+" (") {
			continue
		}
		found = true
		if st.Status != "success" {
			return fmt.Errorf("release: commit %s: %q is %q, not success", commit, st.Context, st.Status)
		}
	}
	if !found {
		return fmt.Errorf("release: commit %s has no %q status yet", commit, ciContext)
	}
	return nil
}

// hashArtifact downloads url (https, also every redirect) and returns the
// SHA-256 and size of what it served: 1 byte to 256 MiB, within
// artifactTimeout.
func (s *Signer) hashArtifact(ctx context.Context, url string) (string, int64, error) {
	if err := checkHTTPSURL(url); err != nil {
		return "", 0, err
	}
	auth, err := s.giteaHeader(url) // in case an artifact URL needs the read credential
	if err != nil {
		return "", 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, artifactTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", 0, err
	}
	for k, v := range auth {
		req.Header[k] = v
	}
	resp, err := s.http.Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("release: artifact: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", 0, fmt.Errorf("release: artifact missing: %w", &httpStatusError{url: url, code: resp.StatusCode})
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(resp.Body, maxArtifactSize+1))
	if err != nil {
		return "", 0, fmt.Errorf("release: artifact %s: %w", url, err)
	}
	switch {
	case n == 0:
		return "", 0, fmt.Errorf("release: artifact %s is empty", url)
	case n > maxArtifactSize:
		return "", 0, fmt.Errorf("release: artifact %s is larger than %d bytes", url, maxArtifactSize)
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}
