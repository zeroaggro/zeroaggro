package config

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/zeroaggro/zeroaggro/internal/relay/haclient"
	"github.com/zeroaggro/zeroaggro/internal/relay/hasink"
)

// SinkHomeAssistant is the Home Assistant notifications sink (#147). It is
// relay-only: the cloud refuses the type.
const SinkHomeAssistant SinkType = "home_assistant"

// HomeAssistantSink is a home_assistant block: persistent notifications
// in one Home Assistant instance, reached through a configured Home
// Assistant collector's connection (collector) or its own (url, …,
// token_file | token_env).
type HomeAssistantSink struct {
	// Conn is the compiled connection; it holds the token. Pass it only to
	// hasink.New.
	Conn *haclient.Settings
	// Collector is the ID of the collector whose connection is reused, ""
	// for the sink's own.
	Collector string
	// NotifyService is the optional "notify.<service>" for loud critical
	// pushes (hasink.ValidateNotifyService passes); "" = none.
	NotifyService string
}

// String, GoString, Format and LogValue print the origin, the collector
// reference and the notify service, never the token.
func (h HomeAssistantSink) String() string {
	origin := ""
	if h.Conn != nil {
		origin = h.Conn.Origin()
	}
	return fmt.Sprintf("config.HomeAssistantSink{Origin:%q, Collector:%q, NotifyService:%q}", origin, h.Collector, h.NotifyService)
}
func (h HomeAssistantSink) GoString() string { return h.String() }
func (h HomeAssistantSink) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, h.String())
}
func (h HomeAssistantSink) LogValue() slog.Value { return slog.StringValue(h.String()) }

// rawHomeAssistantSink is the home_assistant block: exactly one of
// collector or the connection fields of haclient.Config.
type rawHomeAssistantSink struct {
	Collector     string `json:"collector"`
	NotifyService string `json:"notify_service"`
	haclient.Config
}

// haConnFields are the JSON names of haclient.Config's connection fields.
var haConnFields = func() []string {
	var out []string
	t := reflect.TypeFor[haclient.Config]()
	for i := range t.NumField() {
		if name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ","); name != "" && name != "-" {
			out = append(out, name)
		}
	}
	return out
}()

// checkHABlockFields checks which keys the home_assistant block of the
// sink object fields has, before the strict decode: an inline token is
// refused (so the error never echoes the value), and so is collector
// together with any connection field, even an empty one.
func checkHABlockFields(path string, fields map[string]json.RawMessage) error {
	block := []string{string(SinkHomeAssistant)}
	prefix := path + "." + string(SinkHomeAssistant) + "."
	// encoding/json matches field names case-insensitively, so "URL" next
	// to collector would slip past the exact checks below: refuse every
	// other spelling of a known key.
	var keys map[string]json.RawMessage
	_ = json.Unmarshal(fields[string(SinkHomeAssistant)], &keys) // not an object: the strict decode reports it
	known := slices.Concat([]string{"collector", "notify_service"}, haConnFields, haclient.InlineTokenFields)
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		for _, n := range known {
			if k != n && strings.EqualFold(k, n) {
				return fieldErr(prefix+k, "unknown field; field names are case-sensitive, use %q", n)
			}
		}
	}
	for _, f := range haclient.InlineTokenFields {
		if hasField(fields, block, f) {
			return fieldErr(prefix+f, "inline secrets are not accepted; use token_file or token_env")
		}
	}
	if !hasField(fields, block, "collector") {
		return nil
	}
	for _, f := range haConnFields {
		if hasField(fields, block, f) {
			return fieldErr(prefix+f, "not allowed with collector: set either collector or the connection fields (url, token_file, …), not both")
		}
	}
	return nil
}

func (rh *rawHomeAssistantSink) compile(block string, collectors []Collector) (*HomeAssistantSink, error) {
	if err := hasink.ValidateNotifyService(rh.NotifyService); err != nil {
		return nil, fieldErr(block+".notify_service", "%v", err)
	}
	h := &HomeAssistantSink{Collector: rh.Collector, NotifyService: rh.NotifyService}
	// checkHABlockFields already refused collector with connection fields.
	switch {
	case rh.Collector == "" && rh.Config == haclient.Config{}:
		return nil, fieldErr(block+".collector", "set collector (the id of a Home Assistant collector) or the connection fields url and token_file or token_env")
	case rh.Collector != "":
		for _, c := range collectors {
			if c.ID != rh.Collector {
				continue
			}
			if c.HomeAssistant == nil {
				return nil, fieldErr(block+".collector", "collector %q is not a Home Assistant collector", rh.Collector)
			}
			h.Conn = c.HomeAssistant.Connection()
			return h, nil
		}
		return nil, fieldErr(block+".collector", "no collector with id %q", rh.Collector)
	}
	tok, err := loadSecretRef(block+".token", rh.TokenFile, rh.TokenEnv)
	if err != nil {
		return nil, err
	}
	if h.Conn, err = rh.Config.Compile(tok); err != nil {
		return nil, fmt.Errorf("config: %s.%w", block, err)
	}
	return h, nil
}
