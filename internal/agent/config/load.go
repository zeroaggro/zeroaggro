package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode"

	"go.yaml.in/yaml/v3"

	"github.com/zeroaggro/zeroaggro/internal/agent/localnet"
	"github.com/zeroaggro/zeroaggro/internal/updatepolicy"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// Load reads and resolves the config file at path. A missing hostname falls
// back to the OS hostname.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	cfg, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

// Parse decodes and resolves YAML config data. A missing hostname falls back
// to the OS hostname.
func Parse(data []byte) (*Config, error) {
	return parse(data, os.Hostname)
}

// parse is Parse with an injectable OS hostname lookup.
func parse(data []byte, osHostname func() (string, error)) (*Config, error) {
	var f file
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("config: %w", err)
	}
	// Further documents are an error unless they are empty (e.g. a trailing
	// "---"), which decode to a single null scalar.
	for {
		var extra yaml.Node
		err := dec.Decode(&extra)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil || !emptyDocument(&extra) {
			return nil, errors.New("config: the file must contain exactly one YAML document")
		}
	}
	r := resolver{}
	cfg := r.resolve(&f, osHostname)
	if r.err != nil {
		return nil, r.err
	}
	return cfg, nil
}

func emptyDocument(n *yaml.Node) bool {
	if len(n.Content) == 0 {
		return true
	}
	c := n.Content[0]
	return len(n.Content) == 1 && c.Kind == yaml.ScalarNode && c.Tag == "!!null" && c.Value == ""
}

// duration is a YAML duration string such as "60s" or "5m".
type duration struct {
	d   time.Duration
	set bool
}

func (d *duration) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.ScalarNode || n.Tag == "!!int" || n.Tag == "!!float" {
		return fmt.Errorf("line %d: must be a duration string such as \"60s\" or \"5m\"", n.Line)
	}
	v, err := time.ParseDuration(n.Value)
	if err != nil {
		return fmt.Errorf("line %d: must be a duration string such as \"60s\" or \"5m\": %v", n.Line, err)
	}
	d.d, d.set = v, true
	return nil
}

// ptr is the configured duration, or nil when it is unset.
func (d duration) ptr() *time.Duration {
	if !d.set {
		return nil
	}
	return &d.d
}

// file mirrors the YAML layout. Pointers distinguish "unset" from zero.
type file struct {
	PrimaryURL            string       `yaml:"primary_url"`
	PrimaryToken          string       `yaml:"primary_token"`
	FallbackURL           string       `yaml:"fallback_url"`
	FallbackToken         string       `yaml:"fallback_token"`
	Hostname              string       `yaml:"hostname"`
	HeartbeatInterval     duration     `yaml:"heartbeat_interval"`
	CollectInterval       duration     `yaml:"collect_interval"`
	RecoveryProbeInterval duration     `yaml:"recovery_probe_interval"`
	CPU                   cpuFile      `yaml:"cpu"`
	Memory                percentFile  `yaml:"memory"`
	Disk                  diskFile     `yaml:"disk"`
	Clock                 clockFile    `yaml:"clock"`
	Folders               []folderFile `yaml:"folders"`
	LocalJSON             []jsonFile   `yaml:"local_json"`
	Update                updateFile   `yaml:"update"`
}

type updateFile struct {
	Mode            string   `yaml:"mode"`
	Channel         string   `yaml:"channel"`
	Window          string   `yaml:"window"`
	CheckInterval   duration `yaml:"check_interval"`
	RollbackTimeout duration `yaml:"rollback_timeout"`
	FeedURL         string   `yaml:"feed_url"`
	StateDir        string   `yaml:"state_dir"`
}

type percentFile struct {
	Enabled         *bool    `yaml:"enabled"`
	SourceID        string   `yaml:"source_id"`
	WarnPercent     *float64 `yaml:"warn_percent"`
	CriticalPercent *float64 `yaml:"critical_percent"`
}

type cpuFile struct {
	percentFile `yaml:",inline"`
	PerCore     *bool `yaml:"per_core"`
}

type clockFile struct {
	SourceID string `yaml:"source_id"`
}

type diskFile struct {
	percentFile    `yaml:",inline"`
	Mounts         []mountFile `yaml:"mounts"`
	IncludeFSTypes []string    `yaml:"include_fstypes"`
}

type mountFile struct {
	Path            string   `yaml:"path"`
	WarnPercent     *float64 `yaml:"warn_percent"`
	CriticalPercent *float64 `yaml:"critical_percent"`
}

type folderFile struct {
	Name          string   `yaml:"name"`
	Path          string   `yaml:"path"`
	SourceID      string   `yaml:"source_id"`
	WarnBytes     int64    `yaml:"warn_bytes"`
	CriticalBytes int64    `yaml:"critical_bytes"`
	Timeout       duration `yaml:"timeout"`
	MaxDepth      int      `yaml:"max_depth"`
}

type jsonFile struct {
	Name             string           `yaml:"name"`
	URL              string           `yaml:"url"`
	SourceID         string           `yaml:"source_id"`
	Timeout          duration         `yaml:"timeout"`
	AllowNonLoopback bool             `yaml:"allow_non_loopback"`
	Metrics          []jsonMetricFile `yaml:"metrics"`
}

type jsonMetricFile struct {
	Name     string   `yaml:"name"`
	Path     string   `yaml:"path"`
	Warn     *float64 `yaml:"warn"`
	Critical *float64 `yaml:"critical"`
}

// resolver accumulates the first validation error.
type resolver struct{ err error }

func (r *resolver) fail(field, format string, args ...any) {
	if r.err == nil {
		r.err = fmt.Errorf("config: %s: %s", field, fmt.Sprintf(format, args...))
	}
}

func (r *resolver) resolve(f *file, osHostname func() (string, error)) *Config {
	cfg := &Config{}
	cfg.Primary = r.endpoint("primary_url", f.PrimaryURL, "primary_token", f.PrimaryToken, true)
	switch {
	case f.FallbackURL != "":
		tok := f.FallbackToken
		if tok == "" {
			tok = f.PrimaryToken
		}
		cfg.Fallback = r.endpoint("fallback_url", f.FallbackURL, "fallback_token", tok, false)
		if sameEndpoint(cfg.Fallback.URL, cfg.Primary.URL) {
			r.fail("fallback_url", "must differ from primary_url")
		}
	case f.FallbackToken != "":
		r.fail("fallback_token", "is set but fallback_url is not")
	}

	cfg.Hostname, cfg.HostSlug = r.hostname(f.Hostname, osHostname)

	cfg.HeartbeatInterval = r.interval("heartbeat_interval", f.HeartbeatInterval, DefaultInterval)
	if cfg.HeartbeatInterval%time.Second != 0 {
		r.fail("heartbeat_interval", "must be a whole number of seconds, got %s", cfg.HeartbeatInterval)
	}
	cfg.CollectInterval = r.interval("collect_interval", f.CollectInterval, DefaultInterval)
	cfg.RecoveryProbeInterval = r.interval("recovery_probe_interval", f.RecoveryProbeInterval, protocol.DefaultRecoveryProbeInterval)

	cfg.CPU = r.cpu(f.CPU, cfg.HostSlug)
	cfg.Memory = r.percent("memory", f.Memory, cfg.HostSlug, DefaultUsageWarn, DefaultUsageCritical)
	cfg.Disk = r.disk(f.Disk, cfg.HostSlug)
	cfg.Clock = ClockCollector{SourceID: r.sourceID("clock.source_id", f.Clock.SourceID, cfg.HostSlug, "clock")}
	cfg.Folders = r.folders(f.Folders, cfg.HostSlug)
	cfg.LocalJSON = r.localJSON(f.LocalJSON, cfg.HostSlug)
	cfg.Update = r.update(f.Update)

	r.checkSourceIDs(cfg)
	return cfg
}

// sameEndpoint reports whether two base URLs address the same receiver:
// scheme and host compared case-insensitively, default ports normalised,
// path compared exactly.
func sameEndpoint(a, b string) bool {
	ua, errA := url.Parse(a)
	ub, errB := url.Parse(b)
	if errA != nil || errB != nil {
		return a == b
	}
	port := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		if strings.EqualFold(u.Scheme, "https") {
			return "443"
		}
		return "80"
	}
	return strings.EqualFold(ua.Scheme, ub.Scheme) && strings.EqualFold(ua.Hostname(), ub.Hostname()) &&
		port(ua) == port(ub) && ua.Path == ub.Path
}

func (r *resolver) endpoint(urlField, raw, tokenField, token string, required bool) Endpoint {
	if raw == "" {
		if required {
			r.fail(urlField, "is required")
		}
		return Endpoint{}
	}
	u, err := url.Parse(raw)
	switch {
	case err != nil:
		r.fail(urlField, "is not a valid URL: %v", urlParseReason(err))
	case u.Scheme != "http" && u.Scheme != "https":
		r.fail(urlField, "must be an absolute http or https URL, got %q", raw)
	case u.Host == "":
		r.fail(urlField, "must have a host, got %q", raw)
	case u.User != nil:
		r.fail(urlField, "must not contain credentials; use %s", tokenField)
	case u.RawQuery != "" || u.Fragment != "":
		r.fail(urlField, "must not have a query or fragment, got %q", raw)
	}
	if token == "" {
		r.fail(tokenField, "is required")
	} else if strings.ContainsFunc(token, func(c rune) bool { return unicode.IsSpace(c) || unicode.IsControl(c) }) {
		r.fail(tokenField, "must not contain whitespace or control characters")
	}
	return Endpoint{URL: strings.TrimRight(raw, "/"), Token: token}
}

func (r *resolver) hostname(configured string, osHostname func() (string, error)) (string, string) {
	name := configured
	field := "hostname"
	if name == "" {
		h, err := osHostname()
		if err != nil {
			r.fail(field, "is not set and the OS hostname is unavailable (%v); set hostname", err)
			return "", ""
		}
		name = h
		field = "hostname (from the OS)"
	}
	switch {
	case strings.TrimSpace(name) == "":
		r.fail(field, "must not be blank; set hostname")
	case len(name) > protocol.MaxHeartbeatFieldLen:
		r.fail(field, "must be at most %d bytes", protocol.MaxHeartbeatFieldLen)
	case strings.ContainsFunc(name, unicode.IsControl):
		r.fail(field, "must not contain control characters")
	}
	return name, SanitizeHost(name)
}

// SanitizeHost maps a hostname to one source-ID path segment: every byte
// outside [A-Za-z0-9_.-] becomes '-' ('/' included, so the host is a single
// segment), a result made only of dots becomes dashes (no "." or ".."
// segment), and it is truncated to MaxHostSlugLen bytes. Two hostnames that
// share a long prefix can therefore collide; set hostname to tell them apart.
func SanitizeHost(s string) string {
	b := []byte(s)
	if len(b) > MaxHostSlugLen {
		b = b[:MaxHostSlugLen]
	}
	dotsOnly := true
	for i, c := range b {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			c == '_' || c == '.' || c == '-') {
			b[i] = '-'
		}
		if b[i] != '.' {
			dotsOnly = false
		}
	}
	if dotsOnly {
		for i := range b {
			b[i] = '-'
		}
	}
	return string(b)
}

// Slug maps a name or mount path to a metric-name slug: lowercase
// [a-z0-9_], other runs become a single '_', trimmed. An empty result
// (e.g. "/") is "root"; a slug starting with a digit gets a leading "n".
// "/" -> "root", `C:\` -> "c", "/var/lib" -> "var_lib".
func Slug(s string) string {
	var b strings.Builder
	sep := false
	for _, c := range strings.ToLower(s) {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			if sep && b.Len() > 0 {
				b.WriteByte('_')
			}
			b.WriteRune(c)
			sep = false
		} else {
			sep = true
		}
	}
	out := b.String()
	if out == "" {
		return "root"
	}
	if out[0] >= '0' && out[0] <= '9' {
		out = "n" + out
	}
	return out
}

func (r *resolver) interval(field string, d duration, def time.Duration) time.Duration {
	return r.bounded(field, d, def, MinInterval, MaxInterval)
}

func (r *resolver) sourceID(field, explicit, host, suffix string) protocol.SourceID {
	id := explicit
	if id == "" {
		id = host + "/" + suffix
	}
	if err := protocol.SourceID(id).Validate(); err != nil {
		if explicit == "" {
			r.fail(field, "default source ID %q is invalid (%v); set hostname or %s", id, err, field)
		} else {
			r.fail(field, "%q is invalid: %v", id, err)
		}
	}
	return protocol.SourceID(id)
}

func (r *resolver) thresholds(field string, warn, crit *float64, defWarn, defCrit float64) (float64, float64) {
	w, c := defWarn, defCrit
	if warn != nil {
		w = *warn
	}
	if crit != nil {
		c = *crit
	}
	for _, v := range []struct {
		name string
		val  float64
	}{{"warn_percent", w}, {"critical_percent", c}} {
		if math.IsNaN(v.val) || v.val < 0 || v.val > 100 {
			r.fail(field+"."+v.name, "must be between 0 and 100, got %v", v.val)
		}
	}
	if w > c {
		r.fail(field, "warn_percent (%v) must not exceed critical_percent (%v)", w, c)
	}
	return w, c
}

func (r *resolver) percent(field string, p percentFile, host string, defWarn, defCrit float64) PercentCollector {
	out := PercentCollector{Enabled: p.Enabled == nil || *p.Enabled}
	out.Warn, out.Critical = r.thresholds(field, p.WarnPercent, p.CriticalPercent, defWarn, defCrit)
	if out.Enabled {
		out.SourceID = r.sourceID(field+".source_id", p.SourceID, host, field)
	}
	return out
}

func (r *resolver) cpu(c cpuFile, host string) CPUCollector {
	pc := r.percent("cpu", c.percentFile, host, DefaultUsageWarn, DefaultUsageCritical)
	return CPUCollector{
		Enabled:  pc.Enabled,
		SourceID: pc.SourceID,
		Warn:     pc.Warn,
		Critical: pc.Critical,
		PerCore:  c.PerCore == nil || *c.PerCore,
	}
}

func (r *resolver) disk(d diskFile, host string) DiskCollector {
	pc := r.percent("disk", d.percentFile, host, DefaultDiskWarn, DefaultDiskCritical)
	out := DiskCollector{Enabled: pc.Enabled, SourceID: pc.SourceID, Warn: pc.Warn, Critical: pc.Critical}
	paths := map[string]bool{}
	slugs := map[string]string{}
	for i, m := range d.Mounts {
		field := fmt.Sprintf("disk.mounts[%d]", i)
		if m.Path == "" {
			r.fail(field+".path", "is required")
			continue
		}
		if paths[m.Path] {
			r.fail(field+".path", "duplicate mount %q", m.Path)
		}
		paths[m.Path] = true
		slug := DiskSlug(m.Path)
		// DiskSlug hashes every path it cannot map losslessly, so this only
		// catches a hash collision or two spellings of one Windows drive
		// root (`C:\` and `c:\` are both "c").
		if prev, ok := slugs[slug]; ok && prev != m.Path {
			r.fail(field+".path", "mount %q and %q both map to metric slug %q", prev, m.Path, slug)
		}
		slugs[slug] = m.Path
		r.metricName(field+".path", "disk_"+slug+"_usage_percent")
		w, c := r.thresholds(field, m.WarnPercent, m.CriticalPercent, out.Warn, out.Critical)
		out.Mounts = append(out.Mounts, DiskMount{Path: m.Path, Slug: slug, Warn: w, Critical: c})
	}
	for i, t := range d.IncludeFSTypes {
		if strings.TrimSpace(t) == "" {
			r.fail(fmt.Sprintf("disk.include_fstypes[%d]", i), "must not be empty")
		}
	}
	out.IncludeFSTypes = d.IncludeFSTypes
	return out
}

// name checks a folder or local_json name, which becomes one source-ID
// segment: 1..MaxNameLen bytes of [A-Za-z0-9_.-], not only dots.
func (r *resolver) name(field, s string, seen map[string]bool) {
	if s == "" {
		r.fail(field, "is required")
		return
	}
	if len(s) > MaxNameLen {
		r.fail(field, "must be at most %d bytes", MaxNameLen)
	}
	if strings.Trim(s, ".") == "" {
		r.fail(field, "%q must not consist only of dots", s)
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == '-') {
			r.fail(field, "%q must only contain [A-Za-z0-9_.-]", s)
			break
		}
	}
	if seen[s] {
		r.fail(field, "duplicate name %q", s)
	}
	seen[s] = true
}

func (r *resolver) timeout(field string, d duration, def, max time.Duration) time.Duration {
	if !d.set {
		return def
	}
	if d.d <= 0 || d.d > max {
		r.fail(field, "must be greater than 0 and at most %s, got %s", max, d.d)
	}
	return d.d
}

func (r *resolver) folders(in []folderFile, host string) []Folder {
	var out []Folder
	names := map[string]bool{}
	slugs := map[string]string{}
	for i, f := range in {
		field := fmt.Sprintf("folders[%d]", i)
		r.name(field+".name", f.Name, names)
		if f.Path == "" {
			r.fail(field+".path", "is required")
		}
		slug := Slug(f.Name)
		if prev, ok := slugs[slug]; ok && prev != f.Name {
			r.fail(field+".name", "folders %q and %q both map to metric slug %q", prev, f.Name, slug)
		}
		slugs[slug] = f.Name
		r.metricName(field+".name", "folder_"+slug+"_size_bytes")
		if f.WarnBytes < 0 || f.CriticalBytes < 0 {
			r.fail(field, "warn_bytes and critical_bytes must not be negative")
		}
		if f.WarnBytes > 0 && f.CriticalBytes > 0 && f.WarnBytes > f.CriticalBytes {
			r.fail(field, "warn_bytes (%d) must not exceed critical_bytes (%d)", f.WarnBytes, f.CriticalBytes)
		}
		if f.MaxDepth < 0 {
			r.fail(field+".max_depth", "must not be negative")
		}
		out = append(out, Folder{
			Name:          f.Name,
			Path:          f.Path,
			SourceID:      r.sourceID(field+".source_id", f.SourceID, host, "folder/"+f.Name),
			Slug:          slug,
			WarnBytes:     f.WarnBytes,
			CriticalBytes: f.CriticalBytes,
			Timeout:       r.timeout(field+".timeout", f.Timeout, DefaultFolderTimeout, MaxInterval),
			MaxDepth:      f.MaxDepth,
		})
	}
	return out
}

func (r *resolver) localJSON(in []jsonFile, host string) []LocalJSON {
	var out []LocalJSON
	names := map[string]bool{}
	for i, j := range in {
		field := fmt.Sprintf("local_json[%d]", i)
		r.name(field+".name", j.Name, names)
		r.jsonURL(field+".url", j.URL, j.AllowNonLoopback)
		if len(j.Metrics) == 0 {
			r.fail(field+".metrics", "must list at least one metric")
		}
		if len(j.Metrics) > protocol.MaxObservationsPerSnapshot {
			// Each thresholded mapping is one issue in the target's snapshot.
			r.fail(field+".metrics", "must list at most %d metrics", protocol.MaxObservationsPerSnapshot)
		}
		lj := LocalJSON{
			Name:             j.Name,
			URL:              j.URL,
			SourceID:         r.sourceID(field+".source_id", j.SourceID, host, "json/"+j.Name),
			Timeout:          r.timeout(field+".timeout", j.Timeout, DefaultJSONTimeout, MaxJSONTimeout),
			AllowNonLoopback: j.AllowNonLoopback,
		}
		metricNames := map[string]bool{}
		for k, m := range j.Metrics {
			mf := fmt.Sprintf("%s.metrics[%d]", field, k)
			r.metricName(mf+".name", m.Name)
			if metricNames[m.Name] {
				r.fail(mf+".name", "duplicate metric name %q", m.Name)
			}
			metricNames[m.Name] = true
			r.jsonPath(mf+".path", m.Path)
			for _, v := range []*float64{m.Warn, m.Critical} {
				if v != nil && (math.IsNaN(*v) || math.IsInf(*v, 0)) {
					r.fail(mf, "warn and critical must be finite")
				}
			}
			if m.Warn != nil && m.Critical != nil && *m.Warn > *m.Critical {
				r.fail(mf, "warn (%v) must not exceed critical (%v)", *m.Warn, *m.Critical)
			}
			lj.Metrics = append(lj.Metrics, JSONMetric{Name: m.Name, Path: m.Path, Warn: m.Warn, Critical: m.Critical})
		}
		out = append(out, lj)
	}
	return out
}

func (r *resolver) jsonURL(field, raw string, allowNonLoopback bool) {
	if raw == "" {
		r.fail(field, "is required")
		return
	}
	u, err := url.Parse(raw)
	switch {
	case err != nil:
		r.fail(field, "is not a valid URL: %v", urlParseReason(err))
		return
	case u.User != nil:
		// Never accept credentials here: the URL appears in logs and errors, so this
		// check runs before any message that echoes it.
		r.fail(field, "must not contain credentials (user:password@)")
		return
	case u.Scheme != "http" && u.Scheme != "https":
		r.fail(field, "must be an absolute http or https URL, got %q", raw)
		return
	case u.Host == "" || u.Hostname() == "":
		r.fail(field, "must have a host, got %q", raw)
		return
	}
	if err := checkLocalTarget(u, allowNonLoopback); err != nil {
		r.fail(field, "%v", err)
	}
}

// urlParseReason is the reason url.Parse rejected a URL, without the URL
// itself: url.Error repeats the raw string, which may carry a password
// (http://user:pw@host:bad/) or a query secret.
func urlParseReason(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// RedactURL is rawURL without userinfo, query and fragment
// (scheme://host[:port]/path), for logs and issue details. A URL that does not
// parse becomes "<invalid URL>".
func RedactURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "<invalid URL>"
	}
	return (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path, RawPath: u.RawPath}).String()
}

// checkLocalTarget enforces the loopback-only allowlist at load time: unless
// allowNonLoopback is set, the host must be a literal loopback IP or
// "localhost" (localnet.IsLoopbackHost). The local JSON collector checks the
// resolved addresses again when it dials.
func checkLocalTarget(u *url.URL, allowNonLoopback bool) error {
	if allowNonLoopback || localnet.IsLoopbackHost(u.Hostname()) {
		return nil
	}
	return fmt.Errorf("host %q is not loopback; only 127.0.0.0/8, ::1 and localhost are allowed unless the target sets allow_non_loopback: true", u.Hostname())
}

// UnitSuffixes are the metric-name unit suffixes the protocol defines.
var UnitSuffixes = []string{"_percent", "_bytes", "_seconds", "_count"}

func (r *resolver) metricName(field, name string) {
	probe := protocol.MetricSample{Time: time.Unix(0, 0), SourceID: "probe", MetricName: name}
	if err := probe.Validate(); err != nil {
		r.fail(field, "metric name %q is invalid: %v", name, err)
		return
	}
	for _, s := range UnitSuffixes {
		if strings.HasSuffix(name, s) && len(name) > len(s) {
			return
		}
	}
	r.fail(field, "metric name %q must end with a unit suffix (%s)", name, strings.Join(UnitSuffixes, ", "))
}

func (r *resolver) jsonPath(field, p string) {
	if p == "" {
		r.fail(field, "is required")
		return
	}
	for _, seg := range strings.Split(p, ".") {
		if seg == "" {
			r.fail(field, "%q must be a dotted path without empty segments, e.g. \"players.online\"", p)
			return
		}
	}
}

func (r *resolver) update(f updateFile) Update {
	out, err := updatepolicy.Values{
		Mode: f.Mode, Channel: f.Channel, Window: f.Window,
		CheckInterval: f.CheckInterval.ptr(), RollbackTimeout: f.RollbackTimeout.ptr(),
		FeedURL: f.FeedURL, StateDir: f.StateDir,
	}.Resolve()
	if err != nil {
		r.fail("update."+err.Field, "%s", err.Reason)
	}
	return out
}

// bounded resolves an optional duration in [min, max].
func (r *resolver) bounded(field string, d duration, def, min, max time.Duration) time.Duration {
	if !d.set {
		return def
	}
	if d.d < min || d.d > max {
		r.fail(field, "must be between %s and %s, got %s", min, max, d.d)
	}
	return d.d
}

// checkSourceIDs enforces the receivers' auto-claim rules (ADR 0002) on every
// source ID the agent can emit: unique, outside the reserved prefix, and at
// most protocol.MaxAutoSourcesPerAgent.
func (r *resolver) checkSourceIDs(cfg *Config) {
	if r.err != nil {
		return
	}
	ids := cfg.SourceIDs()
	seen := make(map[protocol.SourceID]bool, len(ids))
	for _, id := range ids {
		if protocol.IsReservedSourceID(id) {
			r.fail("source_id", "%q uses the reserved prefix %q, which receivers reject; set hostname or the collector's source_id", id, protocol.ReservedSourcePrefix)
			return
		}
		if seen[id] {
			r.fail("source_id", "%q is used by more than one collector; set a distinct source_id", id)
			return
		}
		seen[id] = true
	}
	if len(ids) > protocol.MaxAutoSourcesPerAgent {
		r.fail("source_id", "config resolves to %d source IDs; receivers allow at most %d per agent", len(ids), protocol.MaxAutoSourcesPerAgent)
	}
}
