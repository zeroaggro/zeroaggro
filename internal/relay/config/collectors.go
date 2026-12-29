package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/zeroaggro/zeroaggro/internal/relay/collector"
	"github.com/zeroaggro/zeroaggro/internal/relay/collector/hacoll"
	"github.com/zeroaggro/zeroaggro/internal/relay/collector/imapcoll"
	"github.com/zeroaggro/zeroaggro/internal/relay/haclient"
)

// Collector bounds.
const (
	DefaultCollectorIntervalSec = 300
	MinCollectorIntervalSec     = 60
	MaxCollectorIntervalSec     = 86400

	// MaxSecretFileBytes bounds a secret read from a *_file reference.
	MaxSecretFileBytes = 4096
)

// Collector is one configured relay-local collector (ADR 0006). Exactly one
// kind field is set.
type Collector struct {
	// ID is the collector ID (collector.ValidateID passes).
	ID string
	// Name is the display name (ID if unset).
	Name string
	// Interval is the time between checks.
	Interval time.Duration
	// RouteTags route the health issue and are the default route tags of
	// the collector's issues, sorted.
	RouteTags []string
	// IMAP is the compiled imap block.
	IMAP *imapcoll.Settings
	// HomeAssistant is the compiled home_assistant block.
	HomeAssistant *hacoll.Settings
}

// collectorKinds are the kind blocks a collector may have (exactly one).
var collectorKinds = []string{"home_assistant", "imap"}

// collectorFields are the fields every collector has besides its kind.
var collectorFields = []string{"id", "name", "interval_sec", "route_tags"}

type rawCollector struct {
	ID            string           `json:"id"`
	Name          string           `json:"name"`
	IntervalSec   *int             `json:"interval_sec"`
	RouteTags     []string         `json:"route_tags"`
	IMAP          *imapcoll.Config `json:"imap"`
	HomeAssistant *hacoll.Config   `json:"home_assistant"`
}

// parseCollectors validates the collectors[] entries.
func parseCollectors(raws []json.RawMessage) ([]Collector, error) {
	var out []Collector
	ids := map[string]bool{}
	for i, raw := range raws {
		path := fmt.Sprintf("collectors[%d]", i)
		c, err := parseCollector(path, raw)
		if err != nil {
			return nil, err
		}
		if c.ID == UpdateCollectorID {
			return nil, fieldErr(path+".id", "%q is reserved for the relay's own updates", c.ID)
		}
		if ids[c.ID] {
			return nil, fieldErr(path+".id", "duplicate collector id %q", c.ID)
		}
		ids[c.ID] = true
		out = append(out, c)
	}
	return out, nil
}

func parseCollector(path string, raw json.RawMessage) (Collector, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return Collector{}, fieldErr(path, "must be an object")
	}
	names := make([]string, 0, len(fields))
	for k := range fields {
		names = append(names, k)
	}
	slices.Sort(names)
	var kinds []string
	for _, k := range names {
		switch {
		case slices.Contains(collectorKinds, k):
			kinds = append(kinds, k)
		case !slices.Contains(collectorFields, k):
			return Collector{}, fieldErr(path, "unknown field or collector kind %q (kinds: %s)", k, strings.Join(collectorKinds, ", "))
		}
	}
	if len(kinds) != 1 {
		return Collector{}, fieldErr(path, "needs exactly one collector kind block (one of: %s)", strings.Join(collectorKinds, ", "))
	}

	// Inline secrets are rejected by name before the strict decode, so the
	// error says what to use instead (and never echoes the value).
	inlineSecrets := []struct{ kind, field, use string }{
		{"imap", "password", "password_file or password_env"},
	}
	for _, f := range haclient.InlineTokenFields {
		inlineSecrets = append(inlineSecrets, struct{ kind, field, use string }{"home_assistant", f, "token_file or token_env"})
	}
	for _, in := range inlineSecrets {
		var block map[string]json.RawMessage
		if raw, ok := fields[in.kind]; ok && json.Unmarshal(raw, &block) == nil {
			if _, inline := block[in.field]; inline {
				return Collector{}, fieldErr(path+"."+in.kind+"."+in.field, "inline secrets are not accepted; use %s", in.use)
			}
		}
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var rc rawCollector
	if err := dec.Decode(&rc); err != nil {
		return Collector{}, fieldErr(path, "%v", sanitizeDecodeErr(err))
	}

	if err := collector.ValidateID(rc.ID); err != nil {
		return Collector{}, fieldErr(path+".id", "%v", err)
	}
	c := Collector{ID: rc.ID, Name: rc.Name, Interval: DefaultCollectorIntervalSec * time.Second}
	if c.Name == "" {
		c.Name = rc.ID
	}
	if strings.ContainsFunc(c.Name, unicode.IsControl) {
		return Collector{}, fieldErr(path+".name", "must not contain control characters")
	}
	if v := rc.IntervalSec; v != nil {
		if *v < MinCollectorIntervalSec || *v > MaxCollectorIntervalSec {
			return Collector{}, fieldErr(path+".interval_sec", "must be in [%d, %d]", MinCollectorIntervalSec, MaxCollectorIntervalSec)
		}
		c.Interval = time.Duration(*v) * time.Second
	}
	tags, err := validRouteTags(path+".route_tags", rc.RouteTags)
	if err != nil {
		return Collector{}, err
	}
	c.RouteTags = tags

	switch kinds[0] {
	case "imap":
		if rc.IMAP == nil {
			return Collector{}, fieldErr(path+".imap", "must be an object")
		}
		pw, err := loadSecretRef(path+".imap.password", rc.IMAP.PasswordFile, rc.IMAP.PasswordEnv)
		if err != nil {
			return Collector{}, err
		}
		s, err := rc.IMAP.Compile(pw)
		if err != nil {
			return Collector{}, fmt.Errorf("config: %s.imap.%w", path, err)
		}
		c.IMAP = s
	case "home_assistant":
		if rc.HomeAssistant == nil {
			return Collector{}, fieldErr(path+".home_assistant", "must be an object")
		}
		tok, err := loadSecretRef(path+".home_assistant.token", rc.HomeAssistant.TokenFile, rc.HomeAssistant.TokenEnv)
		if err != nil {
			return Collector{}, err
		}
		s, err := rc.HomeAssistant.Compile(tok)
		if err != nil {
			return Collector{}, fmt.Errorf("config: %s.home_assistant.%w", path, err)
		}
		c.HomeAssistant = s
	}
	return c, nil
}

// Secret is what adapters receive as a credential.
var _ collector.Secret = Secret{}

// loadSecretRef resolves a secret given by reference, as the config field
// pair <field>_file / <field>_env (exactly one must be set). It is read once,
// here, at config load:
//
//   - <field>_file: the file's content; one trailing "\n" or "\r\n" is
//     stripped, and the rest must be 1..MaxSecretFileBytes bytes without
//     control characters;
//   - <field>_env: the environment variable, which must be set and non-empty.
//
// Errors name the field and the file path or variable name, never the value.
func loadSecretRef(field, file, env string) (Secret, error) {
	fileField, envField := field+"_file", field+"_env"
	short := field[strings.LastIndexByte(field, '.')+1:]
	switch {
	case file != "" && env != "":
		return Secret{}, fieldErr(field, "set either %s_file or %s_env, not both", short, short)
	case file != "":
		v, err := readSecretFile(file)
		if err != nil {
			return Secret{}, fieldErr(fileField, "%v", err)
		}
		return NewSecret(v), nil
	case env != "":
		v, ok := os.LookupEnv(env)
		if !ok {
			return Secret{}, fieldErr(envField, "environment variable %s is not set", env)
		}
		if v == "" {
			return Secret{}, fieldErr(envField, "environment variable %s is empty", env)
		}
		return NewSecret(v), nil
	}
	return Secret{}, fieldErr(field, "%s_file or %s_env is required", short, short)
}

func readSecretFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	// Room for the limit plus a trailing "\r\n", and one byte to detect more.
	data, err := io.ReadAll(io.LimitReader(f, MaxSecretFileBytes+3))
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	s := string(data)
	if t, ok := strings.CutSuffix(s, "\r\n"); ok {
		s = t
	} else {
		s = strings.TrimSuffix(s, "\n")
	}
	switch {
	case s == "":
		return "", fmt.Errorf("%s is empty", path)
	case len(s) > MaxSecretFileBytes:
		return "", fmt.Errorf("%s holds more than %d bytes", path, MaxSecretFileBytes)
	case strings.ContainsFunc(s, unicode.IsControl):
		return "", fmt.Errorf("%s contains control characters (only one trailing newline is stripped)", path)
	}
	return s, nil
}
