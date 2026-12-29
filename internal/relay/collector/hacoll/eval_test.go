package hacoll

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/collector/collectortest"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

var evalNow = time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

func compileT(t *testing.T, c Config) *Settings {
	t.Helper()
	c.URL = "https://ha.local"
	s, err := c.Compile(collectortest.Secret("tok"))
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	return s
}

func st(id, state string, attrs haAttrs, changed string) haState {
	return haState{EntityID: looseString(id), State: looseString(state), Attributes: attrs, LastChanged: looseString(changed)}
}

func keysOf(obs []protocol.Observation) []string {
	out := []string{}
	for _, o := range obs {
		out = append(out, string(o.StableKey))
	}
	return out
}

func byKey(t *testing.T, obs []protocol.Observation, key string) protocol.Observation {
	t.Helper()
	for _, o := range obs {
		if string(o.StableKey) == key {
			return o
		}
	}
	t.Fatalf("no issue %s in %v", key, keysOf(obs))
	return protocol.Observation{}
}

func zero() *int { z := 0; return &z }

const changed = "2026-12-12T09:00:00+00:00"

func TestPresets(t *testing.T) {
	below := 20.0
	cases := []struct {
		name    string
		presets PresetsConfig
		states  []haState
		want    []string
	}{
		{"unavailable", PresetsConfig{Unavailable: &EntityPresetConfig{ForSec: zero(), Exclude: &MatchConfig{Domain: []string{"Button"}, EntityID: []string{"sensor.ignored_*"}}}},
			[]haState{
				st("light.a", "unavailable", haAttrs{}, changed),
				st("light.b", "unknown", haAttrs{}, changed),
				st("button.x", "unavailable", haAttrs{}, changed),
				st("sensor.ignored_1", "unavailable", haAttrs{}, changed),
				st("sensor.kept", "unavailable", haAttrs{}, changed),
				st("light.c", "on", haAttrs{}, changed),
			},
			[]string{"preset:unavailable:light.a", "preset:unavailable:sensor.kept"}},
		{"low battery", PresetsConfig{LowBattery: &LowBatteryConfig{EntityPresetConfig: EntityPresetConfig{ForSec: zero()}, Below: &below}},
			[]haState{
				st("sensor.b1", "19.5", haAttrs{DeviceClass: "battery", Unit: "%"}, changed),
				st("sensor.b2", "20", haAttrs{DeviceClass: "battery", Unit: "%"}, changed),
				st("sensor.volt", "3.1", haAttrs{DeviceClass: "battery", Unit: "V"}, changed),
				st("sensor.b3", "unavailable", haAttrs{DeviceClass: "battery", Unit: "%"}, changed),
				st("sensor.b4", "unknown", haAttrs{DeviceClass: "battery", Unit: "%"}, changed),
				st("sensor.temp", "5", haAttrs{DeviceClass: "temperature", Unit: "%"}, changed),
				st("binary_sensor.bl", "on", haAttrs{DeviceClass: "battery"}, changed),
				st("binary_sensor.bok", "off", haAttrs{DeviceClass: "battery"}, changed),
				st("binary_sensor.door", "on", haAttrs{DeviceClass: "door"}, changed),
			},
			[]string{"preset:low_battery:binary_sensor.bl", "preset:low_battery:sensor.b1"}},
		{"updates", PresetsConfig{Updates: &EntityPresetConfig{ForSec: zero()}},
			[]haState{
				st("update.core", "on", haAttrs{InstalledVersion: "2026.11.0", LatestVersion: "2026.12.1"}, changed),
				st("update.zha", "off", haAttrs{}, changed),
				st("switch.on", "on", haAttrs{}, changed),
			},
			[]string{"preset:updates:update.core"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := compileT(t, Config{Presets: tc.presets})
			res := evaluate(s, &snapshot{states: tc.states}, newState(), evalNow, []string{"home"})
			if got := keysOf(res.issues); !slices.Equal(got, tc.want) {
				t.Fatalf("keys = %v, want %v", got, tc.want)
			}
		})
	}

	s := compileT(t, Config{Presets: PresetsConfig{
		LowBattery: &LowBatteryConfig{EntityPresetConfig: EntityPresetConfig{ForSec: zero()}},
		Updates:    &EntityPresetConfig{ForSec: zero(), Severity: "warn", RouteTags: []string{"updates"}},
	}})
	res := evaluate(s, &snapshot{states: []haState{
		st("sensor.phone_battery", "7", haAttrs{DeviceClass: "battery", Unit: "%", FriendlyName: "Phone battery"}, changed),
		st("update.core", "on", haAttrs{FriendlyName: "Core update", InstalledVersion: "2026.11.0", LatestVersion: "2026.12.1"}, changed),
	}}, newState(), evalNow, []string{"home"})
	bat := byKey(t, res.issues, "preset:low_battery:sensor.phone_battery")
	if bat.Title != "Low battery: Phone battery" || bat.Severity != protocol.SeverityWarn || bat.Detail != "Entity: sensor.phone_battery\nCondition: below 15 %\nSince: 2026-12-12T12:00:00Z" ||
		strings.Join(bat.RouteTags, ",") != "home" {
		t.Fatalf("battery = %+v", bat)
	}
	upd := byKey(t, res.issues, "preset:updates:update.core")
	if upd.Title != "Update available: Core update" || upd.Severity != protocol.SeverityWarn || strings.Join(upd.RouteTags, ",") != "updates" ||
		upd.Detail != "Entity: update.core\nInstalled version: 2026.11.0\nLatest version: 2026.12.1\nSince: 2026-12-12T09:00:00Z" {
		t.Fatalf("update = %+v", upd)
	}
}

func TestRepairsPreset(t *testing.T) {
	yes, no := true, false
	repairs := []haRepair{
		{Domain: "zwave_js", IssueID: "dead", Severity: "critical", Active: &yes},
		{Domain: "hacs", IssueID: "restart", Severity: "error", Active: &yes},
		{Domain: "homeassistant", IssueID: "deprecated_yaml_x", Severity: "warning"},
		{Domain: "mqtt", IssueID: "odd", Severity: "whatever", Active: &yes},
		{Domain: "cloud", IssueID: "ignored", Severity: "error", Active: &yes, Ignored: true},
		{Domain: "cloud", IssueID: "dismissed", Severity: "error", Active: &yes, DismissedVersion: "2026.10.0"},
		{Domain: "cloud", IssueID: "inactive", Severity: "error", Active: &no},
	}
	sev := func(rp *RepairsConfig) map[string]protocol.Severity {
		s := compileT(t, Config{Presets: PresetsConfig{Repairs: rp}})
		res := evaluate(s, &snapshot{repairs: repairs}, newState(), evalNow, nil)
		out := map[string]protocol.Severity{}
		for _, o := range res.issues {
			out[string(o.StableKey)] = o.Severity
		}
		return out
	}
	got := sev(&RepairsConfig{})
	want := map[string]protocol.Severity{
		"repair:zwave_js:dead": "critical", "repair:hacs:restart": "warn",
		"repair:homeassistant:deprecated_yaml_x": "warn", "repair:mqtt:odd": "info",
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	got = sev(&RepairsConfig{IncludeIgnored: true, Severity: "critical", ExcludeDomains: []string{"HACS"}, ExcludeIssues: []string{"homeassistant:deprecated_yaml_*", "*:odd"}})
	want = map[string]protocol.Severity{"repair:zwave_js:dead": "critical", "repair:cloud:ignored": "critical", "repair:cloud:dismissed": "critical"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("include_ignored: got %v, want %v", got, want)
	}

	// for_sec starts at created; a created time in the future means now.
	forSec := 3600
	s := compileT(t, Config{Presets: PresetsConfig{Repairs: &RepairsConfig{ForSec: &forSec}}})
	reps := []haRepair{
		{Domain: "a", IssueID: "old", Severity: "error", Created: "2026-12-12T10:00:00.5+00:00"},
		{Domain: "a", IssueID: "new", Severity: "error", Created: "2026-12-12T11:30:00+00:00"},
		{Domain: "a", IssueID: "future", Severity: "error", Created: "2027-01-01T00:00:00+00:00"},
	}
	res := evaluate(s, &snapshot{repairs: reps}, newState(), evalNow, nil)
	if got := keysOf(res.issues); !slices.Equal(got, []string{"repair:a:old"}) {
		t.Fatalf("keys = %v", got)
	}
	if res.state.Since["repair:a:future"] != "2026-12-12T12:00:00Z" || res.state.Since["repair:a:old"] != "2026-12-12T10:00:00Z" {
		t.Fatalf("state = %v", res.state.Since)
	}
}

// registrySnapshot: light.kitchen has its own area; sensor.cellar gets
// its area and a label through its device; switch.off is disabled.
func registrySnapshot(states []haState) *snapshot {
	return &snapshot{
		states: states,
		registry: newRegistry(
			[]haEntity{
				{EntityID: "light.kitchen", DeviceID: "d1", AreaID: "kitchen", Labels: []string{"lights"}},
				{EntityID: "sensor.cellar", DeviceID: "d2"},
				{EntityID: "switch.off", DisabledBy: "user"},
			},
			[]haDevice{{ID: "d1", AreaID: "living_room", Labels: []string{"zigbee"}}, {ID: "d2", AreaID: "cellar", Labels: []string{"critical_infra"}}},
			[]haArea{{AreaID: "kitchen", Name: "Kitchen"}, {AreaID: "cellar", Name: "Cellar"}, {AreaID: "living_room", Name: "Living Room"}},
			[]haLabel{{LabelID: "critical_infra", Name: "Critical Infra"}, {LabelID: "lights", Name: "Lights"}, {LabelID: "zigbee", Name: "Zigbee"}},
			true, true),
	}
}

func TestSelectors(t *testing.T) {
	states := []haState{
		st("light.kitchen", "on", haAttrs{FriendlyName: "Kitchen"}, changed),
		st("sensor.cellar", "on", haAttrs{DeviceClass: "moisture"}, changed),
		st("switch.off", "on", haAttrs{}, changed),
		st("light.hall", "on", haAttrs{}, changed),
	}
	cases := []struct {
		name    string
		sel     MatchConfig
		exclude *MatchConfig
		want    []string
	}{
		{"area by id", MatchConfig{Area: []string{"kitchen"}}, nil, []string{"light.kitchen"}},
		{"entity area beats device area", MatchConfig{Area: []string{"living room"}}, nil, nil},
		{"area via device by name", MatchConfig{Area: []string{"CELLAR"}}, nil, []string{"sensor.cellar"}},
		{"label via device by name", MatchConfig{Label: []string{"critical infra"}}, nil, []string{"sensor.cellar"}},
		{"entity and device labels", MatchConfig{Label: []string{"zigbee"}}, nil, []string{"light.kitchen"}},
		{"AND across fields", MatchConfig{Domain: []string{"light"}, Area: []string{"cellar"}}, nil, nil},
		{"OR within a field", MatchConfig{Domain: []string{"sensor", "light"}}, nil, []string{"light.hall", "light.kitchen", "sensor.cellar"}},
		{"glob", MatchConfig{EntityID: []string{"light.*"}}, nil, []string{"light.hall", "light.kitchen"}},
		{"device class", MatchConfig{DeviceClass: []string{"Moisture"}}, nil, []string{"sensor.cellar"}},
		{"disabled skipped", MatchConfig{Domain: []string{"switch"}}, nil, nil},
		{"exclude ANY field", MatchConfig{Domain: []string{"light", "sensor"}}, &MatchConfig{Area: []string{"kitchen"}, DeviceClass: []string{"moisture"}}, []string{"light.hall"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := compileT(t, Config{Rules: []RuleConfig{{Name: "r", Select: tc.sel, Exclude: tc.exclude,
				Condition: ConditionConfig{States: []string{"on"}}, Severity: "warn", Title: "{name}"}}})
			res := evaluate(s, registrySnapshot(states), newState(), evalNow, nil)
			var got []string
			for _, k := range keysOf(res.issues) {
				got = append(got, strings.TrimPrefix(k, "rule:r:"))
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestTemplatesAndIndependentRules(t *testing.T) {
	s := compileT(t, Config{Rules: []RuleConfig{
		{Name: "a", Select: MatchConfig{EntityID: []string{"light.kitchen"}}, Condition: ConditionConfig{States: []string{"on"}},
			Severity: "info", Title: "{name} {state} in {area}",
			Detail: "{entity_id}|{domain}|{unit}|{device_class}|{area_id}|{labels}|{since}|{rule}|{{x}}"},
		{Name: "b", Select: MatchConfig{Domain: []string{"light"}}, Condition: ConditionConfig{States: []string{"on"}, ForSec: 60},
			Severity: "critical", Title: "Second: {name}"},
	}})
	res := evaluate(s, registrySnapshot([]haState{st("light.kitchen", "on", haAttrs{FriendlyName: "Kitchen", Unit: "lx", DeviceClass: "x"}, changed)}),
		newState(), evalNow, nil)
	if got := keysOf(res.issues); !slices.Equal(got, []string{"rule:a:light.kitchen", "rule:b:light.kitchen"}) {
		t.Fatalf("keys = %v", got)
	}
	a := res.issues[0]
	if a.Title != "Kitchen on in Kitchen" ||
		a.Detail != "light.kitchen|light|lx|x|kitchen|Lights, Zigbee|2026-12-12T09:00:00Z|a|{x}" {
		t.Fatalf("a = %+v", a)
	}
	b := res.issues[1]
	if b.Detail != "Entity: light.kitchen\nState: on\nArea: Kitchen\nSince: 2026-12-12T09:00:00Z" {
		t.Fatalf("b detail = %q", b.Detail)
	}
}

func TestNumericConditions(t *testing.T) {
	below, above := 10.0, 30.0
	s := compileT(t, Config{Rules: []RuleConfig{
		{Name: "low", Select: MatchConfig{Domain: []string{"sensor"}}, Condition: ConditionConfig{Below: &below}, Severity: "warn", Title: "{name}"},
		{Name: "high", Select: MatchConfig{Domain: []string{"sensor"}}, Condition: ConditionConfig{Above: &above}, Severity: "warn", Title: "{name}"},
	}})
	res := evaluate(s, &snapshot{states: []haState{
		st("sensor.a", "9.99", haAttrs{}, changed), st("sensor.b", "10", haAttrs{}, changed),
		st("sensor.c", "30.5", haAttrs{}, changed), st("sensor.d", "unavailable", haAttrs{}, changed),
		st("sensor.e", "unknown", haAttrs{}, changed), st("sensor.f", "NaN", haAttrs{}, changed),
		st("sensor.g", "-Inf", haAttrs{}, changed), st("sensor.h", "", haAttrs{}, changed),
	}}, newState(), evalNow, nil)
	if got := keysOf(res.issues); !slices.Equal(got, []string{"rule:high:sensor.c", "rule:low:sensor.a"}) {
		t.Fatalf("keys = %v", got)
	}
	// A numeric rule's since is its first match (last_changed moves with
	// the value), kept in the state.
	if d := res.issues[1].Detail; d != "Entity: sensor.a\nCondition: below 10\nSince: 2026-12-12T12:00:00Z" {
		t.Fatalf("detail = %q", d)
	}
}

func TestForSecInit(t *testing.T) {
	s := compileT(t, Config{Rules: []RuleConfig{{Name: "on", Select: MatchConfig{Domain: []string{"switch"}},
		Condition: ConditionConfig{States: []string{"on"}, ForSec: 3600}, Severity: "warn", Title: "{name}"}}})
	res := evaluate(s, &snapshot{states: []haState{
		st("switch.old", "on", haAttrs{}, "2026-12-12T10:59:59.9+00:00"), // held 1 h 0.1 s: due
		st("switch.recent", "on", haAttrs{}, "2026-12-12T11:30:00+00:00"),
		st("switch.future", "on", haAttrs{}, "2026-12-12T13:00:00+00:00"), // clock skew: now
		st("switch.bad", "on", haAttrs{}, "yesterday"),
	}}, newState(), evalNow, nil)
	if got := keysOf(res.issues); !slices.Equal(got, []string{"rule:on:switch.old"}) {
		t.Fatalf("keys = %v", got)
	}
	want := map[string]string{
		"rule:on:switch.old": "2026-12-12T10:59:59Z", "rule:on:switch.recent": "2026-12-12T11:30:00Z",
		"rule:on:switch.future": "2026-12-12T12:00:00Z", "rule:on:switch.bad": "2026-12-12T12:00:00Z",
	}
	if fmt.Sprint(res.state.Since) != fmt.Sprint(want) {
		t.Fatalf("since = %v", res.state.Since)
	}
	// The previous start wins over last_changed.
	prev := newState()
	prev.Since["rule:on:switch.recent"] = "2026-12-12T10:00:00Z"
	res = evaluate(s, &snapshot{states: []haState{st("switch.recent", "on", haAttrs{}, "2026-12-12T11:30:00+00:00")}}, prev, evalNow, nil)
	if len(res.issues) != 1 || res.state.Since["rule:on:switch.recent"] != "2026-12-12T10:00:00Z" {
		t.Fatalf("prev: %+v %v", res.issues, res.state.Since)
	}
}

func TestOverflow(t *testing.T) {
	s := compileT(t, Config{Rules: []RuleConfig{
		{Name: "crit", Select: MatchConfig{EntityID: []string{"sensor.c*"}}, Condition: ConditionConfig{States: []string{"on"}}, Severity: "critical", Title: "{name}"},
		{Name: "info", Select: MatchConfig{EntityID: []string{"sensor.i*"}}, Condition: ConditionConfig{States: []string{"on"}}, Severity: "info", Title: "{name}"},
	}})
	var states []haState
	for i := range 50 {
		states = append(states, st(fmt.Sprintf("sensor.c%03d", i), "on", haAttrs{}, changed))
	}
	for i := range 500 {
		states = append(states, st(fmt.Sprintf("sensor.i%03d", i), "on", haAttrs{}, changed))
	}
	res := evaluate(s, &snapshot{states: states}, newState(), evalNow, []string{"home"})
	if len(res.issues) != protocol.MaxObservationsPerSnapshot || res.total != 550 || res.omitted != 51 {
		t.Fatalf("len %d total %d omitted %d", len(res.issues), res.total, res.omitted)
	}
	crit := 0
	for _, o := range res.issues {
		if o.Severity == protocol.SeverityCritical {
			crit++
		}
	}
	if crit != 50 {
		t.Fatalf("critical kept = %d", crit)
	}
	o := byKey(t, res.issues, overflowKey)
	if o.Severity != protocol.SeverityWarn || o.Title != overflowTitle || strings.Join(o.RouteTags, ",") != "home" {
		t.Fatalf("overflow = %+v", o)
	}
	// Info issues are kept in key order: the last ones are omitted.
	if !slices.Contains(keysOf(res.issues), "rule:info:sensor.i000") || slices.Contains(keysOf(res.issues), "rule:info:sensor.i499") {
		t.Fatal("wrong issues kept")
	}
	if err := (protocol.Snapshot{SourceID: "_relay/collector/x", ObservedAt: evalNow, Issues: res.issues}).Validate(); err != nil {
		t.Fatal(err)
	}

	// All critical: the overflow issue is critical too.
	var all []haState
	for i := range 550 {
		all = append(all, st(fmt.Sprintf("sensor.c%04d", i), "on", haAttrs{}, changed))
	}
	res = evaluate(s, &snapshot{states: all}, newState(), evalNow, nil)
	if o := byKey(t, res.issues, overflowKey); o.Severity != protocol.SeverityCritical || o.RouteTags != nil {
		t.Fatalf("overflow = %+v", o)
	}
}

func TestStateCap(t *testing.T) {
	st0 := newState()
	for i := range MaxStateEntries + 10 {
		st0.Since[fmt.Sprintf("k%05d", i)] = evalNow.Add(time.Duration(i) * time.Second).Format(time.RFC3339)
	}
	out, dropped, err := st0.encodeCapped()
	if err != nil || dropped != 10 || len(st0.Since) != MaxStateEntries {
		t.Fatalf("dropped %d len %d err %v", dropped, len(st0.Since), err)
	}
	// The newest-started entries go first.
	if _, ok := st0.Since[fmt.Sprintf("k%05d", MaxStateEntries+9)]; ok {
		t.Fatal("newest entry kept")
	}
	if _, ok := st0.Since["k00000"]; !ok {
		t.Fatal("oldest entry dropped")
	}
	if len(out) > 1<<20 {
		t.Fatal("too large")
	}

	// Long keys: the byte cap applies before the entry cap.
	big := newState()
	for i := range MaxStateEntries {
		big.Since[fmt.Sprintf("%0250d", i)] = evalNow.Format(time.RFC3339)
	}
	out, dropped, err = big.encodeCapped()
	if err != nil || dropped == 0 || len(out) > 1<<20 {
		t.Fatalf("dropped %d len %d err %v", dropped, len(out), err)
	}

	// decodeState round-trips and rejects other versions.
	if back, ok := decodeState(out); !ok || len(back.Since) != len(big.Since) {
		t.Fatal("round trip")
	}
	for _, bad := range []string{`{`, `{"v":2,"since":{}}`, `[]`} {
		if _, ok := decodeState([]byte(bad)); ok {
			t.Fatalf("%s accepted", bad)
		}
	}
}

func TestHoldRules(t *testing.T) {
	s := compileT(t, Config{
		Presets: PresetsConfig{Unavailable: &EntityPresetConfig{ForSec: zero()}},
		Rules: []RuleConfig{
			{Name: "leak", Select: MatchConfig{Domain: []string{"binary_sensor"}}, Exclude: &MatchConfig{EntityID: []string{"binary_sensor.skip"}},
				Condition: ConditionConfig{States: []string{"on"}}, Severity: "critical", Title: "{name}"},
			{Name: "gone", Select: MatchConfig{Domain: []string{"sensor"}}, Condition: ConditionConfig{States: []string{"unavailable"}, ForSec: 2 * 24 * 3600},
				Severity: "warn", Title: "{name}"},
			// A long for_sec on a state other than "no reading": held.
			{Name: "slow", Select: MatchConfig{Domain: []string{"switch"}}, Condition: ConditionConfig{States: []string{"off"}, ForSec: 2 * 24 * 3600},
				Severity: "warn", Title: "{name}"},
		},
	})
	prevOf := func(since, held map[string]string) *state {
		p := newState()
		for k, v := range since {
			p.Since[k] = v
		}
		for k, v := range held {
			p.Held[k] = v
		}
		return p
	}
	const t0 = "2026-12-12T11:00:00Z"

	t.Run("explicit match is not held", func(t *testing.T) {
		// The unavailable preset and a rule on "unavailable" match the
		// state itself: they run their own timer, never a hold.
		res := evaluate(s, &snapshot{states: []haState{st("sensor.x", "unavailable", haAttrs{}, changed)}},
			prevOf(map[string]string{"rule:gone:sensor.x": t0}, nil), evalNow, nil)
		if got := keysOf(res.issues); !slices.Equal(got, []string{"preset:unavailable:sensor.x"}) || len(res.state.Held) != 0 ||
			res.state.Since["rule:gone:sensor.x"] != t0 {
			t.Fatalf("%v %v %v", got, res.state.Since, res.state.Held)
		}
	})
	t.Run("expiry", func(t *testing.T) {
		key := "rule:leak:binary_sensor.leak"
		for _, tc := range []struct {
			held string
			want bool
		}{
			{"2026-12-11T12:00:00Z", true},  // exactly 24 h
			{"2026-12-11T11:59:59Z", false}, // longer
			{"2026-12-13T00:00:00Z", true},  // in the future: now
		} {
			for _, snap := range []*snapshot{
				{states: []haState{st("binary_sensor.leak", "unknown", haAttrs{}, changed)}},
				{}, // missing from get_states
			} {
				res := evaluate(s, snap, prevOf(map[string]string{key: "2026-12-10T00:00:00Z"}, map[string]string{key: tc.held}), evalNow, nil)
				if got := len(res.issues) == 1; got != tc.want || (res.state.Since[key] != "") != tc.want {
					t.Fatalf("held %s, states %d: issues %v state %v", tc.held, len(snap.states), keysOf(res.issues), res.state)
				}
			}
		}
		// A long for_sec (2 days) holds for 2×for_sec: 36 h is not too long.
		res := evaluate(s, &snapshot{}, prevOf(map[string]string{"rule:slow:switch.y": "2026-12-01T00:00:00Z"},
			map[string]string{"rule:slow:switch.y": "2026-12-11T00:00:00Z"}), evalNow, nil)
		if len(res.issues) != 1 {
			t.Fatalf("2×for_sec: %v", res.state)
		}
	})
	t.Run("first held pass records held", func(t *testing.T) {
		res := evaluate(s, &snapshot{}, prevOf(map[string]string{"rule:leak:binary_sensor.leak": t0}, nil), evalNow, nil)
		if res.state.Held["rule:leak:binary_sensor.leak"] != "2026-12-12T12:00:00Z" || len(res.issues) != 1 ||
			res.issues[0].Title != "binary_sensor.leak" {
			t.Fatalf("%v %+v", res.state, res.issues)
		}
	})
	t.Run("not due when held began", func(t *testing.T) {
		// Held 30 min after it started, long before for_sec (2 days): it
		// keeps waiting through the hold.
		key := "rule:slow:switch.y"
		res := evaluate(s, &snapshot{}, prevOf(map[string]string{key: t0}, map[string]string{key: "2026-12-12T11:30:00Z"}),
			evalNow.Add(3*24*time.Hour), nil)
		if len(res.issues) != 0 || res.state.Since[key] != t0 {
			t.Fatalf("%v %v", keysOf(res.issues), res.state)
		}
	})
	t.Run("drops", func(t *testing.T) {
		prev := prevOf(map[string]string{
			"rule:leak:binary_sensor.skip":     t0, // excluded now
			"rule:leak:binary_sensor.disabled": t0, // disabled in the registry
			"rule:leak:binary_sensor.cleared":  t0, // a real reading that clears
			"rule:leak:light.moved":            t0, // no longer selected
			"rule:removed:binary_sensor.a":     t0, // rule removed
			"preset:low_battery:sensor.b":      t0, // preset off
			"repair:x:y":                       t0, // repairs are not held
		}, nil)
		snap := &snapshot{
			states:   []haState{st("binary_sensor.cleared", "off", haAttrs{}, changed), st("binary_sensor.skip", "unavailable", haAttrs{}, changed)},
			registry: newRegistry([]haEntity{{EntityID: "binary_sensor.disabled", DisabledBy: "user"}}, nil, nil, nil, false, false),
		}
		res := evaluate(s, snap, prev, evalNow, nil)
		if got := keysOf(res.issues); !slices.Equal(got, []string{"preset:unavailable:binary_sensor.skip"}) {
			t.Fatalf("issues %v", got)
		}
		if len(res.state.Held) != 0 || len(res.state.Since) != 1 {
			t.Fatalf("state %v", res.state)
		}
	})
	t.Run("v1 state without held", func(t *testing.T) {
		st, ok := decodeState([]byte(`{"v":1,"since":{"a":"2026-12-12T11:00:00Z"}}`))
		if !ok || st.Since["a"] != t0 || len(st.Held) != 0 {
			t.Fatalf("%v %v", ok, st)
		}
		st, ok = decodeState([]byte(`{"v":1,"since":{"a":"2026-12-12T11:00:00Z"},"held":{"a":"2026-12-12T11:30:00Z","orphan":"2026-12-12T11:30:00Z","b":"x"}}`))
		if !ok || fmt.Sprint(st.Held) != "map[a:2026-12-12T11:30:00Z]" {
			t.Fatalf("%v %v", ok, st)
		}
		out, _, _ := st.encodeCapped()
		if string(out) != `{"v":1,"since":{"a":"2026-12-12T11:00:00Z"},"held":{"a":"2026-12-12T11:30:00Z"}}` {
			t.Fatalf("encode %s", out)
		}
	})
}
