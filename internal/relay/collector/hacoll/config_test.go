package hacoll_test

import (
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/zeroaggro/zeroaggro/internal/relay/collector/hacoll"
	"github.com/zeroaggro/zeroaggro/internal/relay/haclient"
)

func TestCompileURL(t *testing.T) {
	cases := []struct {
		url, origin, ws string
		insecure        bool
	}{
		{"https://ha.home.arpa:8123", "https://ha.home.arpa:8123", "https://ha.home.arpa:8123/api/websocket", false},
		{"https://HA.Home.Arpa/", "https://ha.home.arpa", "https://ha.home.arpa/api/websocket", false},
		{"https://proxy.example/ha/", "https://proxy.example", "https://proxy.example/ha/api/websocket", false},
		{"https://proxy.example/ha/api/websocket", "https://proxy.example", "https://proxy.example/ha/api/websocket", false},
		{"http://192.168.1.10:8123", "http://192.168.1.10:8123", "http://192.168.1.10:8123/api/websocket", true},
		{"https://[fd00::10]:8123", "https://[fd00::10]:8123", "https://[fd00::10]:8123/api/websocket", false},
	}
	for _, tc := range cases {
		s, err := hacoll.Config{URL: tc.url, AllowInsecureHTTP: tc.insecure, Presets: unavailablePreset()}.Compile(secret(testToken))
		if err != nil {
			t.Fatalf("%s: %v", tc.url, err)
		}
		if s.Origin() != tc.origin || s.WebSocketURL() != tc.ws {
			t.Fatalf("%s: origin %s ws %s", tc.url, s.Origin(), s.WebSocketURL())
		}
	}
}

func TestCompileErrors(t *testing.T) {
	ok := func() hacoll.Config {
		return hacoll.Config{URL: "https://ha.local:8123", Presets: unavailablePreset()}
	}
	neg := -1
	tooLong := hacoll.MaxForSec + 1
	inf := math.Inf(1)
	off := false
	cases := []struct {
		name  string
		mod   func(c *hacoll.Config)
		token string
		want  string
	}{
		{"no url", func(c *hacoll.Config) { c.URL = "" }, testToken, "url: is required"},
		{"ftp", func(c *hacoll.Config) { c.URL = "ftp://ha.local" }, testToken, "url: scheme must be https"},
		{"relative", func(c *hacoll.Config) { c.URL = "ha.local:8123" }, testToken, "url: "},
		{"userinfo", func(c *hacoll.Config) { c.URL = "https://user:" + testToken + "@ha.local" }, testToken, "url: must not contain user info"},
		{"query", func(c *hacoll.Config) { c.URL = "https://ha.local/?x=1" }, testToken, "url: must not have a query or fragment"},
		{"fragment", func(c *hacoll.Config) { c.URL = "https://ha.local/#x" }, testToken, "url: must not have a query or fragment"},
		{"port", func(c *hacoll.Config) { c.URL = "https://ha.local:99999" }, testToken, "url:"},
		{"dotdot", func(c *hacoll.Config) { c.URL = "https://ha.local/a/../b" }, testToken, "url: path must not contain"},
		{"http no opt-in", func(c *hacoll.Config) { c.URL = "http://ha.local" }, testToken, "url: http sends the token in cleartext"},
		{"http ca_file", func(c *hacoll.Config) { c.URL = "http://ha.local"; c.AllowInsecureHTTP = true; c.CAFile = "x" }, testToken, "ca_file: is only valid with an https url"},
		{"http server_name", func(c *hacoll.Config) { c.URL = "http://ha.local"; c.AllowInsecureHTTP = true; c.ServerName = "x" }, testToken, "server_name: is only valid"},
		{"missing ca", func(c *hacoll.Config) { c.CAFile = "does-not-exist.pem" }, testToken, "ca_file: "},
		{"no token", func(*hacoll.Config) {}, "", "token: token_file or token_env is required"},
		{"nothing enabled", func(c *hacoll.Config) {
			c.Presets = hacoll.PresetsConfig{Unavailable: &hacoll.EntityPresetConfig{Enabled: &off}}
		}, testToken,
			"presets: at least one enabled preset or rule is required"},
		{"preset severity", func(c *hacoll.Config) { c.Presets.Unavailable.Severity = "high" }, testToken, "presets.unavailable.severity"},
		{"preset for_sec", func(c *hacoll.Config) { c.Presets.Unavailable.ForSec = &neg }, testToken, "presets.unavailable.for_sec: must be in [0, 604800]"},
		{"preset for_sec high", func(c *hacoll.Config) { c.Presets.Unavailable.ForSec = &tooLong }, testToken, "presets.unavailable.for_sec"},
		{"preset exclude glob", func(c *hacoll.Config) {
			c.Presets.Unavailable.Exclude = &hacoll.MatchConfig{EntityID: []string{"light.["}}
		}, testToken,
			"presets.unavailable.exclude.entity_id[0]: invalid glob"},
		{"preset route tag", func(c *hacoll.Config) { c.Presets.Unavailable.RouteTags = []string{"Bad Tag"} }, testToken, "presets.unavailable.route_tags"},
		{"battery below", func(c *hacoll.Config) {
			c.Presets.LowBattery = &hacoll.LowBatteryConfig{Below: &inf}
		}, testToken, "presets.low_battery.below: must be a finite number"},
		{"repairs exclude", func(c *hacoll.Config) { c.Presets.Repairs = &hacoll.RepairsConfig{ExcludeIssues: []string{"nocolon"}} }, testToken,
			"presets.repairs.exclude_issues[0]"},
		{"repairs severity", func(c *hacoll.Config) { c.Presets.Repairs = &hacoll.RepairsConfig{Severity: "x"} }, testToken, "presets.repairs.severity"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := ok()
			tc.mod(&c)
			_, err := c.Compile(secret(tc.token))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), testToken) {
				t.Fatalf("token leaked: %v", err)
			}
		})
	}
}

func TestCompileRuleErrors(t *testing.T) {
	below, above := 10.0, 20.0
	good := func() hacoll.RuleConfig {
		return hacoll.RuleConfig{Name: "leak", Select: hacoll.MatchConfig{Domain: []string{"binary_sensor"}},
			Condition: hacoll.ConditionConfig{States: []string{"on"}}, Severity: "critical", Title: "Leak: {name}"}
	}
	cases := []struct {
		name string
		mod  func(r *hacoll.RuleConfig)
		want string
	}{
		{"no name", func(r *hacoll.RuleConfig) { r.Name = "" }, "rules[0].name"},
		{"control name", func(r *hacoll.RuleConfig) { r.Name = "a\nb" }, "rules[0].name"},
		{"colon in name", func(r *hacoll.RuleConfig) { r.Name = "a:b" }, "rules[0].name: must be 1..64 characters"},
		{"bidi in name", func(r *hacoll.RuleConfig) { r.Name = "a\u202Eb" }, "rules[0].name"},
		{"space in name", func(r *hacoll.RuleConfig) { r.Name = "a b" }, "rules[0].name"},
		{"long name", func(r *hacoll.RuleConfig) { r.Name = strings.Repeat("n", 65) }, "rules[0].name"},
		{"empty select", func(r *hacoll.RuleConfig) { r.Select = hacoll.MatchConfig{} }, "rules[0].select: needs at least one"},
		{"bad glob", func(r *hacoll.RuleConfig) { r.Select.EntityID = []string{"sensor.*", "[a-"} }, "rules[0].select.entity_id[1]: invalid glob"},
		{"empty entry", func(r *hacoll.RuleConfig) { r.Select.Area = []string{""} }, "rules[0].select.area[0]"},
		{"no condition", func(r *hacoll.RuleConfig) { r.Condition = hacoll.ConditionConfig{} }, "rules[0].condition: needs states, below or above"},
		{"both kinds", func(r *hacoll.RuleConfig) { r.Condition.Below = &below }, "rules[0].condition: set either states or below/above"},
		{"both bounds", func(r *hacoll.RuleConfig) { r.Condition = hacoll.ConditionConfig{Below: &below, Above: &above} }, "set either below or above"},
		{"for_sec", func(r *hacoll.RuleConfig) { r.Condition.ForSec = -1 }, "rules[0].condition.for_sec"},
		{"too many states", func(r *hacoll.RuleConfig) { r.Condition.States = make([]string, 33) }, "rules[0].condition.states: must have at most 32"},
		{"severity", func(r *hacoll.RuleConfig) { r.Severity = "" }, "rules[0].severity"},
		{"no title", func(r *hacoll.RuleConfig) { r.Title = " " }, "rules[0].title: is required"},
		{"bad placeholder", func(r *hacoll.RuleConfig) { r.Title = "{nope}" }, "rules[0].title: unknown placeholder {nope}"},
		{"bad detail", func(r *hacoll.RuleConfig) { r.Detail = "{name" }, "rules[0].detail: unclosed"},
		{"route tags", func(r *hacoll.RuleConfig) { r.RouteTags = []string{"UPPER"} }, "rules[0].route_tags"},
		{"exclude glob", func(r *hacoll.RuleConfig) { r.Exclude = &hacoll.MatchConfig{EntityID: []string{"\\"}} }, "rules[0].exclude.entity_id[0]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := good()
			tc.mod(&r)
			_, err := hacoll.Config{URL: "https://ha.local", Rules: []hacoll.RuleConfig{r}}.Compile(secret(testToken))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
	ok := good()
	ok.Name = "Leak_1.basement-" + strings.Repeat("x", 48)
	if _, err := (hacoll.Config{URL: "https://ha.local", Rules: []hacoll.RuleConfig{ok}}).Compile(secret(testToken)); err != nil {
		t.Fatalf("valid name: %v", err)
	}
	dup := []hacoll.RuleConfig{good(), good()}
	if _, err := (hacoll.Config{URL: "https://ha.local", Rules: dup}).Compile(secret(testToken)); err == nil ||
		!strings.Contains(err.Error(), `rules[1].name: duplicate rule name "leak"`) {
		t.Fatalf("dup: %v", err)
	}
	many := make([]hacoll.RuleConfig, 201)
	if _, err := (hacoll.Config{URL: "https://ha.local", Rules: many}).Compile(secret(testToken)); err == nil ||
		!strings.Contains(err.Error(), "rules: must have at most 200") {
		t.Fatalf("many: %v", err)
	}
}

// TestSettingsRedaction: fmt cannot reach the token's redacting methods
// through Settings' unexported field, so Settings prints only its origin
// with every verb, as a value and as a pointer.
func TestSettingsRedaction(t *testing.T) {
	s, err := hacoll.Config{URL: "https://ha.local:8123", Presets: unavailablePreset()}.Compile(secret(testToken))
	if err != nil {
		t.Fatal(err)
	}
	type holder struct {
		S  *hacoll.Settings
		V  hacoll.Settings
		Ss []*hacoll.Settings
	}
	h := holder{S: s, V: *s, Ss: []*hacoll.Settings{s}}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d"} {
		for _, v := range []any{s, *s, h, &h} {
			out := fmt.Sprintf(verb, v)
			if strings.Contains(out, testToken) || strings.Contains(strings.ToLower(out), fmt.Sprintf("%x", testToken)) {
				t.Fatalf("%s prints the token: %s", verb, out)
			}
		}
	}
	if got := fmt.Sprint(s); got != "hacoll.Settings{https://ha.local:8123}" {
		t.Fatalf("String = %q", got)
	}
	c := hacoll.New(s, nil, nil)
	for _, verb := range []string{"%v", "%+v", "%#v"} {
		if out := fmt.Sprintf(verb, c); strings.Contains(out, testToken) {
			t.Fatalf("collector %s prints the token: %s", verb, out)
		}
	}
}

// TestConnectionCarriesEveryField fails when haclient.Config gains a field
// that hacoll.Config does not carry into Connection: such a field would be
// silently dropped for the collector (and for a sink that reuses its
// connection).
func TestConnectionCarriesEveryField(t *testing.T) {
	ct := reflect.TypeOf(haclient.Config{})
	cfg := reflect.New(reflect.TypeOf(hacoll.Config{})).Elem()
	for i := range ct.NumField() {
		f := ct.Field(i)
		dst := cfg.FieldByName(f.Name)
		if !dst.IsValid() || dst.Type() != f.Type || reflect.TypeOf(hacoll.Config{}).Field(fieldIndex(t, f.Name)).Tag.Get("json") != f.Tag.Get("json") {
			t.Fatalf("hacoll.Config has no field %s %s with tag %q", f.Name, f.Type, f.Tag.Get("json"))
		}
		switch f.Type.Kind() {
		case reflect.String:
			dst.SetString("v-" + f.Name)
		case reflect.Bool:
			dst.SetBool(true)
		default:
			t.Fatalf("field %s: unhandled type %s, extend this test", f.Name, f.Type)
		}
	}
	got := reflect.ValueOf(cfg.Interface().(hacoll.Config).Connection())
	for i := range ct.NumField() {
		if want := cfg.FieldByName(ct.Field(i).Name).Interface(); got.Field(i).Interface() != want {
			t.Fatalf("Connection().%s = %v, want %v", ct.Field(i).Name, got.Field(i).Interface(), want)
		}
	}
}

func fieldIndex(t *testing.T, name string) int {
	f, ok := reflect.TypeOf(hacoll.Config{}).FieldByName(name)
	if !ok {
		t.Fatalf("hacoll.Config has no field %s", name)
	}
	return f.Index[0]
}
