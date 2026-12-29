// Package config loads and validates the zeroaggro-relay JSON config and
// authenticates bearer tokens against it.
//
// Tokens are hashed with SHA-256 at load time and the raw strings are
// dropped, so a Config never holds a plaintext admin, homepage or agent
// token. Each token may instead be given as its SHA-256 hex digest
// (`printf %s "$TOKEN" | sha256sum`). The Telegram bot token must stay
// usable and is kept in a Secret, which never prints or encodes its value.
//
// Set secure_cookies to true when the relay sits behind a TLS-terminating
// reverse proxy, so the browser session cookie is always Secure (the relay
// itself then sees plain HTTP). Changing the admin token ends every browser
// session (SessionBinding).
//
// collectors[] configures relay-local collectors (ADR 0006): id
// (collector.ValidateID), name, interval_sec (60..86400, default 300),
// route_tags, and exactly one kind block; the only kind so far is "imap"
// (imapcoll.Config). Their credentials are never written inline: a secret
// is a reference, <field>_file (a file read once at load; one trailing
// newline is stripped) or <field>_env (an environment variable), exactly
// one of them, held in a Secret (loadSecretRef).
//
// sinks[] configures notification sinks besides the legacy telegram block
// (#144, #145, #147): id (^[a-z][a-z0-9_-]{0,31}$, unique across all
// types; the sink ID is "<type>:<id>"), type ("webhook", "email",
// "telegram", "ntfy", "gotify", "pushover" or "home_assistant"), name,
// route_tags, min_severity ("info", the default, "warn" or "critical"),
// and exactly one kind block, the one named by type:
//
//   - webhook: url (http:// is allowed for any host: the relay targets the
//     LAN, AllowsPlainHTTP), secret_file or secret_env (a webhook.NewSecret
//     secret), ca_file;
//   - email: to (1..mail.MaxRecipients addresses) and smtp: host, port
//     (25, 465, 587, 2525), tls ("starttls" or "tls"; there is no plaintext),
//     username with password_file or password_env (both or neither), from,
//     ca_file, server_name;
//   - telegram: bot_token_file or bot_token_env, chat_id, api_base_url;
//   - ntfy: server_url (http:// allowed), topic, token_file or token_env
//     (optional, at most one), ca_file, priorities {info, warn, critical}
//     (each 1..5, default 3/4/5);
//   - gotify: server_url (http:// allowed), app_token_file or
//     app_token_env (exactly one), ca_file, priorities (each 0..10,
//     default 2/5/8);
//   - pushover: user_key_file or user_key_env and api_token_file or
//     api_token_env (exactly one each), device, priorities (each -2..1,
//     default -1/0/1), emergency {retry_sec, expire_sec} (absent = off).
//     It always sends to https://api.pushover.net.
//   - home_assistant: exactly one of collector (the id of a collectors[]
//     entry with a home_assistant block, parsed first; its compiled
//     connection and token are reused) or the sink's own url,
//     allow_insecure_http, ca_file, server_name and token_file or
//     token_env (haclient.Config); notify_service ("notify.<service>",
//     optional; hasink.ValidateNotifyService). Relay-only.
//
// A priorities block may set some severities only; the others keep the
// kind's defaults. Each kind block is checked with its package's
// Config.Validate, and the errors name the field below the block
// ("sinks[0].ntfy.priorities.warn"). Secrets are references only, like the
// collectors' (an inline secret field is refused, naming the field to use
// instead). A ca_file replaces the system roots for that sink (a CA or a
// pinned self-signed certificate). The refresh interval of Telegram
// messages is relay-wide (RefreshInterval).
//
// Set trusted_proxies (CIDR prefixes or bare IPs) to the reverse proxies in
// front of the relay, so the login limit counts each client by the address
// they report in client_ip_header ("x-forwarded-for", the default, or
// "forwarded"); without it every client behind a proxy shares its budget.
// The header is read only from a trusted peer (ratelimit.ClientResolver).
// List only the proxies' own addresses: any host inside a listed prefix can
// name any client, so never list a whole LAN; /0 is refused, and so is
// client_ip_header without trusted_proxies. Each proxy must overwrite or
// append to that header on every request (one passing the client's header
// through unchanged lets the client name anyone).
//
// update configures the self-update of a relay that runs as a bare binary
// (issue #187, internal/selfupdate); in a container it has no effect:
// mode ("auto", the default, "notify" or "off"), channel ("stable" or
// "edge"), window ("[<days> ]HH:MM-HH:MM[ <tz>]"), check_interval_sec
// (300..604800, default 21600), rollback_timeout_sec (60..1800, default
// 300), feed_url (default: update_feed.url) and state_dir (default: the
// directory "update" next to db_path). With update_feed.disabled the relay
// fetches no feed at all, so mode then defaults to "off".
//
// cloud (optional) makes the relay send its own heartbeat to ZeroAggro
// Cloud, which then raises an issue when the relay goes silent (issue #150,
// internal/relay/cloudbeat): url (https; allow_insecure_http permits
// http://), token_file or token_env (the token of the relay's entry in the
// cloud project; an inline token is refused), interval_sec (10..3600,
// default 60) and hostname (default: the OS hostname). Without the block the
// relay never contacts the cloud.
//
// Example:
//
//	{
//	  "listen_addr": "0.0.0.0:8080",
//	  "db_path": "/var/lib/zeroaggro/relay.db",
//	  "project_id": "home",
//	  "project_name": "Home",
//	  "admin_token_sha256": "<64 hex>",
//	  "homepage_token": "<at least 16 bytes>",
//	  "secure_cookies": true,
//	  "trusted_proxies": ["127.0.0.1", "192.168.1.2"],
//	  "client_ip_header": "x-forwarded-for",
//	  "agents": [{"id": "nas-01", "name": "NAS", "token_sha256": "<64 hex>", "dms_route_tags": ["ops"]}],
//	  "disabled_sources": ["nas-01/smart"],
//	  "telegram": {"bot_token": "123:abc", "default_chat_id": -1001234, "routes": {"ops": -1005678}},
//	  "retention": {"resolved_days": 7, "metrics_hours": 48},
//	  "dms": {"check_interval_sec": 15},
//	  "update_feed": {"url": "https://updates.example.org", "check_interval_sec": 3600, "disabled": false},
//	  "update": {"mode": "auto", "channel": "stable", "window": "Mon-Fri 02:00-04:00 Europe/Berlin"},
//	  "cloud": {"url": "https://app.example.org", "token_file": "/etc/zeroaggro/cloud-token"},
//	  "collectors": [{
//	    "id": "mail", "name": "Mailbox", "interval_sec": 300, "route_tags": ["ops"],
//	    "imap": {
//	      "host": "imap.example.org", "tls": "implicit", "username": "alerts@example.org",
//	      "password_file": "/etc/zeroaggro/imap-password",
//	      "rules": [{"name": "backup-failed", "subject_regex": "^Backup (?P<job>\\S+) failed",
//	                 "severity": "critical", "title": "Backup {job} failed", "stable_key": "backup:{job}"}]
//	    }
//	  }]
//	}
package config

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/updatepolicy"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/ratelimit"
	"github.com/zeroaggro/zeroaggro/pkg/sink/telegram"
)

// Defaults and bounds.
const (
	DefaultListenAddr = "127.0.0.1:8080"

	DefaultResolvedDays = 7
	MaxResolvedDays     = 3650

	DefaultMetricsHours = 48
	// MinMetricsHours keeps the longest metrics range (24h) answerable.
	MinMetricsHours = 24
	MaxMetricsHours = 24 * 366

	DefaultDMSCheckIntervalSec = 15
	MaxDMSCheckIntervalSec     = 3600

	DefaultTelegramRefreshSec = 900
	MinTelegramRefreshSec     = 60
	// MaxTelegramRefreshSec bounds the refresh interval so rotation stays
	// clear of Telegram's 48-hour delete limit: the sink rotates a message
	// once it is 44 hours old (telegram.DefaultRotateAfter), and a refresh
	// pass sees it at most one interval later, so a message is rotated by
	// 44h + interval + delivery slack (scheduling delay, a slow or retried
	// API call, a relay restart). With 1 hour, 3 hours of the 4-hour gap
	// remain for that slack (TestTelegramRefreshLeavesDeleteMargin).
	MaxTelegramRefreshSec = 3600

	// MinTokenLen is the minimum length of a plaintext token in bytes.
	MinTokenLen = 16
	// MaxTokenLen bounds a plaintext token.
	MaxTokenLen = 4096

	maxConfigBytes = 1 << 20
)

// Config is a validated relay config.
type Config struct {
	// ListenAddr is the HTTP listen address.
	ListenAddr string
	// DBPath is the SQLite database file.
	DBPath string
	// ProjectID is the relay's single project.
	ProjectID protocol.ProjectID
	// ProjectName is the display name (ProjectID if unset).
	ProjectName string
	// Agents are the configured agents, in config order.
	Agents []Agent
	// DisabledSources are agent sources whose data is dropped.
	DisabledSources []protocol.SourceID
	// Telegram is nil when Telegram is off (no telegram block, or an empty
	// one).
	Telegram *Telegram
	// Retention bounds how long history is kept.
	Retention Retention
	// DMSCheckInterval is how often the Dead-Man's-Switch check runs.
	DMSCheckInterval time.Duration
	// UpdateFeed configures the signed release feed of the fleet version
	// check (update_feed; issue #115, ADR 0013).
	UpdateFeed UpdateFeed
	// Update configures the self-update of a bare-metal relay (update;
	// issue #187). Its StateDir is always set.
	Update updatepolicy.Settings
	// SecureCookies always sets Secure on the session cookie, for a relay
	// behind a TLS-terminating reverse proxy (where the relay itself sees
	// plain HTTP). Without it, Secure is set only when the relay serves TLS
	// itself. Like the cloud's SecureCookies.
	SecureCookies bool
	// Collectors are the relay-local collectors (ADR 0006), in config
	// order.
	Collectors []Collector
	// Sinks are the sinks[] entries, in config order. They coexist with
	// the legacy Telegram block.
	Sinks []Sink
	// ClientIP keys login attempts by client: the TCP peer, or the address
	// a trusted reverse proxy reports (trusted_proxies, client_ip_header).
	// The zero value trusts no proxy.
	ClientIP ratelimit.ClientResolver
	// Cloud is the heartbeat to ZeroAggro Cloud; nil (the default) when the
	// relay works in its LAN only.
	Cloud *Cloud

	admin    digest
	homepage *digest
}

// Agent is one configured agent.
type Agent struct {
	// ID is the agent ID (protocol.AgentID.Validate passes).
	ID protocol.AgentID
	// Name is the display name (ID if unset).
	Name string
	// DMSRouteTags route the agent's Dead-Man's-Switch issue, sorted.
	DMSRouteTags []string

	token digest
}

// UpdateFeed is the update_feed block: where the relay reads the signed
// release feed it judges its agents' versions against. The block is
// optional; without it the feed is on with the defaults. URL and
// CheckInterval are passed to fleet.FeedOptions as they are, and
// fleet.NewFeedCache validates them (an https base URL; an interval of at
// least fleet.MinFeedInterval), so a bad value fails the relay's startup
// there, not here.
type UpdateFeed struct {
	// URL is the feed's https base (url); "" means update.DefaultFeedBaseURL.
	URL string
	// CheckInterval is the poll interval (check_interval_sec); 0 means
	// fleet.DefaultFeedInterval (1 h).
	CheckInterval time.Duration
	// Disabled turns the feed off (disabled): the relay never fetches it,
	// every channel stays unknown, and only the feed-independent version
	// rules (deprecated or refused protocol) apply.
	Disabled bool
}

// Retention is how long the store keeps history.
type Retention struct {
	// Resolved is how long resolved occurrences are kept.
	Resolved time.Duration
	// Metrics is how long metric samples are kept.
	Metrics time.Duration
}

// Telegram configures the Telegram sinks. It never prints or encodes the bot
// token.
type Telegram struct {
	// BotToken is the @BotFather token; Reveal it only to build the client.
	BotToken Secret
	// APIBaseURL is the Bot API endpoint ("" = the Telegram default).
	APIBaseURL string
	// DefaultChatID receives issues whose route tags match no route
	// (0 = none).
	DefaultChatID int64
	// Routes maps route tags to chat IDs.
	Routes map[string]int64
	// RefreshInterval is how often open messages are refreshed (rotated).
	RefreshInterval time.Duration
}

// RefreshInterval is how often open messages of sinks that need it
// (Telegram's rotation) are refreshed: the legacy
// telegram.refresh_interval_sec, else DefaultTelegramRefreshSec. It is
// relay-wide, for the legacy block and sinks[] alike.
func (c *Config) RefreshInterval() time.Duration {
	if c.Telegram != nil {
		return c.Telegram.RefreshInterval
	}
	return DefaultTelegramRefreshSec * time.Second
}

// Sink returns the sinks[] entry with the relay sink ID id
// ("<type>:<id>").
func (c *Config) Sink(id string) (Sink, bool) {
	for _, s := range c.Sinks {
		if s.ID == id {
			return s, true
		}
	}
	return Sink{}, false
}

// Secret holds a credential that must never be logged or served. String,
// GoString, Format and MarshalJSON all yield "[REDACTED]".
type Secret struct{ v string }

const redacted = "[REDACTED]"

// NewSecret wraps v.
func NewSecret(v string) Secret { return Secret{v: v} }

// Reveal returns the secret value. Pass it only to the client that needs it.
func (s Secret) Reveal() string { return s.v }

// IsZero reports whether the secret is empty.
func (s Secret) IsZero() bool { return s.v == "" }

func (s Secret) String() string               { return redacted }
func (s Secret) GoString() string             { return redacted }
func (s Secret) Format(f fmt.State, _ rune)   { _, _ = io.WriteString(f, redacted) }
func (s Secret) MarshalJSON() ([]byte, error) { return json.Marshal(redacted) }
func (s Secret) MarshalText() ([]byte, error) { return []byte(redacted), nil }
func (d digest) GoString() string             { return redacted }
func (d digest) Format(f fmt.State, _ rune)   { _, _ = io.WriteString(f, redacted) }
func (d digest) MarshalJSON() ([]byte, error) { return json.Marshal(redacted) }

// digest is the SHA-256 of a token.
type digest [sha256.Size]byte

func hashToken(bearer string) digest { return sha256.Sum256([]byte(bearer)) }

func (d digest) equal(o digest) bool { return subtle.ConstantTimeCompare(d[:], o[:]) == 1 }

// sessionBindingTag separates SessionBinding from every other use of the
// admin digest.
const sessionBindingTag = "zeroaggro/session-binding/v1\x00"

// SessionBinding is a fingerprint of the admin credential: SHA-256 over a
// domain tag and the admin token's digest. Browser sessions store it and
// are valid only while it matches, so changing the admin token ends every
// session. It is neither the token nor the token's plain SHA-256.
func (c *Config) SessionBinding() [sha256.Size]byte {
	h := sha256.New()
	h.Write([]byte(sessionBindingTag))
	h.Write(c.admin[:])
	var out [sha256.Size]byte
	h.Sum(out[:0])
	return out
}

// AuthenticateAgent returns the agent whose token is bearer. It hashes the
// presented token and compares it in constant time against every agent,
// without an early exit.
func (c *Config) AuthenticateAgent(bearer string) (Agent, bool) {
	if bearer == "" {
		return Agent{}, false
	}
	h := hashToken(bearer)
	found := -1
	for i, a := range c.Agents {
		if a.token.equal(h) {
			found = i
		}
	}
	if found < 0 {
		return Agent{}, false
	}
	return c.Agents[found], true
}

// IsAdmin reports whether bearer is the admin token.
func (c *Config) IsAdmin(bearer string) bool {
	return bearer != "" && c.admin.equal(hashToken(bearer))
}

// IsHomepageReader reports whether bearer may read /api/v1/homepage: the
// homepage token or the admin token.
func (c *Config) IsHomepageReader(bearer string) bool {
	if bearer == "" {
		return false
	}
	h := hashToken(bearer)
	ok := c.admin.equal(h)
	if c.homepage != nil && c.homepage.equal(h) {
		ok = true
	}
	return ok
}

// Agent returns the configured agent with id.
func (c *Config) Agent(id protocol.AgentID) (Agent, bool) {
	for _, a := range c.Agents {
		if a.ID == id {
			return a, true
		}
	}
	return Agent{}, false
}

// Load reads and validates the config file at path.
func Load(path string) (*Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	defer f.Close()
	return Parse(f)
}

// Parse reads and validates one JSON config from r. Unknown fields and
// trailing data are rejected. Errors name the offending field and never
// contain a token.
func Parse(r io.Reader) (*Config, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxConfigBytes+1))
	if err != nil {
		return nil, fmt.Errorf("config: read: %w", err)
	}
	if len(data) > maxConfigBytes {
		return nil, fmt.Errorf("config: larger than %d bytes", maxConfigBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var raw rawConfig
	if err := dec.Decode(&raw); err != nil {
		return nil, fmt.Errorf("config: decode: %w", sanitizeDecodeErr(err))
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("config: unexpected data after the config object")
	}
	return raw.validate()
}

// LoadDBPath reads only db_path from the config file at path, for the
// database commands (zeroaggro-relay backup and db) that run next to the
// relay or while it is stopped: they need nothing else, and the secrets
// the full validation reads (password_env, token_file) need not be there
// in their container. The path must be absolute.
func LoadDBPath(path string) (string, error) {
	var raw struct {
		DBPath string `json:"db_path"`
	}
	if err := loadPartial(path, &raw); err != nil {
		return "", err
	}
	switch {
	case raw.DBPath == "":
		return "", fieldErr("db_path", "is required")
	case !filepath.IsAbs(raw.DBPath) || filepath.Clean(raw.DBPath) != raw.DBPath:
		return "", fieldErr("db_path", "must be a clean absolute path for the database commands, got %q", raw.DBPath)
	}
	return raw.DBPath, nil
}

// LoadUpdateStateDir reads only where the self-updater keeps its state
// (update.state_dir, or its default next to db_path) from the config file at
// path. The update guard needs nothing else, and it runs the previous relay
// version, which may not know every field of a config that was changed for
// the new one; that must not keep it from rolling back.
func LoadUpdateStateDir(path string) (string, error) {
	var raw struct {
		DBPath string `json:"db_path"`
		Update struct {
			StateDir string `json:"state_dir"`
		} `json:"update"`
	}
	if err := loadPartial(path, &raw); err != nil {
		return "", err
	}
	s, err := rawUpdate{StateDir: raw.Update.StateDir}.resolve(raw.DBPath, UpdateFeed{})
	return s.StateDir, err
}

// loadPartial decodes the config file at path into v, ignoring the fields
// v does not have.
func loadPartial(path string, v any) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxConfigBytes+1))
	if err != nil {
		return fmt.Errorf("config: read: %w", err)
	}
	if len(data) > maxConfigBytes {
		return fmt.Errorf("config: larger than %d bytes", maxConfigBytes)
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("config: decode: %w", sanitizeDecodeErr(err))
	}
	return nil
}

// sanitizeDecodeErr keeps JSON type errors from echoing input values (which
// could be tokens); syntax and unknown-field errors carry no values.
func sanitizeDecodeErr(err error) error {
	var te *json.UnmarshalTypeError
	if errors.As(err, &te) {
		return fmt.Errorf("field %q: expected %s", te.Field, te.Type)
	}
	return err
}

type rawConfig struct {
	ListenAddr          string         `json:"listen_addr"`
	DBPath              string         `json:"db_path"`
	ProjectID           string         `json:"project_id"`
	ProjectName         string         `json:"project_name"`
	AdminToken          string         `json:"admin_token"`
	AdminTokenSHA256    string         `json:"admin_token_sha256"`
	HomepageToken       string         `json:"homepage_token"`
	HomepageTokenSHA256 string         `json:"homepage_token_sha256"`
	SecureCookies       bool           `json:"secure_cookies"`
	TrustedProxies      []string       `json:"trusted_proxies"`
	ClientIPHeader      string         `json:"client_ip_header"`
	Agents              []rawAgent     `json:"agents"`
	DisabledSources     []string       `json:"disabled_sources"`
	Telegram            *rawTelegram   `json:"telegram"`
	Retention           *rawRetention  `json:"retention"`
	DMS                 *rawDMS        `json:"dms"`
	UpdateFeed          *rawUpdateFeed `json:"update_feed"`
	Update              rawUpdate      `json:"update"`
	// Collectors are decoded one by one (parseCollectors), so an unknown
	// kind gets an error that lists the known kinds.
	Collectors []json.RawMessage `json:"collectors"`
	Cloud      *rawCloud         `json:"cloud"`
	// Sinks are decoded one by one (parseSinks), like Collectors.
	Sinks []json.RawMessage `json:"sinks"`
}

type rawAgent struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Token        string   `json:"token"`
	TokenSHA256  string   `json:"token_sha256"`
	DMSRouteTags []string `json:"dms_route_tags"`
}

type rawTelegram struct {
	BotToken           string           `json:"bot_token"`
	APIBaseURL         string           `json:"api_base_url"`
	DefaultChatID      int64            `json:"default_chat_id"`
	Routes             map[string]int64 `json:"routes"`
	RefreshIntervalSec *int             `json:"refresh_interval_sec"`
}

type rawRetention struct {
	ResolvedDays *int `json:"resolved_days"`
	MetricsHours *int `json:"metrics_hours"`
}

type rawDMS struct {
	CheckIntervalSec *int `json:"check_interval_sec"`
}

type rawUpdateFeed struct {
	URL              string `json:"url"`
	CheckIntervalSec int    `json:"check_interval_sec"`
	Disabled         bool   `json:"disabled"`
}

func fieldErr(field, format string, args ...any) error {
	return fmt.Errorf("config: %s: %s", field, fmt.Sprintf(format, args...))
}

func (r rawConfig) validate() (*Config, error) {
	c := &Config{
		ListenAddr:    r.ListenAddr,
		DBPath:        r.DBPath,
		ProjectID:     protocol.ProjectID(r.ProjectID),
		ProjectName:   r.ProjectName,
		SecureCookies: r.SecureCookies,
	}
	if c.ListenAddr == "" {
		c.ListenAddr = DefaultListenAddr
	}
	if c.DBPath == "" {
		return nil, fieldErr("db_path", "is required")
	}
	if err := c.ProjectID.Validate(); err != nil {
		return nil, fieldErr("project_id", "%v", err)
	}
	if c.ProjectName == "" {
		c.ProjectName = r.ProjectID
	}

	seen := map[digest]string{}
	claim := func(field string, d digest) error {
		if other, dup := seen[d]; dup {
			return fieldErr(field, "token is also used by %s; every token must be unique", other)
		}
		seen[d] = field
		return nil
	}

	admin, ok, err := tokenDigest("admin_token", r.AdminToken, r.AdminTokenSHA256)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fieldErr("admin_token", "admin_token or admin_token_sha256 is required")
	}
	c.admin = admin
	_ = claim("admin_token", admin)

	hp, ok, err := tokenDigest("homepage_token", r.HomepageToken, r.HomepageTokenSHA256)
	if err != nil {
		return nil, err
	}
	if ok {
		if err := claim("homepage_token", hp); err != nil {
			return nil, err
		}
		c.homepage = &hp
	}

	ids := map[protocol.AgentID]bool{}
	for i, ra := range r.Agents {
		path := fmt.Sprintf("agents[%d]", i)
		a, err := ra.validate(path)
		if err != nil {
			return nil, err
		}
		if ids[a.ID] {
			return nil, fieldErr(path+".id", "duplicate agent id %q", a.ID)
		}
		ids[a.ID] = true
		if err := claim(path+".token", a.token); err != nil {
			return nil, err
		}
		c.Agents = append(c.Agents, a)
	}

	disabled := map[protocol.SourceID]bool{}
	for i, s := range r.DisabledSources {
		path := fmt.Sprintf("disabled_sources[%d]", i)
		id := protocol.SourceID(s)
		if err := id.Validate(); err != nil {
			return nil, fieldErr(path, "%v", err)
		}
		if protocol.IsReservedSourceID(id) {
			return nil, fieldErr(path, "%q is a reserved, receiver-owned source", s)
		}
		if disabled[id] {
			return nil, fieldErr(path, "duplicate source %q", s)
		}
		disabled[id] = true
		c.DisabledSources = append(c.DisabledSources, id)
	}

	for i, s := range r.TrustedProxies {
		p, err := ratelimit.ParseTrustedProxy(s)
		if err != nil {
			return nil, fieldErr(fmt.Sprintf("trusted_proxies[%d]", i), "%v", err)
		}
		c.ClientIP.Trusted = append(c.ClientIP.Trusted, p)
	}
	if c.ClientIP, err = c.ClientIP.WithHeader(r.ClientIPHeader); err != nil {
		return nil, fieldErr("client_ip_header", "%v", err)
	}

	if c.Telegram, err = r.Telegram.validate(); err != nil {
		return nil, err
	}
	if c.Collectors, err = parseCollectors(r.Collectors); err != nil {
		return nil, err
	}
	if c.Sinks, err = parseSinks(r.Sinks, c.Collectors); err != nil {
		return nil, err
	}

	if c.Cloud, err = r.Cloud.validate(); err != nil {
		return nil, err
	}
	if c.Cloud != nil {
		if err := claim("cloud.token", hashToken(c.Cloud.Token.Reveal())); err != nil {
			return nil, err
		}
	}

	c.Retention = Retention{
		Resolved: DefaultResolvedDays * 24 * time.Hour,
		Metrics:  DefaultMetricsHours * time.Hour,
	}
	c.DMSCheckInterval = DefaultDMSCheckIntervalSec * time.Second
	if r.Retention != nil {
		if v := r.Retention.ResolvedDays; v != nil {
			if *v < 1 || *v > MaxResolvedDays {
				return nil, fieldErr("retention.resolved_days", "must be in [1, %d]", MaxResolvedDays)
			}
			c.Retention.Resolved = time.Duration(*v) * 24 * time.Hour
		}
		if v := r.Retention.MetricsHours; v != nil {
			if *v < MinMetricsHours || *v > MaxMetricsHours {
				return nil, fieldErr("retention.metrics_hours", "must be in [%d, %d]", MinMetricsHours, MaxMetricsHours)
			}
			c.Retention.Metrics = time.Duration(*v) * time.Hour
		}
	}
	if r.DMS != nil && r.DMS.CheckIntervalSec != nil {
		v := *r.DMS.CheckIntervalSec
		if v < 1 || v > MaxDMSCheckIntervalSec {
			return nil, fieldErr("dms.check_interval_sec", "must be in [1, %d]", MaxDMSCheckIntervalSec)
		}
		c.DMSCheckInterval = time.Duration(v) * time.Second
	}
	if f := r.UpdateFeed; f != nil {
		c.UpdateFeed = UpdateFeed{URL: f.URL, CheckInterval: time.Duration(f.CheckIntervalSec) * time.Second, Disabled: f.Disabled}
	}
	if c.Update, err = r.Update.resolve(c.DBPath, c.UpdateFeed); err != nil {
		return nil, err
	}
	return c, nil
}

func (ra rawAgent) validate(path string) (Agent, error) {
	// One URL path segment ({node}) that also yields a valid
	// Dead-Man's-Switch source ID.
	if err := protocol.AgentID(ra.ID).Validate(); err != nil {
		return Agent{}, fieldErr(path+".id", "%v", err)
	}
	a := Agent{ID: protocol.AgentID(ra.ID), Name: ra.Name}
	if a.Name == "" {
		a.Name = ra.ID
	}
	d, ok, err := tokenDigest(path+".token", ra.Token, ra.TokenSHA256)
	if err != nil {
		return Agent{}, err
	}
	if !ok {
		return Agent{}, fieldErr(path+".token", "token or token_sha256 is required")
	}
	a.token = d
	tags, err := validRouteTags(path+".dms_route_tags", ra.DMSRouteTags)
	if err != nil {
		return Agent{}, err
	}
	a.DMSRouteTags = tags
	return a, nil
}

// validRouteTags checks tags with protocol.ValidateRouteTags (the wire rules
// of route tags) and returns a sorted copy. Errors name the config field,
// e.g. "agents[0].dms_route_tags[1]".
func validRouteTags(field string, tags []string) ([]string, error) {
	if err := protocol.ValidateRouteTags(tags); err != nil {
		var ve *protocol.ValidationError
		if errors.As(err, &ve) {
			return nil, fmt.Errorf("config: %s: %s", field+strings.TrimPrefix(ve.Field, "route_tags"), ve.Reason)
		}
		return nil, fieldErr(field, "%v", err)
	}
	out := slices.Clone(tags)
	if out == nil {
		out = []string{}
	}
	slices.Sort(out)
	return out, nil
}

func (rt *rawTelegram) validate() (*Telegram, error) {
	if rt == nil {
		return nil, nil
	}
	if rt.BotToken == "" {
		// A telegram block that sets anything but no bot_token is a mistake,
		// not a way to switch Telegram off: say so instead of going silent.
		if rt.APIBaseURL != "" || rt.DefaultChatID != 0 || len(rt.Routes) > 0 || rt.RefreshIntervalSec != nil {
			return nil, fieldErr("telegram.bot_token", "is required when the telegram block sets other fields; remove the block to turn Telegram off")
		}
		return nil, nil
	}
	if !validBotToken(rt.BotToken) {
		return nil, fieldErr("telegram.bot_token", "must only contain [A-Za-z0-9:_-]")
	}
	t := &Telegram{
		BotToken:        NewSecret(rt.BotToken),
		APIBaseURL:      rt.APIBaseURL,
		DefaultChatID:   rt.DefaultChatID,
		Routes:          map[string]int64{},
		RefreshInterval: DefaultTelegramRefreshSec * time.Second,
	}
	if t.APIBaseURL != "" {
		if err := telegram.ValidateBaseURL(t.APIBaseURL); err != nil {
			return nil, fieldErr("telegram.api_base_url", "must be an absolute http(s) URL without user info, query or fragment")
		}
	}
	for tag, chat := range rt.Routes {
		field := "telegram.routes." + tag
		if _, err := validRouteTags(field, []string{tag}); err != nil {
			return nil, fieldErr("telegram.routes", "invalid route tag %q", tag)
		}
		if chat == 0 {
			return nil, fieldErr(field, "chat ID must be non-zero")
		}
		t.Routes[tag] = chat
	}
	if t.DefaultChatID == 0 && len(t.Routes) == 0 {
		return nil, fieldErr("telegram", "default_chat_id or at least one route is required when bot_token is set")
	}
	if v := rt.RefreshIntervalSec; v != nil {
		if *v < MinTelegramRefreshSec || *v > MaxTelegramRefreshSec {
			return nil, fieldErr("telegram.refresh_interval_sec", "must be in [%d, %d]", MinTelegramRefreshSec, MaxTelegramRefreshSec)
		}
		t.RefreshInterval = time.Duration(*v) * time.Second
	}
	return t, nil
}

func validBotToken(s string) bool {
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == ':' || r == '_' || r == '-':
		default:
			return false
		}
	}
	return true
}

// tokenDigest returns the digest of a token given either as plaintext or as
// SHA-256 hex (exactly one of them may be set). ok is false when neither is.
func tokenDigest(field, plain, hexDigest string) (d digest, ok bool, err error) {
	switch {
	case plain != "" && hexDigest != "":
		return d, false, fieldErr(field, "set either %s or %s_sha256, not both", field, field)
	case plain != "":
		if len(plain) < MinTokenLen || len(plain) > MaxTokenLen {
			return d, false, fieldErr(field, "must be %d..%d bytes", MinTokenLen, MaxTokenLen)
		}
		return hashToken(plain), true, nil
	case hexDigest != "":
		b, err := hex.DecodeString(hexDigest)
		if err != nil || len(b) != sha256.Size {
			return d, false, fieldErr(field+"_sha256", "must be 64 hex characters")
		}
		copy(d[:], b)
		return d, true, nil
	}
	return d, false, nil
}
