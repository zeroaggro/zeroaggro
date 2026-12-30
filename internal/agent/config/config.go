// Package config loads and validates the zeroaggro-agent YAML configuration.
//
// Load (or Parse) returns a fully resolved *Config: defaults are applied,
// every source ID is computed and checked against the protocol, and every
// rule a receiver would enforce later (reserved prefix, per-agent source cap)
// is enforced at load time, so a bad config fails at startup with a message
// that names the offending field instead of failing on every send.
//
// Unknown YAML fields are rejected, so a typo is an error rather than a
// silently ignored setting.
package config

import (
	"net/url"
	"runtime"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/agent/localnet"
	"github.com/zeroaggro/zeroaggro/internal/updatepolicy"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// Defaults and bounds.
const (
	DefaultInterval      = 60 * time.Second
	MinInterval          = time.Second
	MaxInterval          = 24 * time.Hour
	DefaultFolderTimeout = 30 * time.Second
	DefaultJSONTimeout   = 5 * time.Second
	MaxJSONTimeout       = 30 * time.Second

	DefaultUsageWarn     = 85
	DefaultUsageCritical = 95
	DefaultDiskWarn      = 80
	DefaultDiskCritical  = 95
	// MaxNameLen bounds folder and local_json names.
	MaxNameLen = 64
	// MaxHostSlugLen leaves room for the longest default suffix
	// ("/folder/" + a MaxNameLen name), so every default source ID fits
	// protocol.MaxIDLen whatever the hostname's length.
	MaxHostSlugLen = protocol.MaxIDLen - len("/folder/") - MaxNameLen
)

// Config is the resolved agent configuration. Every field is defaulted and
// validated; consumers never re-check it.
type Config struct {
	// Primary is the preferred receiver (usually the cloud).
	Primary Endpoint
	// Fallback is the secondary receiver (usually the relay). Its URL is ""
	// when no fallback is configured.
	Fallback Endpoint

	// Hostname is reported in the heartbeat: the configured hostname or the
	// OS hostname, unchanged.
	Hostname string
	// HostSlug is Hostname sanitized to the source-ID charset; it prefixes
	// every default source ID.
	HostSlug string

	// HeartbeatInterval is a whole number of seconds in [1s, 24h].
	HeartbeatInterval time.Duration
	// CollectInterval is in [1s, 24h].
	CollectInterval time.Duration
	// RecoveryProbeInterval is in [1s, 24h] (default
	// protocol.DefaultRecoveryProbeInterval).
	RecoveryProbeInterval time.Duration

	CPU       CPUCollector
	Memory    PercentCollector
	Disk      DiskCollector
	Clock     ClockCollector
	Folders   []Folder
	LocalJSON []LocalJSON

	// Update configures self-updates from the signed release feed.
	Update Update
}

// Heartbeat returns the heartbeat the agent sends with every batch:
// agentVersion, Hostname, the build's GOOS and GOARCH, HeartbeatInterval in
// seconds and, only when a fallback is configured, RecoveryProbeInterval in
// whole seconds rounded up (a receiver that restarts waits that long for an
// agent that failed over to come back, see api.DMSStartupGrace).
func (c *Config) Heartbeat(agentVersion string) protocol.Heartbeat {
	hb := protocol.Heartbeat{
		AgentVersion: agentVersion,
		Hostname:     c.Hostname,
		OS:           runtime.GOOS,
		Arch:         runtime.GOARCH,
		IntervalSec:  int(c.HeartbeatInterval / time.Second),
	}
	if c.Fallback.Configured() {
		hb.RecoveryProbeSec = int((c.RecoveryProbeInterval + time.Second - 1) / time.Second)
	}
	return hb
}

// Update configures self-updates from the signed release feed (ADR 0009):
// updatepolicy.Settings, shared with the bare-metal relay. StateDir "" means
// the updater's platform default.
type Update = updatepolicy.Settings

// Endpoint is one receiver base URL with its bearer token. Cloud and relay
// issue tokens independently.
type Endpoint struct {
	// URL is an absolute http(s) base URL without a trailing slash, query or
	// fragment, e.g. "https://zeroaggro.example.com".
	URL   string
	Token string
}

// Configured reports whether the endpoint is set.
func (e Endpoint) Configured() bool { return e.URL != "" }

// Cleartext reports whether the endpoint sends its token unencrypted to
// another machine: plain http to a host that is not loopback. That is
// expected for a relay on a trusted LAN, but worth a warning at startup.
func (e Endpoint) Cleartext() bool {
	u, err := url.Parse(e.URL)
	if err != nil || !strings.EqualFold(u.Scheme, "http") {
		return false
	}
	return !localnet.IsLoopbackHost(u.Hostname())
}

// PercentCollector configures a percentage-threshold collector (memory).
type PercentCollector struct {
	Enabled  bool
	SourceID protocol.SourceID
	// Warn and Critical are percentages in [0, 100] with Warn <= Critical.
	Warn     float64
	Critical float64
}

// CPUCollector configures the CPU usage collector.
type CPUCollector struct {
	Enabled  bool
	SourceID protocol.SourceID
	// Warn and Critical are percentages in [0, 100] with Warn <= Critical.
	Warn     float64
	Critical float64
	// PerCore reports per-core busy shares (cpu_core_<N>_usage_percent)
	// alongside cpu_usage_percent when no container CPU limit applies.
	PerCore bool
}

// ClockCollector configures the clock-skew collector. It is always on: it
// reports the agent's own clock offset to its receivers, which drop
// future-dated metric samples (protocol.MaxClockSkew).
type ClockCollector struct {
	SourceID protocol.SourceID
}

// DiskCollector configures the disk usage collector.
type DiskCollector struct {
	Enabled  bool
	SourceID protocol.SourceID
	// Warn and Critical are the default thresholds for every mount.
	Warn     float64
	Critical float64
	// Mounts, when non-empty, restricts monitoring to these mounts, each with
	// resolved thresholds. Empty means every real mount with the defaults.
	Mounts []DiskMount
	// IncludeFSTypes lists filesystem types to monitor in addition to the
	// default set (e.g. pseudo filesystems that are skipped by default).
	IncludeFSTypes []string
}

// DiskMount is one explicitly monitored mount point.
type DiskMount struct {
	Path string
	// Slug is DiskSlug(Path), the slug of the mount's metric names.
	Slug     string
	Warn     float64
	Critical float64
}

// Folder configures a folder-size check.
type Folder struct {
	Name     string
	Path     string
	SourceID protocol.SourceID
	// Slug is the metric-name slug of Name.
	Slug string
	// WarnBytes and CriticalBytes are thresholds; 0 means unset.
	WarnBytes     int64
	CriticalBytes int64
	Timeout       time.Duration
	// MaxDepth limits the walk depth; 0 means unlimited.
	MaxDepth int
}

// LocalJSON configures one local JSON metrics endpoint.
type LocalJSON struct {
	Name     string
	URL      string
	SourceID protocol.SourceID
	Timeout  time.Duration
	// AllowNonLoopback opts this target out of the loopback-only allowlist
	// (config check and dial guard alike).
	AllowNonLoopback bool
	Metrics          []JSONMetric
}

// JSONMetric maps a dotted JSON path to a metric.
type JSONMetric struct {
	// Name is a protocol metric name with a unit suffix.
	Name string
	// Path is a dotted path such as "players.online" or "worlds.0.tps".
	Path string
	// Warn and Critical are optional thresholds (nil = unset).
	Warn     *float64
	Critical *float64
}

// UpdateSourceID is the self-updater's source, "<host>/update".
func (c *Config) UpdateSourceID() protocol.SourceID {
	return protocol.SourceID(c.HostSlug + "/update")
}

// ProtocolSourceID is the source of the agent's protocol:upgrade_required
// issue (collector.NewProtocol), "<host>/protocol".
func (c *Config) ProtocolSourceID() protocol.SourceID {
	return protocol.SourceID(c.HostSlug + "/protocol")
}

// SourceIDs returns every source ID the agent may emit, in config order,
// then UpdateSourceID and ProtocolSourceID: the running agent always adds
// those two (a -once run neither), so they count toward the receivers'
// per-agent source cap and no collector may reuse them. Disabled
// collectors contribute none.
func (c *Config) SourceIDs() []protocol.SourceID {
	var ids []protocol.SourceID
	if c.CPU.Enabled {
		ids = append(ids, c.CPU.SourceID)
	}
	if c.Memory.Enabled {
		ids = append(ids, c.Memory.SourceID)
	}
	if c.Disk.Enabled {
		ids = append(ids, c.Disk.SourceID)
	}
	ids = append(ids, c.Clock.SourceID)
	for _, f := range c.Folders {
		ids = append(ids, f.SourceID)
	}
	for _, j := range c.LocalJSON {
		ids = append(ids, j.SourceID)
	}
	return append(ids, c.UpdateSourceID(), c.ProtocolSourceID())
}
