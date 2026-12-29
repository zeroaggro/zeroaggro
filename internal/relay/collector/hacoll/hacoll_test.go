package hacoll_test

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/collector"
	"github.com/zeroaggro/zeroaggro/internal/relay/collector/hacoll"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

func unavailablePreset() hacoll.PresetsConfig {
	return hacoll.PresetsConfig{Unavailable: &hacoll.EntityPresetConfig{}}
}

func TestCollectOverPinnedTLS(t *testing.T) {
	f := newFakeHA(t, true)
	// More than 100 KiB of states: the default read limit is 32 KiB.
	var states []any
	pad := strings.Repeat("x", 200)
	for i := range 800 {
		states = append(states, state(fmt.Sprintf("sensor.s%03d", i), "21.5", map[string]any{"friendly_name": "Sensor " + pad}))
	}
	states = append(states, state("light.kitchen", "unavailable", map[string]any{"friendly_name": "Kitchen light"}))
	f.set(func(f *fakeHA) { f.results["get_states"] = states })

	cfg := f.config()
	cfg.Presets = unavailablePreset()
	c, logs := newCollector(t, cfg, testToken)
	res, err := collect(t, c, now, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.got(); !slices.Equal(got, []string{"get_config", "get_states"}) {
		t.Fatalf("commands = %v", got)
	}
	if len(res.Issues) != 1 {
		t.Fatalf("issues = %+v", res.Issues)
	}
	o := res.Issues[0]
	if o.StableKey != "preset:unavailable:light.kitchen" || o.Title != "Unavailable: Kitchen light" || o.Severity != protocol.SeverityWarn ||
		strings.Join(o.RouteTags, ",") != "home" {
		t.Fatalf("issue = %+v", o)
	}
	if o.Detail != "Entity: light.kitchen\nState: unavailable\nSince: 2026-12-12T10:00:00Z" {
		t.Fatalf("detail = %q", o.Detail)
	}
	// last_changed (10:00) started the 900 s timer: due at 12:00.
	if string(res.State) != `{"v":1,"since":{"preset:unavailable:light.kitchen":"2026-12-12T10:00:00Z"}}` {
		t.Fatalf("state = %s", res.State)
	}
	if strings.Contains(logs.String(), testToken) {
		t.Fatal("token in logs")
	}
}

func TestCollectPlainHTTP(t *testing.T) {
	f := newFakeHA(t, false)
	f.set(func(f *fakeHA) { f.results["get_states"] = []any{} })
	cfg := f.config()
	cfg.Presets = unavailablePreset()

	cfg.AllowInsecureHTTP = false
	if _, err := cfg.Compile(secret(testToken)); err == nil || !strings.Contains(err.Error(), "url: http sends the token in cleartext") {
		t.Fatalf("compile without opt-in: %v", err)
	}
	cfg.AllowInsecureHTTP = true
	c, _ := newCollector(t, cfg, testToken)
	res, err := collect(t, c, now, nil)
	if err != nil || res.Issues != nil || string(res.State) != `{"v":1,"since":{}}` {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
}

func TestAuthFailures(t *testing.T) {
	for _, echo := range []bool{false, true} {
		t.Run(fmt.Sprintf("echo=%v", echo), func(t *testing.T) {
			f := newFakeHA(t, true)
			f.set(func(f *fakeHA) { f.echoToken = echo })
			cfg := f.config()
			cfg.Presets = unavailablePreset()
			// The client sends testToken+"x"; the fake echoes what it got.
			c, logs := newCollector(t, cfg, testToken+"x")
			_, err := collect(t, c, now, nil)
			wantKind(t, err, collector.KindAuth, logs)
			if !strings.Contains(err.Error(), "auth_invalid") || strings.Contains(err.Error(), "Invalid access token") {
				t.Fatalf("err = %v", err)
			}
			for _, out := range []string{fmt.Sprint(c), fmt.Sprintf("%+v", c), fmt.Sprintf("%#v", c), fmt.Sprintf("%v", err)} {
				if strings.Contains(out, testToken) {
					t.Fatalf("token printed: %s", out)
				}
			}
		})
	}
}

func TestCommandErrors(t *testing.T) {
	cases := []struct {
		name  string
		setup func(f *fakeHA)
		kind  collector.FailureKind
		want  string
	}{
		{"unauthorized repairs", func(f *fakeHA) { f.errors["repairs/list_issues"] = "unauthorized" }, collector.KindAuth,
			"repairs/list_issues: the access token may not run this command (unauthorized)"},
		{"unknown command", func(f *fakeHA) {}, collector.KindProtocol, "repairs/list_issues: Home Assistant answered error unknown_command"},
		// Codes haclient classifies on its own (not_found, rejected,
		// server_error) stay protocol for the collector, as before #147.
		{"not found", func(f *fakeHA) { f.errors["repairs/list_issues"] = "not_found" }, collector.KindProtocol,
			"repairs/list_issues: Home Assistant answered error not_found"},
		{"invalid format", func(f *fakeHA) { f.errors["repairs/list_issues"] = "invalid_format" }, collector.KindProtocol,
			"repairs/list_issues: Home Assistant answered error invalid_format"},
		{"service validation", func(f *fakeHA) { f.errors["repairs/list_issues"] = "service_validation_error" }, collector.KindProtocol,
			"answered error service_validation_error"},
		{"home assistant error", func(f *fakeHA) { f.errors["repairs/list_issues"] = "home_assistant_error" }, collector.KindProtocol,
			"repairs/list_issues: Home Assistant answered error home_assistant_error"},
		{"unknown error", func(f *fakeHA) { f.errors["repairs/list_issues"] = "unknown_error" }, collector.KindProtocol,
			"answered error unknown_error"},
		{"odd code", func(f *fakeHA) { f.errors["repairs/list_issues"] = "Bad Code " + testToken }, collector.KindProtocol,
			"answered error invalid"},
		{"wrong id", func(f *fakeHA) {
			f.reply["repairs/list_issues"] = `{"id":7,"type":"result","success":true,"result":{"issues":[]}}`
		}, collector.KindProtocol, "unexpected reply (message type result)"},
		{"event instead of result", func(f *fakeHA) {
			f.reply["repairs/list_issues"] = `{"id":%d,"type":"event","event":{}}`
		}, collector.KindProtocol, "unexpected reply (message type event)"},
		{"bad json", func(f *fakeHA) { f.reply["repairs/list_issues"] = `{"id":%d,` }, collector.KindProtocol, "not a JSON object"},
		{"wrong result shape", func(f *fakeHA) {
			f.reply["repairs/list_issues"] = `{"id":%d,"type":"result","success":true,"result":[1,2]}`
		}, collector.KindProtocol, "not in the expected format"},
		{"no issues list", func(f *fakeHA) {
			f.reply["repairs/list_issues"] = `{"id":%d,"type":"result","success":true,"result":{}}`
		}, collector.KindProtocol, "no issues list"},
		{"too big", func(f *fakeHA) {
			f.reply["repairs/list_issues"] = `{"id":%d,"type":"result","success":true,"result":{"issues":[],"pad":"` +
				strings.Repeat("x", hacoll.MaxMessageBytes) + `"}}`
		}, collector.KindProtocol, "message larger than"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHA(t, true)
			f.set(tc.setup)
			cfg := f.config()
			cfg.Presets = hacoll.PresetsConfig{Repairs: &hacoll.RepairsConfig{}}
			c, logs := newCollector(t, cfg, testToken)
			_, err := collect(t, c, now, nil)
			wantKind(t, err, tc.kind, logs)
			if !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "Unknown command") {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestUpgradeFailures(t *testing.T) {
	for _, tc := range []struct {
		status int
		kind   collector.FailureKind
		want   string
	}{
		{401, collector.KindAuth, "upgrade refused (HTTP 401)"},
		{403, collector.KindAuth, "upgrade refused (HTTP 403)"},
		{503, collector.KindUnreachable, "server error (HTTP 503)"},
		{302, collector.KindProtocol, "redirect (HTTP 302) not followed"},
		{404, collector.KindProtocol, "no WebSocket API here (HTTP 404)"},
		{429, collector.KindProtocol, "no WebSocket API here (HTTP 429); check url"},
		{500, collector.KindUnreachable, "server error (HTTP 500)"},
		{400, collector.KindProtocol, "no WebSocket API here (HTTP 400)"},
	} {
		t.Run(fmt.Sprint(tc.status), func(t *testing.T) {
			f := newFakeHA(t, true)
			f.set(func(f *fakeHA) { f.upgradeStatus = tc.status })
			cfg := f.config()
			cfg.Presets = unavailablePreset()
			c, logs := newCollector(t, cfg, testToken)
			_, err := collect(t, c, now, nil)
			wantKind(t, err, tc.kind, logs)
			if !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "upstream says") {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestRedirectNotFollowed(t *testing.T) {
	hits := 0
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	defer target.Close()
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/api/websocket", http.StatusFound)
	}))
	defer redir.Close()
	cfg := hacoll.Config{URL: redir.URL, AllowInsecureHTTP: true, Presets: unavailablePreset()}
	c, logs := newCollector(t, cfg, testToken)
	_, err := collect(t, c, now, nil)
	wantKind(t, err, collector.KindProtocol, logs)
	if hits != 0 {
		t.Fatalf("redirect followed (%d hits)", hits)
	}
}

func TestUnreachable(t *testing.T) {
	t.Run("closed port", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		ln.Close()
		cfg := hacoll.Config{URL: "http://" + addr, AllowInsecureHTTP: true, Presets: unavailablePreset()}
		c, logs := newCollector(t, cfg, testToken)
		_, err = collect(t, c, now, nil)
		wantKind(t, err, collector.KindUnreachable, logs)
	})
	t.Run("stalled after upgrade", func(t *testing.T) {
		f := newFakeHA(t, true)
		f.set(func(f *fakeHA) { f.stall = true })
		cfg := f.config()
		cfg.Presets = unavailablePreset()
		c, logs := newCollector(t, cfg, testToken)
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, err := c.Collect(ctx, now, nil)
		wantKind(t, err, collector.KindUnreachable, logs)
		if d := time.Since(start); d > 3*time.Second {
			t.Fatalf("took %s", d)
		}
	})
	t.Run("silent tcp", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				defer conn.Close()
			}
		}()
		cfg := hacoll.Config{URL: "https://" + ln.Addr().String(), Presets: unavailablePreset()}
		c, logs := newCollector(t, cfg, testToken)
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		_, err = c.Collect(ctx, now, nil)
		wantKind(t, err, collector.KindUnreachable, logs)
	})
	t.Run("server drops the connection", func(t *testing.T) {
		f := newFakeHA(t, true)
		f.set(func(f *fakeHA) { f.drop = "get_states" })
		cfg := f.config()
		cfg.Presets = unavailablePreset()
		c, logs := newCollector(t, cfg, testToken)
		_, err := collect(t, c, now, nil)
		wantKind(t, err, collector.KindUnreachable, logs)
	})
	t.Run("empty message", func(t *testing.T) {
		f := newFakeHA(t, true)
		f.set(func(f *fakeHA) { f.reply["get_states"] = `` })
		cfg := f.config()
		cfg.Presets = unavailablePreset()
		c, logs := newCollector(t, cfg, testToken)
		_, err := collect(t, c, now, nil)
		wantKind(t, err, collector.KindProtocol, logs)
	})
}

func TestTLSFailures(t *testing.T) {
	f := newFakeHA(t, true)
	plain := newFakeHA(t, false)
	cases := []struct {
		name string
		cfg  hacoll.Config
	}{
		{"unknown CA", hacoll.Config{URL: f.url()}},
		{"wrong server_name", hacoll.Config{URL: f.url(), CAFile: f.ca.File, ServerName: "ha.example.org"}},
		{"https to plain http", hacoll.Config{URL: strings.Replace(plain.url(), "http://", "https://", 1)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.cfg.Presets = unavailablePreset()
			c, logs := newCollector(t, tc.cfg, testToken)
			_, err := collect(t, c, now, nil)
			wantKind(t, err, collector.KindTLS, logs)
		})
	}
	if got := f.got(); len(got) != 0 {
		t.Fatalf("commands sent despite TLS failure: %v", got)
	}
}

func TestCommandGating(t *testing.T) {
	rule := func(sel hacoll.MatchConfig, title string) hacoll.RuleConfig {
		return hacoll.RuleConfig{Name: "r", Select: sel, Condition: hacoll.ConditionConfig{States: []string{"on"}}, Severity: "warn", Title: title}
	}
	cases := []struct {
		name string
		cfg  func(c *hacoll.Config)
		want []string
	}{
		{"states only", func(c *hacoll.Config) { c.Presets = unavailablePreset() }, []string{"get_config", "get_states"}},
		{"repairs only", func(c *hacoll.Config) { c.Presets = hacoll.PresetsConfig{Repairs: &hacoll.RepairsConfig{}} }, []string{"get_config", "repairs/list_issues"}},
		{"area selector", func(c *hacoll.Config) {
			c.Rules = []hacoll.RuleConfig{rule(hacoll.MatchConfig{Area: []string{"kitchen"}}, "t")}
		},
			[]string{"get_config", "get_states", "config/entity_registry/list", "config/device_registry/list", "config/area_registry/list"}},
		{"label exclude", func(c *hacoll.Config) {
			c.Presets = hacoll.PresetsConfig{Unavailable: &hacoll.EntityPresetConfig{Exclude: &hacoll.MatchConfig{Label: []string{"ignore"}}}}
		}, []string{"get_config", "get_states", "config/entity_registry/list", "config/device_registry/list", "config/label_registry/list"}},
		{"area template", func(c *hacoll.Config) {
			c.Rules = []hacoll.RuleConfig{rule(hacoll.MatchConfig{Domain: []string{"light"}}, "{name} in {area}")}
		},
			[]string{"get_config", "get_states", "config/entity_registry/list", "config/device_registry/list", "config/area_registry/list"}},
		{"disabled preset", func(c *hacoll.Config) {
			off := false
			c.Presets = hacoll.PresetsConfig{Repairs: &hacoll.RepairsConfig{Enabled: &off}, Updates: &hacoll.EntityPresetConfig{}}
		}, []string{"get_config", "get_states"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHA(t, true)
			f.set(func(f *fakeHA) {
				for _, k := range []string{"get_states", "config/entity_registry/list", "config/device_registry/list", "config/area_registry/list", "config/label_registry/list"} {
					f.results[k] = []any{}
				}
				f.results["repairs/list_issues"] = map[string]any{"issues": []any{}}
			})
			cfg := f.config()
			tc.cfg(&cfg)
			c, _ := newCollector(t, cfg, testToken)
			if _, err := collect(t, c, now, nil); err != nil {
				t.Fatal(err)
			}
			if got := f.got(); !slices.Equal(got, tc.want) {
				t.Fatalf("commands = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestRegistriesAndRepairsEndToEnd checks the whole path with registries
// and repairs over the wire.
func TestRegistriesAndRepairsEndToEnd(t *testing.T) {
	f := newFakeHA(t, true)
	f.set(func(f *fakeHA) {
		f.results["get_states"] = []any{
			state("binary_sensor.leak", "on", map[string]any{"friendly_name": "Leak", "device_class": "moisture"}),
			state("binary_sensor.other", "on", map[string]any{"device_class": "moisture"}),
		}
		f.results["config/entity_registry/list"] = []any{
			map[string]any{"entity_id": "binary_sensor.leak", "device_id": "dev1", "area_id": nil, "labels": []any{}, "disabled_by": nil},
			map[string]any{"entity_id": "binary_sensor.other", "device_id": nil, "area_id": "garage", "labels": []any{}},
		}
		f.results["config/device_registry/list"] = []any{map[string]any{"id": "dev1", "area_id": "basement", "labels": []any{"critical"}, "name": "Leak sensor", "name_by_user": nil}}
		f.results["config/area_registry/list"] = []any{map[string]any{"area_id": "basement", "name": "Basement"}, map[string]any{"area_id": "garage", "name": "Garage"}}
		f.results["repairs/list_issues"] = map[string]any{"issues": []any{
			map[string]any{"domain": "zwave_js", "issue_id": "dead_node", "severity": "error", "active": true, "ignored": false,
				"dismissed_version": nil, "created": "2026-12-11T08:00:00+00:00", "breaks_in_ha_version": nil,
				"translation_key": "dead_node", "translation_placeholders": map[string]any{"node": "7"}},
		}}
	})
	cfg := f.config()
	cfg.Presets = hacoll.PresetsConfig{Repairs: &hacoll.RepairsConfig{}}
	cfg.Rules = []hacoll.RuleConfig{{
		Name: "leak", Select: hacoll.MatchConfig{DeviceClass: []string{"moisture"}, Area: []string{"BASEMENT"}},
		Condition: hacoll.ConditionConfig{States: []string{"on"}}, Severity: "critical", Title: "Water leak: {name} ({area})",
		RouteTags: []string{"ops"},
	}}
	c, _ := newCollector(t, cfg, testToken)
	res, err := collect(t, c, now, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(keys(res.Issues), ","); got != "repair:zwave_js:dead_node,rule:leak:binary_sensor.leak" {
		t.Fatalf("keys = %s", got)
	}
	rep, leak := res.Issues[0], res.Issues[1]
	if leak.Title != "Water leak: Leak (Basement)" || leak.Severity != protocol.SeverityCritical || strings.Join(leak.RouteTags, ",") != "ops" {
		t.Fatalf("leak = %+v", leak)
	}
	if rep.Title != "Home Assistant repair: zwave_js dead_node" || rep.Severity != protocol.SeverityWarn ||
		!strings.Contains(rep.Detail, "node: 7") || !strings.Contains(rep.Detail, "Created: 2026-12-11T08:00:00Z") {
		t.Fatalf("repair = %+v", rep)
	}
}

// TestForSecAcrossCalls runs a numeric rule across polls with a moving
// value: the timer survives value changes, the state stays byte-identical
// while nothing changes, the issue resolves on clear and the timer
// restarts.
func TestForSecAcrossCalls(t *testing.T) {
	f := newFakeHA(t, true)
	setTemp := func(v string) {
		f.set(func(f *fakeHA) {
			f.results["get_states"] = []any{state("sensor.freezer", v, map[string]any{"unit_of_measurement": "°C"})}
		})
	}
	above := -10.0
	cfg := f.config()
	cfg.Rules = []hacoll.RuleConfig{{Name: "freezer", Select: hacoll.MatchConfig{EntityID: []string{"sensor.freezer"}},
		Condition: hacoll.ConditionConfig{Above: &above, ForSec: 600}, Severity: "warn", Title: "Freezer warm: {name}"}}
	c, _ := newCollector(t, cfg, testToken)

	step := func(v string, at time.Time, prev collector.State) collector.Result {
		t.Helper()
		setTemp(v)
		res, err := collect(t, c, at, prev)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	r1 := step("-5", now, nil)
	if len(r1.Issues) != 0 {
		t.Fatalf("issue before for_sec: %+v", r1.Issues)
	}
	r2 := step("-4", now.Add(5*time.Minute), r1.State)
	if len(r2.Issues) != 0 || !bytes.Equal(r1.State, r2.State) {
		t.Fatalf("t+5m: issues %+v, state %s vs %s", r2.Issues, r1.State, r2.State)
	}
	r3 := step("-3.5", now.Add(10*time.Minute), r2.State)
	if len(r3.Issues) != 1 || !bytes.Equal(r2.State, r3.State) {
		t.Fatalf("t+10m: issues %+v, state %s", r3.Issues, r3.State)
	}
	want := r3.Issues[0]
	if want.Detail != "Entity: sensor.freezer\nCondition: above -10 °C\nSince: 2026-12-12T12:00:00Z" {
		t.Fatalf("detail = %q", want.Detail)
	}
	r4 := step("-2", now.Add(15*time.Minute), r3.State)
	if len(r4.Issues) != 1 || r4.Issues[0].Detail != want.Detail || r4.Issues[0].Title != want.Title || !bytes.Equal(r3.State, r4.State) {
		t.Fatalf("t+15m: moving value changed the issue: %+v", r4.Issues)
	}
	r5 := step("-18", now.Add(20*time.Minute), r4.State)
	if len(r5.Issues) != 0 || string(r5.State) != `{"v":1,"since":{}}` {
		t.Fatalf("clear: %+v %s", r5.Issues, r5.State)
	}
	r6 := step("-1", now.Add(25*time.Minute), r5.State)
	if len(r6.Issues) != 0 || !strings.Contains(string(r6.State), "2026-12-12T12:25:00Z") {
		t.Fatalf("restart: %+v %s", r6.Issues, r6.State)
	}
}

func TestBadPrevState(t *testing.T) {
	f := newFakeHA(t, true)
	f.set(func(f *fakeHA) { f.results["get_states"] = []any{state("light.a", "unavailable", nil)} })
	cfg := f.config()
	cfg.Presets = unavailablePreset()
	c, logs := newCollector(t, cfg, testToken)
	for _, prev := range []string{`not json`, `{"v":2,"since":{}}`} {
		res, err := collect(t, c, now, collector.State(prev))
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Issues) != 1 || !strings.Contains(string(res.State), `"preset:unavailable:light.a":"2026-12-12T10:00:00Z"`) {
			t.Fatalf("prev %s: %+v %s", prev, res.Issues, res.State)
		}
	}
	if strings.Count(logs.String(), "stored state is unusable") != 2 {
		t.Fatalf("logs = %s", logs.String())
	}
}

func TestOverflowOverTheWire(t *testing.T) {
	f := newFakeHA(t, true)
	var states []any
	for i := range 550 {
		states = append(states, state(fmt.Sprintf("light.l%03d", i), "unavailable", nil))
	}
	f.set(func(f *fakeHA) { f.results["get_states"] = states })
	cfg := f.config()
	zero := 0
	cfg.Presets = hacoll.PresetsConfig{Unavailable: &hacoll.EntityPresetConfig{ForSec: &zero}}
	c, logs := newCollector(t, cfg, testToken)
	res, err := collect(t, c, now, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Issues) != protocol.MaxObservationsPerSnapshot || !slices.Contains(keys(res.Issues), "overflow") {
		t.Fatalf("issues = %d", len(res.Issues))
	}
	if !strings.Contains(logs.String(), "total=550") || !strings.Contains(logs.String(), "omitted=51") {
		t.Fatalf("logs = %s", logs.String())
	}
}
