package imapcoll

import (
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/zeroaggro/zeroaggro/internal/relay/collector"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// Limits and defaults of the IMAP collector.
const (
	DefaultImplicitTLSPort = 993
	DefaultStartTLSPort    = 143

	DefaultLookbackHours = 72
	MaxLookbackHours     = 720

	MaxTTLHours = 24 * 366

	// MaxMessagesPerPoll is how many new messages one Collect processes per
	// folder, oldest first; the rest wait for the next poll.
	MaxMessagesPerPoll = 200
	// MaxBodyBytes is how much of a message's text part is fetched for
	// body_regex.
	MaxBodyBytes = 64 << 10

	maxFolders   = 32
	maxRules     = 200
	maxRegexLen  = 4096
	maxNameLen   = 128
	maxFolderLen = 1024
)

// TLS modes.
const (
	TLSImplicit = "implicit"
	TLSStartTLS = "starttls"
)

// Rule actions.
const (
	ActionOpen    = "open"
	ActionResolve = "resolve"
)

// Config is the "imap" block of a relay collector as decoded from the
// relay config (strict JSON). The password is a secret reference
// (password_file or password_env) that the config package resolves; pass
// the result to Compile.
type Config struct {
	Host          string       `json:"host"`
	Port          int          `json:"port"`
	TLS           string       `json:"tls"`
	CAFile        string       `json:"ca_file"`
	ServerName    string       `json:"server_name"`
	Username      string       `json:"username"`
	PasswordFile  string       `json:"password_file"`
	PasswordEnv   string       `json:"password_env"`
	Folders       []string     `json:"folders"`
	LookbackHours *int         `json:"lookback_hours"`
	Rules         []RuleConfig `json:"rules"`
}

// RuleConfig is one rule of an IMAP collector. Rules are tried in order;
// the first whose set regexes all match a message wins.
type RuleConfig struct {
	Name         string   `json:"name"`
	Action       string   `json:"action"`
	FromRegex    string   `json:"from_regex"`
	SubjectRegex string   `json:"subject_regex"`
	BodyRegex    string   `json:"body_regex"`
	Severity     string   `json:"severity"`
	Title        string   `json:"title"`
	Detail       string   `json:"detail"`
	StableKey    string   `json:"stable_key"`
	TTLHours     *int     `json:"ttl_hours"`
	RouteTags    []string `json:"route_tags"`
}

// Settings is a compiled, validated IMAP collector config: regexes
// compiled, templates parsed, the CA pool loaded. Build it with Compile.
type Settings struct {
	addr       string // host:port
	tlsMode    string
	tlsConfig  *tls.Config
	username   string
	password   collector.Secret
	folders    []string
	lookback   time.Duration
	rules      []*rule
	needsBody  bool
	maxPerPoll int
}

// String, GoString and Format print only the server address: Go's fmt
// cannot reach the password's own redacting methods through an unexported
// field, so Settings must never be printed field by field.
// They have value receivers so a dereferenced Settings is covered too.
func (s Settings) String() string   { return "imapcoll.Settings{" + s.addr + "}" }
func (s Settings) GoString() string { return s.String() }
func (s Settings) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, s.String())
}

// Folders returns the configured folders.
func (s *Settings) Folders() []string { return slices.Clone(s.folders) }

// Addr returns host:port.
func (s *Settings) Addr() string { return s.addr }

type rule struct {
	name      string
	action    string
	from      *regexp.Regexp
	subject   *regexp.Regexp
	body      *regexp.Regexp
	severity  protocol.Severity
	title     collector.Template
	detail    collector.Template
	key       collector.Template
	ttl       time.Duration // 0 = none
	routeTags []string      // nil = the collector's
}

// configErr names a field relative to the imap block.
func configErr(field, format string, args ...any) error {
	return fmt.Errorf("%s: %s", field, fmt.Sprintf(format, args...))
}

// Compile validates c and compiles it. password is the resolved
// password_file / password_env secret. Errors name the field relative to
// the imap block (e.g. "rules[0].subject_regex") and never contain the
// password.
func (c Config) Compile(password collector.Secret) (*Settings, error) {
	s := &Settings{password: password, maxPerPoll: MaxMessagesPerPoll}
	host := strings.TrimSpace(c.Host)
	if host == "" {
		return nil, configErr("host", "is required")
	}
	if host != c.Host || strings.ContainsFunc(host, unicode.IsSpace) || strings.ContainsFunc(host, unicode.IsControl) || strings.ContainsAny(host, "/[]@") {
		return nil, configErr("host", "must be a bare host name or IP address")
	}
	switch c.TLS {
	case "", TLSImplicit:
		s.tlsMode = TLSImplicit
	case TLSStartTLS:
		s.tlsMode = TLSStartTLS
	default:
		return nil, configErr("tls", "must be %q or %q (plaintext IMAP is not supported)", TLSImplicit, TLSStartTLS)
	}
	port := c.Port
	if port == 0 {
		port = DefaultImplicitTLSPort
		if s.tlsMode == TLSStartTLS {
			port = DefaultStartTLSPort
		}
	}
	if port < 1 || port > 65535 {
		return nil, configErr("port", "must be in [1, 65535]")
	}
	s.addr = net.JoinHostPort(host, fmt.Sprint(port))

	serverName := c.ServerName
	if serverName == "" {
		serverName = host
	}
	tlsConfig, err := collector.TLSConfig(serverName, c.CAFile)
	if err != nil {
		return nil, err
	}
	s.tlsConfig = tlsConfig

	if c.Username == "" {
		return nil, configErr("username", "is required")
	}
	if strings.ContainsFunc(c.Username, unicode.IsControl) {
		return nil, configErr("username", "must not contain control characters")
	}
	s.username = c.Username
	if password == nil || password.IsZero() {
		return nil, configErr("password", "password_file or password_env is required")
	}

	folders := c.Folders
	if len(folders) == 0 {
		folders = []string{"INBOX"}
	}
	if len(folders) > maxFolders {
		return nil, configErr("folders", "must have at most %d entries", maxFolders)
	}
	for i, f := range folders {
		field := fmt.Sprintf("folders[%d]", i)
		if f == "" || len(f) > maxFolderLen || strings.ContainsFunc(f, unicode.IsControl) {
			return nil, configErr(field, "must be a folder name of 1..%d bytes without control characters", maxFolderLen)
		}
		if slices.Contains(folders[:i], f) {
			return nil, configErr(field, "duplicate folder %q", f)
		}
	}
	s.folders = slices.Clone(folders)

	lookback := DefaultLookbackHours
	if c.LookbackHours != nil {
		lookback = *c.LookbackHours
		if lookback < 1 || lookback > MaxLookbackHours {
			return nil, configErr("lookback_hours", "must be in [1, %d]", MaxLookbackHours)
		}
	}
	s.lookback = time.Duration(lookback) * time.Hour

	if len(c.Rules) == 0 {
		return nil, configErr("rules", "at least one rule is required")
	}
	if len(c.Rules) > maxRules {
		return nil, configErr("rules", "must have at most %d entries", maxRules)
	}
	names := map[string]bool{}
	for i, rc := range c.Rules {
		field := fmt.Sprintf("rules[%d]", i)
		r, err := rc.compile(field)
		if err != nil {
			return nil, err
		}
		if names[r.name] {
			return nil, configErr(field+".name", "duplicate rule name %q", r.name)
		}
		names[r.name] = true
		if r.body != nil {
			s.needsBody = true
		}
		s.rules = append(s.rules, r)
	}
	return s, nil
}

func (rc RuleConfig) compile(field string) (*rule, error) {
	r := &rule{name: rc.Name}
	if rc.Name == "" || len(rc.Name) > maxNameLen || strings.ContainsFunc(rc.Name, unicode.IsControl) {
		return nil, configErr(field+".name", "must be 1..%d bytes without control characters", maxNameLen)
	}
	switch rc.Action {
	case "", ActionOpen:
		r.action = ActionOpen
	case ActionResolve:
		r.action = ActionResolve
	default:
		return nil, configErr(field+".action", "must be %q or %q", ActionOpen, ActionResolve)
	}

	groups := map[string]bool{}
	compile := func(name, expr string) (*regexp.Regexp, error) {
		if expr == "" {
			return nil, nil
		}
		f := field + "." + name
		if len(expr) > maxRegexLen {
			return nil, configErr(f, "must be at most %d bytes", maxRegexLen)
		}
		re, err := regexp.Compile(expr)
		if err != nil {
			return nil, configErr(f, "invalid regular expression: %v", err)
		}
		for _, g := range re.SubexpNames() {
			if g == "" {
				continue
			}
			if isBuiltin(g) {
				return nil, configErr(f, "group name %q clashes with the built-in placeholder {%s}", g, g)
			}
			if groups[g] {
				return nil, configErr(f, "group name %q is used twice in this rule", g)
			}
			groups[g] = true
		}
		return re, nil
	}
	var err error
	if r.from, err = compile("from_regex", rc.FromRegex); err != nil {
		return nil, err
	}
	if r.subject, err = compile("subject_regex", rc.SubjectRegex); err != nil {
		return nil, err
	}
	if r.body, err = compile("body_regex", rc.BodyRegex); err != nil {
		return nil, err
	}
	if r.from == nil && r.subject == nil && r.body == nil {
		return nil, configErr(field, "at least one of from_regex, subject_regex, body_regex is required")
	}

	known := func(name string) bool { return isBuiltin(name) || groups[name] }
	tmpl := func(name, s string) (collector.Template, error) {
		t, err := collector.ParseTemplate(s, known)
		if err != nil {
			return collector.Template{}, configErr(field+"."+name, "%v", err)
		}
		return t, nil
	}
	if r.key, err = tmpl("stable_key", rc.StableKey); err != nil {
		return nil, err
	}

	if r.action == ActionResolve {
		if r.key.Empty() {
			return nil, configErr(field+".stable_key", "is required for a resolve rule (it names the issue to resolve)")
		}
		for _, f := range []struct {
			name string
			set  bool
		}{
			{"severity", rc.Severity != ""}, {"title", rc.Title != ""}, {"detail", rc.Detail != ""},
			{"ttl_hours", rc.TTLHours != nil}, {"route_tags", rc.RouteTags != nil},
		} {
			if f.set {
				return nil, configErr(field+"."+f.name, "is not allowed on a resolve rule")
			}
		}
		return r, nil
	}

	if r.key.Empty() {
		r.key = collector.LiteralTemplate(r.name)
	}
	r.severity = protocol.Severity(rc.Severity)
	if !r.severity.Valid() {
		return nil, configErr(field+".severity", `must be "info", "warn" or "critical"`)
	}
	if strings.TrimSpace(rc.Title) == "" {
		return nil, configErr(field+".title", "is required for an open rule")
	}
	if r.title, err = tmpl("title", rc.Title); err != nil {
		return nil, err
	}
	if r.detail, err = tmpl("detail", rc.Detail); err != nil {
		return nil, err
	}
	if rc.TTLHours != nil {
		if *rc.TTLHours < 1 || *rc.TTLHours > MaxTTLHours {
			return nil, configErr(field+".ttl_hours", "must be in [1, %d]", MaxTTLHours)
		}
		r.ttl = time.Duration(*rc.TTLHours) * time.Hour
	}
	if rc.RouteTags != nil {
		if err := protocol.ValidateRouteTags(rc.RouteTags); err != nil {
			return nil, configErr(field+".route_tags", "%v", err)
		}
		r.routeTags = slices.Clone(rc.RouteTags)
		slices.Sort(r.routeTags)
	}
	return r, nil
}
