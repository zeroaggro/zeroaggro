package collector

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/agent/config"
	"github.com/zeroaggro/zeroaggro/internal/agent/localnet"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// MaxJSONBody is the largest local JSON response the collector reads. A
// body of exactly MaxJSONBody bytes is accepted; one byte more fails the
// target.
const MaxJSONBody = 1 << 20

// maxJSONHeaderBytes caps the response headers of a local JSON endpoint.
const maxJSONHeaderBytes = 64 << 10

// jsonUserAgent identifies the agent to local JSON endpoints.
const jsonUserAgent = "zeroaggro-agent"

// NewLocalJSON returns the collector for one local JSON endpoint: one metric
// per configured mapping, named as configured, and an issue
// json:<name>:<metric> for each mapping with thresholds.
//
// Each round GETs cfg.URL within cfg.Timeout (body read included). Unless
// cfg.AllowNonLoopback is set, the connection is only made when every
// address the host resolves to is loopback, and it goes to one of those
// checked addresses, so DNS rebinding cannot reach another host. Proxy
// environment variables are ignored, redirects are refused, and bodies over
// MaxJSONBody fail.
//
// Paths are dotted: object keys and decimal array indexes ("worlds.0.tps").
// Only JSON numbers count, and they must be finite float64 values; bools,
// strings and null are type errors. Any failure (request, status, size,
// decode, a missing path or a bad value in any mapping) fails the whole
// target: no snapshot and no metrics, because partial data would resolve
// issues that are still open.
func NewLocalJSON(cfg config.LocalJSON) Collector {
	return newLocalJSON(cfg, net.DefaultResolver.LookupNetIP, (&net.Dialer{}).DialContext)
}

// lookupFunc resolves a host name like net.Resolver.LookupNetIP; tests fake it.
type lookupFunc func(ctx context.Context, network, host string) ([]netip.Addr, error)

// dialFunc dials like net.Dialer.DialContext; tests record it.
type dialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

func newLocalJSON(cfg config.LocalJSON, lookup lookupFunc, dial dialFunc) *jsonCollector {
	if cfg.Timeout <= 0 {
		cfg.Timeout = config.DefaultJSONTimeout
	}
	if !cfg.AllowNonLoopback {
		dial = loopbackDial(lookup, dial)
	}
	return &jsonCollector{cfg: cfg, display: config.RedactURL(cfg.URL), client: &http.Client{
		Transport: &http.Transport{
			Proxy:             nil, // never HTTP(S)_PROXY: the guard must see the real target
			DialContext:       dial,
			DisableKeepAlives: true,
			// No transparent gzip: the body cap then bounds the bytes on the
			// wire and the bytes decoded alike (no decompression bombs).
			DisableCompression:     true,
			MaxResponseHeaderBytes: maxJSONHeaderBytes,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return errRedirect },
	}}
}

var errRedirect = errors.New("redirects are not followed")

// loopbackDial wraps dial so that it only connects when every address host
// resolves to is loopback, and then dials those checked addresses directly
// (never the name again; IPv4-mapped addresses are dialed as IPv4). A literal
// IP is checked as is.
func loopbackDial(lookup lookupFunc, dial dialFunc) dialFunc {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		var ips []netip.Addr
		if ip, err := netip.ParseAddr(host); err == nil {
			ips = []netip.Addr{ip}
		} else if ips, err = lookup(ctx, "ip", host); err != nil {
			return nil, fmt.Errorf("resolve %s: %w", host, err)
		}
		if len(ips) == 0 {
			return nil, fmt.Errorf("resolve %s: no addresses", host)
		}
		for _, ip := range ips {
			if !localnet.IsLoopbackIP(ip) {
				return nil, fmt.Errorf("%s resolves to non-loopback address %s; set allow_non_loopback to permit it", host, ip)
			}
		}
		var errs []error
		for _, ip := range ips {
			conn, err := dial(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
			if err == nil {
				return conn, nil
			}
			errs = append(errs, err)
			if ctx.Err() != nil {
				break
			}
		}
		return nil, errors.Join(errs...)
	}
}

type jsonCollector struct {
	cfg config.LocalJSON
	// display is cfg.URL without credentials, query or fragment; only it
	// may appear in errors and issue details.
	display string
	client  *http.Client
}

func (c *jsonCollector) Name() string { return string(c.cfg.SourceID) }

func (c *jsonCollector) Collect(ctx context.Context, now time.Time) (Result, error) {
	doc, err := c.fetch(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("local json %s: %w", c.cfg.Name, err)
	}
	src := c.cfg.SourceID
	var issues []protocol.Observation
	metrics := make([]protocol.MetricSample, 0, len(c.cfg.Metrics))
	for _, m := range c.cfg.Metrics {
		v, err := lookupNumber(doc, m.Path)
		if err != nil {
			return Result{}, fmt.Errorf("local json %s: metric %s: %w", c.cfg.Name, m.Name, err)
		}
		metrics = append(metrics, metric(src, now, m.Name, v))
		issues = append(issues, thresholdIssue(
			stableKey("json:", c.cfg.Name+":"+m.Name),
			c.cfg.Name+" "+m.Name, v, optionalThresholds(m.Warn, m.Critical), formatNumber,
			fmt.Sprintf("JSON path %q of %s", m.Path, c.display))...)
	}
	return finish(src, now, issues, metrics)
}

// fetch GETs the target and decodes its body, all within the target timeout.
// Errors never include the body.
func (c *jsonCollector) fetch(ctx context.Context) (any, error) {
	ctx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.cfg.URL, nil)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", c.display, urlErrorCause(err))
	}
	req.Header.Set("User-Agent", jsonUserAgent)
	req.Header.Set("Accept", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		// url.Error repeats the full URL (query included); name the
		// redacted one instead.
		return nil, fmt.Errorf("GET %s: %w", c.display, urlErrorCause(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("HTTP status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxJSONBody+1))
	if err != nil {
		return nil, fmt.Errorf("read body: %w", err)
	}
	if len(body) > MaxJSONBody {
		return nil, fmt.Errorf("response body exceeds %d bytes", MaxJSONBody)
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("decode JSON: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("decode JSON: unexpected data after the top-level value")
	}
	return doc, nil
}

// urlErrorCause unwraps a *url.Error so its full URL is not repeated.
func urlErrorCause(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// lookupNumber walks a dotted path through doc (as decoded with UseNumber)
// and returns the finite number it ends at.
func lookupNumber(doc any, path string) (float64, error) {
	cur := doc
	for _, seg := range strings.Split(path, ".") {
		switch node := cur.(type) {
		case map[string]any:
			v, ok := node[seg]
			if !ok {
				return 0, fmt.Errorf("path %q: key %q not found", path, seg)
			}
			cur = v
		case []any:
			i, ok := arrayIndex(seg)
			if !ok {
				return 0, fmt.Errorf("path %q: %q is not an array index", path, seg)
			}
			if i >= len(node) {
				return 0, fmt.Errorf("path %q: index %d out of range (length %d)", path, i, len(node))
			}
			cur = node[i]
		default:
			return 0, fmt.Errorf("path %q: cannot descend into %s at %q", path, jsonType(cur), seg)
		}
	}
	n, ok := cur.(json.Number)
	if !ok {
		return 0, fmt.Errorf("path %q: value is %s, want a number", path, jsonType(cur))
	}
	v, err := strconv.ParseFloat(string(n), 64)
	if err != nil || math.IsInf(v, 0) || math.IsNaN(v) {
		return 0, fmt.Errorf("path %q: number is out of float64 range", path)
	}
	return v, nil
}

// arrayIndex parses a decimal array index: digits only, no sign.
func arrayIndex(seg string) (int, bool) {
	if seg == "" || strings.Trim(seg, "0123456789") != "" {
		return 0, false
	}
	i, err := strconv.Atoi(seg)
	return i, err == nil
}

// jsonType names a decoded JSON value's type for error messages, without its
// content.
func jsonType(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case bool:
		return "a bool"
	case string:
		return "a string"
	case json.Number:
		return "a number"
	case []any:
		return "an array"
	case map[string]any:
		return "an object"
	}
	return fmt.Sprintf("%T", v)
}
