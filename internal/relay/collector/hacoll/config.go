package hacoll

import (
	"fmt"
	"io"
	"math"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/zeroaggro/zeroaggro/internal/relay/collector"
	"github.com/zeroaggro/zeroaggro/internal/relay/haclient"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// Limits and defaults of the Home Assistant collector.
const (
	// MaxForSec bounds every for_sec (one week).
	MaxForSec = 7 * 24 * 3600

	DefaultUnavailableForSec = 900
	DefaultLowBatteryForSec  = 3600
	DefaultUpdatesForSec     = 3600
	DefaultLowBatteryBelow   = 15.0

	maxRules       = 200
	maxListEntries = 64
	maxPatternLen  = 256
	maxStates      = 32
)

// Preset names; they appear in stable keys ("preset:<name>:<entity_id>").
const (
	presetUnavailable = "unavailable"
	presetLowBattery  = "low_battery"
	presetUpdates     = "updates"
)

// Config is the "home_assistant" block of a relay collector as decoded
// from the relay config (strict JSON). The access token is a secret
// reference (token_file or token_env) that the config package resolves;
// pass the result to Compile. The connection fields are those of
// haclient.Config (see Connection); they are spelled out, not embedded,
// so a composite literal can set them by name.
type Config struct {
	URL               string        `json:"url"`
	AllowInsecureHTTP bool          `json:"allow_insecure_http"`
	CAFile            string        `json:"ca_file"`
	ServerName        string        `json:"server_name"`
	TokenFile         string        `json:"token_file"`
	TokenEnv          string        `json:"token_env"`
	Presets           PresetsConfig `json:"presets"`
	Rules             []RuleConfig  `json:"rules"`
}

// PresetsConfig holds the built-in presets. A preset is on when its block
// is present, unless it says "enabled": false.
type PresetsConfig struct {
	Unavailable *EntityPresetConfig `json:"unavailable"`
	LowBattery  *LowBatteryConfig   `json:"low_battery"`
	Repairs     *RepairsConfig      `json:"repairs"`
	Updates     *EntityPresetConfig `json:"updates"`
}

// EntityPresetConfig tunes a preset that checks entity states.
type EntityPresetConfig struct {
	Enabled   *bool        `json:"enabled"`
	Severity  string       `json:"severity"`
	ForSec    *int         `json:"for_sec"`
	Exclude   *MatchConfig `json:"exclude"`
	RouteTags []string     `json:"route_tags"`
}

// LowBatteryConfig tunes the low_battery preset.
type LowBatteryConfig struct {
	EntityPresetConfig
	Below *float64 `json:"below"`
}

// RepairsConfig tunes the repairs preset.
type RepairsConfig struct {
	Enabled        *bool    `json:"enabled"`
	IncludeIgnored bool     `json:"include_ignored"`
	Severity       string   `json:"severity"`
	ForSec         *int     `json:"for_sec"`
	ExcludeDomains []string `json:"exclude_domains"`
	ExcludeIssues  []string `json:"exclude_issues"`
	RouteTags      []string `json:"route_tags"`
}

// MatchConfig selects entities. entity_id holds path.Match globs; domain
// and device_class match exactly (case-insensitive); area and label match
// an ID or a name (case-insensitive).
type MatchConfig struct {
	EntityID    []string `json:"entity_id"`
	Domain      []string `json:"domain"`
	DeviceClass []string `json:"device_class"`
	Area        []string `json:"area"`
	Label       []string `json:"label"`
}

// ConditionConfig is a rule's condition: states, or one numeric bound.
type ConditionConfig struct {
	States []string `json:"states"`
	Below  *float64 `json:"below"`
	Above  *float64 `json:"above"`
	ForSec int      `json:"for_sec"`
}

// RuleConfig is one user rule.
type RuleConfig struct {
	Name      string          `json:"name"`
	Select    MatchConfig     `json:"select"`
	Exclude   *MatchConfig    `json:"exclude"`
	Condition ConditionConfig `json:"condition"`
	Severity  string          `json:"severity"`
	Title     string          `json:"title"`
	Detail    string          `json:"detail"`
	RouteTags []string        `json:"route_tags"`
}

// Settings is a compiled, validated Home Assistant collector config. Build
// it with Compile.
type Settings struct {
	conn    *haclient.Settings
	rules   []*entityRule
	repairs *repairsPreset
	needs   needs
}

// String, GoString and Format print only the scheme and host: Go's fmt
// cannot reach the token's own redacting methods through an unexported
// field, so Settings must never be printed field by field. They have
// value receivers so a dereferenced Settings is covered too.
func (s Settings) String() string {
	origin := ""
	if s.conn != nil {
		origin = s.conn.Origin()
	}
	return "hacoll.Settings{" + origin + "}"
}
func (s Settings) GoString() string { return s.String() }
func (s Settings) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, s.String())
}

// Origin returns scheme://host[:port] of the configured URL.
func (s *Settings) Origin() string { return s.conn.Origin() }

// WebSocketURL returns the URL of the WebSocket API (http/https scheme).
func (s *Settings) WebSocketURL() string { return s.conn.WebSocketURL() }

// Connection returns the compiled connection (URL, TLS, token), for a
// Home Assistant sink that reuses this collector's connection.
func (s *Settings) Connection() *haclient.Settings { return s.conn }

// Connection returns the connection part of c.
func (c Config) Connection() haclient.Config {
	return haclient.Config{
		URL:               c.URL,
		AllowInsecureHTTP: c.AllowInsecureHTTP,
		CAFile:            c.CAFile,
		ServerName:        c.ServerName,
		TokenFile:         c.TokenFile,
		TokenEnv:          c.TokenEnv,
	}
}

// needs says which Home Assistant commands a Collect sends.
type needs struct {
	states  bool // get_states
	areas   bool // entity + device + area registries
	labels  bool // entity + device + label registries
	repairs bool // repairs/list_issues
}

func (n needs) registry() bool { return n.areas || n.labels }

// configErr names a field relative to the home_assistant block.
func configErr(field, format string, args ...any) error {
	return fmt.Errorf("%s: %s", field, fmt.Sprintf(format, args...))
}

// Compile validates c and compiles it. token is the resolved token_file /
// token_env secret. Errors name the field relative to the home_assistant
// block (e.g. "rules[0].select.entity_id[1]") and never contain the token.
func (c Config) Compile(token collector.Secret) (*Settings, error) {
	conn, err := c.Connection().Compile(token)
	if err != nil {
		return nil, err
	}
	s := &Settings{conn: conn}

	p := c.Presets
	if p.Unavailable != nil && enabled(p.Unavailable.Enabled) {
		r, err := p.Unavailable.compile("presets.unavailable", presetUnavailable, protocol.SeverityWarn, DefaultUnavailableForSec,
			[]alternative{{cond: condition{states: []string{"unavailable"}}}})
		if err != nil {
			return nil, err
		}
		s.rules = append(s.rules, r)
	}
	if p.LowBattery != nil && enabled(p.LowBattery.Enabled) {
		below := DefaultLowBatteryBelow
		if p.LowBattery.Below != nil {
			below = *p.LowBattery.Below
			if !finite(below) {
				return nil, configErr("presets.low_battery.below", "must be a finite number")
			}
		}
		r, err := p.LowBattery.compile("presets.low_battery", presetLowBattery, protocol.SeverityWarn, DefaultLowBatteryForSec,
			[]alternative{
				{sel: matcher{domain: []string{"sensor"}, deviceClass: []string{"battery"}}, unit: "%", cond: condition{below: &below}},
				{sel: matcher{domain: []string{"binary_sensor"}, deviceClass: []string{"battery"}}, cond: condition{states: []string{"on"}}},
			})
		if err != nil {
			return nil, err
		}
		s.rules = append(s.rules, r)
	}
	if p.Updates != nil && enabled(p.Updates.Enabled) {
		r, err := p.Updates.compile("presets.updates", presetUpdates, protocol.SeverityInfo, DefaultUpdatesForSec,
			[]alternative{{sel: matcher{domain: []string{"update"}}, cond: condition{states: []string{"on"}}}})
		if err != nil {
			return nil, err
		}
		s.rules = append(s.rules, r)
	}
	if p.Repairs != nil && enabled(p.Repairs.Enabled) {
		rp, err := p.Repairs.compile("presets.repairs")
		if err != nil {
			return nil, err
		}
		s.repairs = rp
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
		s.rules = append(s.rules, r)
	}
	if len(s.rules) == 0 && s.repairs == nil {
		return nil, configErr("presets", "at least one enabled preset or rule is required")
	}

	s.needs.states = len(s.rules) > 0
	s.needs.repairs = s.repairs != nil
	for _, r := range s.rules {
		a, l := r.uses()
		s.needs.areas = s.needs.areas || a
		s.needs.labels = s.needs.labels || l
	}
	return s, nil
}

func enabled(b *bool) bool { return b == nil || *b }

func finite(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }

// presetBase compiles severity, for_sec, exclude and route_tags of a
// preset.
func presetBase(field, sev string, defSev protocol.Severity, forSec *int, defFor int, tags []string) (protocol.Severity, time.Duration, []string, error) {
	severity := defSev
	if sev != "" {
		severity = protocol.Severity(sev)
		if !severity.Valid() {
			return "", 0, nil, configErr(field+".severity", `must be "info", "warn" or "critical"`)
		}
	}
	f := defFor
	if forSec != nil {
		f = *forSec
	}
	d, err := compileForSec(field+".for_sec", f)
	if err != nil {
		return "", 0, nil, err
	}
	rt, err := compileRouteTags(field+".route_tags", tags)
	if err != nil {
		return "", 0, nil, err
	}
	return severity, d, rt, nil
}

func (pc *EntityPresetConfig) compile(field, name string, defSev protocol.Severity, defFor int, alts []alternative) (*entityRule, error) {
	sev, forDur, tags, err := presetBase(field, pc.Severity, defSev, pc.ForSec, defFor, pc.RouteTags)
	if err != nil {
		return nil, err
	}
	r := &entityRule{
		name:      name,
		keyPrefix: "preset:" + name + ":",
		alts:      alts,
		severity:  sev,
		forDur:    forDur,
		routeTags: tags,
		preset:    name,
	}
	if pc.Exclude != nil {
		if r.exclude, err = pc.Exclude.compile(field + ".exclude"); err != nil {
			return nil, err
		}
	}
	if r.title, err = parseTemplate(field+".title", presetTitle[name]); err != nil {
		return nil, err
	}
	return r, nil
}

// presetTitle is the stable default title of each entity preset.
var presetTitle = map[string]string{
	presetUnavailable: "Unavailable: {name}",
	presetLowBattery:  "Low battery: {name}",
	presetUpdates:     "Update available: {name}",
}

func (rc *RepairsConfig) compile(field string) (*repairsPreset, error) {
	var sev protocol.Severity
	if rc.Severity != "" {
		sev = protocol.Severity(rc.Severity)
		if !sev.Valid() {
			return nil, configErr(field+".severity", `must be "info", "warn" or "critical"`)
		}
	}
	f := 0
	if rc.ForSec != nil {
		f = *rc.ForSec
	}
	d, err := compileForSec(field+".for_sec", f)
	if err != nil {
		return nil, err
	}
	tags, err := compileRouteTags(field+".route_tags", rc.RouteTags)
	if err != nil {
		return nil, err
	}
	rp := &repairsPreset{includeIgnored: rc.IncludeIgnored, severity: sev, forDur: d, routeTags: tags}
	if rp.excludeDomains, err = compileList(field+".exclude_domains", rc.ExcludeDomains, false); err != nil {
		return nil, err
	}
	if len(rc.ExcludeIssues) > maxListEntries {
		return nil, configErr(field+".exclude_issues", "must have at most %d entries", maxListEntries)
	}
	for i, e := range rc.ExcludeIssues {
		f := fmt.Sprintf("%s.exclude_issues[%d]", field, i)
		dom, issue, ok := strings.Cut(e, ":")
		if !ok || dom == "" || issue == "" {
			return nil, configErr(f, `must be "<domain glob>:<issue_id glob>"`)
		}
		if err := checkPattern(f, e); err != nil {
			return nil, err
		}
		if err := checkGlob(f, dom); err != nil {
			return nil, err
		}
		if err := checkGlob(f, issue); err != nil {
			return nil, err
		}
		rp.excludeIssues = append(rp.excludeIssues, issueGlob{domain: dom, issue: issue})
	}
	return rp, nil
}

// ruleNameRe is the rule name alphabet. The name goes into stable keys
// ("rule:<name>:<entity_id>"): without ":" and characters SanitizeKey
// drops, the keys of two rules can never collide.
var ruleNameRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

func (rc RuleConfig) compile(field string) (*entityRule, error) {
	if !ruleNameRe.MatchString(rc.Name) {
		return nil, configErr(field+".name", "must be 1..64 characters of A-Z, a-z, 0-9, '_', '.' and '-'")
	}
	r := &entityRule{name: rc.Name, keyPrefix: "rule:" + rc.Name + ":"}
	sel, err := rc.Select.compile(field + ".select")
	if err != nil {
		return nil, err
	}
	if sel.empty() {
		return nil, configErr(field+".select", "needs at least one of entity_id, domain, device_class, area, label")
	}
	if rc.Exclude != nil {
		if r.exclude, err = rc.Exclude.compile(field + ".exclude"); err != nil {
			return nil, err
		}
	}
	cond, err := rc.Condition.compile(field + ".condition")
	if err != nil {
		return nil, err
	}
	r.alts = []alternative{{sel: sel, cond: cond}}
	if r.forDur, err = compileForSec(field+".condition.for_sec", rc.Condition.ForSec); err != nil {
		return nil, err
	}
	r.severity = protocol.Severity(rc.Severity)
	if !r.severity.Valid() {
		return nil, configErr(field+".severity", `must be "info", "warn" or "critical"`)
	}
	if strings.TrimSpace(rc.Title) == "" {
		return nil, configErr(field+".title", "is required")
	}
	if r.title, err = parseTemplate(field+".title", rc.Title); err != nil {
		return nil, err
	}
	if r.detail, err = parseTemplate(field+".detail", rc.Detail); err != nil {
		return nil, err
	}
	if r.routeTags, err = compileRouteTags(field+".route_tags", rc.RouteTags); err != nil {
		return nil, err
	}
	return r, nil
}

func parseTemplate(field, s string) (collector.Template, error) {
	t, err := collector.ParseTemplate(s, isPlaceholder)
	if err != nil {
		return collector.Template{}, configErr(field, "%v", err)
	}
	return t, nil
}

func (cc ConditionConfig) compile(field string) (condition, error) {
	var c condition
	numeric := cc.Below != nil || cc.Above != nil
	switch {
	case len(cc.States) > 0 && numeric:
		return c, configErr(field, "set either states or below/above, not both")
	case cc.Below != nil && cc.Above != nil:
		return c, configErr(field, "set either below or above, not both")
	case len(cc.States) == 0 && !numeric:
		return c, configErr(field, "needs states, below or above")
	}
	if len(cc.States) > maxStates {
		return c, configErr(field+".states", "must have at most %d entries", maxStates)
	}
	for i, st := range cc.States {
		if err := checkPattern(fmt.Sprintf("%s.states[%d]", field, i), st); err != nil {
			return c, err
		}
	}
	c.states = slices.Clone(cc.States)
	for _, b := range []struct {
		name string
		v    *float64
	}{{"below", cc.Below}, {"above", cc.Above}} {
		if b.v != nil && !finite(*b.v) {
			return c, configErr(field+"."+b.name, "must be a finite number")
		}
	}
	c.below, c.above = cc.Below, cc.Above
	return c, nil
}

func (mc *MatchConfig) compile(field string) (matcher, error) {
	var (
		m   matcher
		err error
	)
	if m.entityID, err = compileList(field+".entity_id", mc.EntityID, true); err != nil {
		return m, err
	}
	if m.domain, err = compileList(field+".domain", mc.Domain, false); err != nil {
		return m, err
	}
	if m.deviceClass, err = compileList(field+".device_class", mc.DeviceClass, false); err != nil {
		return m, err
	}
	if m.area, err = compileList(field+".area", mc.Area, false); err != nil {
		return m, err
	}
	if m.label, err = compileList(field+".label", mc.Label, false); err != nil {
		return m, err
	}
	return m, nil
}

// compileList validates a selector list and lowercases it (Home Assistant
// IDs are lowercase; names match case-insensitively).
func compileList(field string, in []string, glob bool) ([]string, error) {
	if len(in) > maxListEntries {
		return nil, configErr(field, "must have at most %d entries", maxListEntries)
	}
	var out []string
	for i, v := range in {
		f := fmt.Sprintf("%s[%d]", field, i)
		if err := checkPattern(f, v); err != nil {
			return nil, err
		}
		if glob {
			if err := checkGlob(f, v); err != nil {
				return nil, err
			}
		}
		out = append(out, strings.ToLower(v))
	}
	return out, nil
}

func checkPattern(field, v string) error {
	if v == "" || len(v) > maxPatternLen || strings.ContainsFunc(v, unicode.IsControl) {
		return configErr(field, "must be 1..%d bytes without control characters", maxPatternLen)
	}
	return nil
}

func checkGlob(field, pattern string) error {
	// path.Match reports a malformed pattern only when matching reaches
	// it; matching the pattern against itself reaches every part.
	if _, err := path.Match(pattern, pattern); err != nil {
		return configErr(field, "invalid glob %q", pattern)
	}
	if _, err := path.Match(pattern, ""); err != nil {
		return configErr(field, "invalid glob %q", pattern)
	}
	return nil
}

func compileForSec(field string, v int) (time.Duration, error) {
	if v < 0 || v > MaxForSec {
		return 0, configErr(field, "must be in [0, %d]", MaxForSec)
	}
	return time.Duration(v) * time.Second, nil
}

func compileRouteTags(field string, tags []string) ([]string, error) {
	if tags == nil {
		return nil, nil
	}
	if err := protocol.ValidateRouteTags(tags); err != nil {
		return nil, configErr(field, "%v", err)
	}
	out := slices.Clone(tags)
	slices.Sort(out)
	return out, nil
}
