package hacoll_test

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/collector"
	"github.com/zeroaggro/zeroaggro/internal/relay/collector/hacoll"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// stepper runs polls against a fake whose get_states is set per step.
type stepper struct {
	t    *testing.T
	f    *fakeHA
	c    *hacoll.Collector
	prev collector.State
}

func (s *stepper) poll(at time.Time, states ...any) collector.Result {
	s.t.Helper()
	if states == nil {
		states = []any{}
	}
	s.f.set(func(f *fakeHA) { f.results["get_states"] = states })
	res, err := collect(s.t, s.c, at, s.prev)
	if err != nil {
		s.t.Fatal(err)
	}
	s.prev = res.State
	return res
}

func newStepper(t *testing.T, mod func(c *hacoll.Config)) *stepper {
	f := newFakeHA(t, true)
	cfg := f.config()
	mod(&cfg)
	c, _ := newCollector(t, cfg, testToken)
	return &stepper{t: t, f: f, c: c}
}

// restored is the placeholder Home Assistant shows for an entity whose
// integration has not loaded yet.
func restored(id string, attrs map[string]any) map[string]any {
	a := map[string]any{"restored": true, "supported_features": 0}
	for k, v := range attrs {
		a[k] = v
	}
	return state(id, "unavailable", a)
}

func sameIssues(a, b []protocol.Observation) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].StableKey != b[i].StableKey || a[i].Title != b[i].Title || a[i].Detail != b[i].Detail || a[i].Severity != b[i].Severity {
			return false
		}
	}
	return true
}

// TestHoldLowBatteryThroughRestart: an open low-battery issue survives one
// poll where Home Assistant shows the restored "unavailable" placeholder,
// and does not re-arm its for_sec timer afterwards.
func TestHoldLowBatteryThroughRestart(t *testing.T) {
	s := newStepper(t, func(c *hacoll.Config) {
		c.Presets = hacoll.PresetsConfig{LowBattery: &hacoll.LowBatteryConfig{}}
	})
	attrs := map[string]any{"device_class": "battery", "unit_of_measurement": "%", "friendly_name": "Door battery"}
	bat := func(v string) any { return state("sensor.door_battery", v, attrs) }

	if r := s.poll(now, bat("9")); len(r.Issues) != 0 {
		t.Fatalf("before for_sec: %+v", r.Issues)
	}
	open := s.poll(now.Add(time.Hour), bat("9"))
	if len(open.Issues) != 1 {
		t.Fatalf("not open after for_sec: %+v", open.Issues)
	}
	openState := open.State

	held := s.poll(now.Add(time.Hour+5*time.Minute), restored("sensor.door_battery", attrs))
	if !sameIssues(held.Issues, open.Issues) {
		t.Fatalf("restart resolved or changed the issue: %+v", held.Issues)
	}
	if !strings.Contains(string(held.State), `"preset:low_battery:sensor.door_battery":"2026-12-12T12:00:00Z"`) {
		t.Fatalf("since changed: %s", held.State)
	}
	if again := s.poll(now.Add(time.Hour+6*time.Minute), restored("sensor.door_battery", attrs)); !bytes.Equal(again.State, held.State) {
		t.Fatalf("held state not stable: %s vs %s", held.State, again.State)
	}

	back := s.poll(now.Add(time.Hour+10*time.Minute), bat("9"))
	if !sameIssues(back.Issues, open.Issues) {
		t.Fatalf("re-armed after the reading came back: %+v", back.Issues)
	}
	if !bytes.Equal(back.State, openState) {
		t.Fatalf("state %s, want %s", back.State, openState)
	}
}

// TestHoldLeakThroughDropout: a leak rule (for_sec 0) stays open while the
// sensor is unavailable or missing.
func TestHoldLeakThroughDropout(t *testing.T) {
	s := newStepper(t, func(c *hacoll.Config) {
		c.Rules = []hacoll.RuleConfig{{Name: "leak", Select: hacoll.MatchConfig{DeviceClass: []string{"moisture"}},
			Condition: hacoll.ConditionConfig{States: []string{"on"}}, Severity: "critical", Title: "Leak: {name}"}}
	})
	attrs := map[string]any{"device_class": "moisture", "friendly_name": "Basement leak"}
	open := s.poll(now, state("binary_sensor.leak", "on", attrs))
	if len(open.Issues) != 1 || open.Issues[0].Title != "Leak: Basement leak" {
		t.Fatalf("open: %+v", open.Issues)
	}
	held := s.poll(now.Add(time.Minute), state("binary_sensor.leak", "unavailable", attrs))
	if len(held.Issues) != 1 || held.Issues[0].StableKey != open.Issues[0].StableKey || held.Issues[0].Title != open.Issues[0].Title ||
		held.Issues[0].Detail != "Entity: binary_sensor.leak\nState: unavailable\nSince: 2026-12-12T10:00:00Z" {
		t.Fatalf("unavailable: %+v", held.Issues)
	}
	missing := s.poll(now.Add(2 * time.Minute))
	if len(missing.Issues) != 1 || missing.Issues[0].StableKey != "rule:leak:binary_sensor.leak" {
		t.Fatalf("missing: %+v", missing.Issues)
	}
	back := s.poll(now.Add(3*time.Minute), state("binary_sensor.leak", "on", attrs))
	if !sameIssues(back.Issues, open.Issues) || !bytes.Equal(back.State, open.State) {
		t.Fatalf("back: %+v %s", back.Issues, back.State)
	}
	// A real "off" clears.
	if r := s.poll(now.Add(4*time.Minute), state("binary_sensor.leak", "off", attrs)); len(r.Issues) != 0 || string(r.State) != `{"v":1,"since":{}}` {
		t.Fatalf("off: %+v %s", r.Issues, r.State)
	}
}

// TestHoldKeepsWaitingTimer: a numeric for_sec timer that is not due yet
// survives an unavailable poll without restarting.
func TestHoldKeepsWaitingTimer(t *testing.T) {
	above := -10.0
	s := newStepper(t, func(c *hacoll.Config) {
		c.Rules = []hacoll.RuleConfig{{Name: "freezer", Select: hacoll.MatchConfig{EntityID: []string{"sensor.freezer"}},
			Condition: hacoll.ConditionConfig{Above: &above, ForSec: 600}, Severity: "warn", Title: "Freezer warm"}}
	})
	freezer := func(v string) any { return state("sensor.freezer", v, map[string]any{"unit_of_measurement": "°C"}) }
	if r := s.poll(now, freezer("-5")); len(r.Issues) != 0 {
		t.Fatalf("t0: %+v", r.Issues)
	}
	if r := s.poll(now.Add(3*time.Minute), freezer("unknown")); len(r.Issues) != 0 || !strings.Contains(string(r.State), "2026-12-12T12:00:00Z") {
		t.Fatalf("t+3m: %+v %s", r.Issues, r.State)
	}
	// Back at t+10m: the 7 held minutes do not count, so the timer
	// resumes at 3 of 10 minutes (since moves to 12:07) and is due at
	// t+17m. It was neither reset nor advanced.
	if r := s.poll(now.Add(10*time.Minute), freezer("-4")); len(r.Issues) != 0 ||
		!strings.Contains(string(r.State), `"rule:freezer:sensor.freezer":"2026-12-12T12:07:00Z"`) {
		t.Fatalf("t+10m: %+v %s", r.Issues, r.State)
	}
	if r := s.poll(now.Add(16*time.Minute), freezer("-4")); len(r.Issues) != 0 {
		t.Fatalf("t+16m: %+v", r.Issues)
	}
	r := s.poll(now.Add(17*time.Minute), freezer("-4"))
	if len(r.Issues) != 1 || !strings.Contains(r.Issues[0].Detail, "Since: 2026-12-12T12:07:00Z") {
		t.Fatalf("t+17m: %+v %s", r.Issues, r.State)
	}
}

// TestSinceSurvivesRestart: Home Assistant resets last_changed at restart;
// a for_sec 0 state rule's "Since:" line keeps the first value.
func TestSinceSurvivesRestart(t *testing.T) {
	s := newStepper(t, func(c *hacoll.Config) {
		c.Rules = []hacoll.RuleConfig{{Name: "door", Select: hacoll.MatchConfig{EntityID: []string{"binary_sensor.door"}},
			Condition: hacoll.ConditionConfig{States: []string{"on"}}, Severity: "warn", Title: "Door open"}}
	})
	door := func(changed string) any {
		st := state("binary_sensor.door", "on", nil)
		st["last_changed"] = changed
		return st
	}
	first := s.poll(now, door("2026-12-12T10:00:00+00:00"))
	after := s.poll(now.Add(time.Hour), door("2026-12-12T12:59:30.5+00:00"))
	if len(first.Issues) != 1 || !sameIssues(first.Issues, after.Issues) || !bytes.Equal(first.State, after.State) {
		t.Fatalf("restart changed the issue: %+v -> %+v", first.Issues, after.Issues)
	}
	if !strings.Contains(after.Issues[0].Detail, "Since: 2026-12-12T10:00:00Z") {
		t.Fatalf("detail = %q", after.Issues[0].Detail)
	}
}

// TestStartupGate: while Home Assistant is not RUNNING the poll fails as
// unreachable after get_config; nothing else is read.
func TestStartupGate(t *testing.T) {
	for _, tc := range []struct {
		config any
		err    string
	}{
		{map[string]any{"state": "STARTING"}, "home assistant is not running yet (state starting)"},
		{map[string]any{"state": "NOT_RUNNING"}, "(state not_running)"},
		{map[string]any{"state": "Weird " + testToken}, "(state invalid)"},
		{map[string]any{"state": "RUNNING"}, ""},
		{map[string]any{"version": "0.99"}, ""}, // no state: an older Home Assistant
		{map[string]any{"state": nil}, ""},
		{map[string]any{"state": "RUNNING", "recovery_mode": true}, "home assistant runs in recovery mode"},
		{map[string]any{"state": "RUNNING", "safe_mode": true}, "home assistant runs in safe mode"},
		{map[string]any{"state": "RUNNING", "recovery_mode": false, "safe_mode": false}, ""},
	} {
		f := newFakeHA(t, true)
		f.set(func(f *fakeHA) {
			f.results["get_config"] = tc.config
			f.results["get_states"] = []any{state("light.a", "unavailable", nil)}
		})
		cfg := f.config()
		zero := 0
		cfg.Presets = hacoll.PresetsConfig{Unavailable: &hacoll.EntityPresetConfig{ForSec: &zero}}
		c, logs := newCollector(t, cfg, testToken)
		res, err := collect(t, c, now, nil)
		if tc.err == "" {
			if err != nil || len(res.Issues) != 1 {
				t.Fatalf("%v: %+v %v", tc.config, res, err)
			}
			continue
		}
		wantKind(t, err, collector.KindUnreachable, logs)
		if !strings.Contains(err.Error(), tc.err) || res.State != nil || res.Issues != nil {
			t.Fatalf("%v: %+v %v", tc.config, res, err)
		}
		if got := f.got(); len(got) != 1 || got[0] != "get_config" {
			t.Fatalf("commands = %v", got)
		}
	}
}

// TestUnavailablePresetClearsOnUnknown: for the unavailable preset
// "unknown" is a reading, so an entity that comes back as "unknown" clears
// the issue at once instead of being held (review 2, P2-A).
func TestUnavailablePresetClearsOnUnknown(t *testing.T) {
	zero := 0
	s := newStepper(t, func(c *hacoll.Config) {
		c.Presets = hacoll.PresetsConfig{Unavailable: &hacoll.EntityPresetConfig{ForSec: &zero}}
	})
	if r := s.poll(now, state("sensor.mqtt_temp", "unavailable", nil)); len(r.Issues) != 1 {
		t.Fatalf("open: %+v", r.Issues)
	}
	r := s.poll(now.Add(time.Minute), state("sensor.mqtt_temp", "unknown", nil))
	if len(r.Issues) != 0 || string(r.State) != `{"v":1,"since":{}}` {
		t.Fatalf("unknown did not clear: %+v %s", r.Issues, r.State)
	}
	// A missing entity clears it too: the preset holds nothing.
	s.poll(now.Add(2*time.Minute), state("sensor.mqtt_temp", "unavailable", nil))
	if r := s.poll(now.Add(3 * time.Minute)); len(r.Issues) != 0 {
		t.Fatalf("missing did not clear: %+v", r.Issues)
	}
}

// TestHoldTimeDoesNotCount: a timer that was not due when its entity lost
// its reading resumes where it stood; the held time does not count towards
// for_sec (review 2, P3-B).
func TestHoldTimeDoesNotCount(t *testing.T) {
	above := -10.0
	s := newStepper(t, func(c *hacoll.Config) {
		c.Rules = []hacoll.RuleConfig{{Name: "freezer", Select: hacoll.MatchConfig{EntityID: []string{"sensor.freezer"}},
			Condition: hacoll.ConditionConfig{Above: &above, ForSec: 3600}, Severity: "warn", Title: "Freezer warm"}}
	})
	freezer := func(v string) any { return state("sensor.freezer", v, nil) }
	s.poll(now, freezer("-5"))                                    // since 12:00
	s.poll(now.Add(10*time.Minute), freezer("unavailable"))       // held from 12:10
	s.poll(now.Add(20*time.Hour), freezer("unavailable"))         // still held
	r := s.poll(now.Add(20*time.Hour+time.Minute), freezer("-5")) // back: 10 min counted, not 20 h
	if len(r.Issues) != 0 {
		t.Fatalf("held time counted towards for_sec: %+v", r.Issues)
	}
	// 10 matching minutes before the hold + 49 after = 59: not yet.
	if r := s.poll(now.Add(20*time.Hour+50*time.Minute), freezer("-5")); len(r.Issues) != 0 {
		t.Fatalf("opened early: %+v", r.Issues)
	}
	if r := s.poll(now.Add(20*time.Hour+51*time.Minute), freezer("-5")); len(r.Issues) != 1 {
		t.Fatalf("not open after 60 min of matching readings: %+v %s", r.Issues, r.State)
	}
}

// TestHoldMissingNeedsValidEntityID: an entity whose ID is not a valid
// Home Assistant entity ID (only a broken or hostile server sends one) is
// ignored, so a key SanitizeKey changed is never traced back to a
// different entity and held (review 2, P3-C).
func TestHoldMissingNeedsValidEntityID(t *testing.T) {
	s := newStepper(t, func(c *hacoll.Config) {
		c.Rules = []hacoll.RuleConfig{{Name: "leak", Select: hacoll.MatchConfig{EntityID: []string{"binary_sensor.*"}},
			Condition: hacoll.ConditionConfig{States: []string{"on"}}, Severity: "critical", Title: "Leak"}}
	})
	odd := state("binary_sensor.a\u202eb", "on", nil)
	if r := s.poll(now, odd, state("binary_sensor.ok", "on", nil)); len(r.Issues) != 1 || r.Issues[0].StableKey != "rule:leak:binary_sensor.ok" {
		t.Fatalf("open: %+v", r.Issues)
	}
	if r := s.poll(now.Add(time.Minute), odd); len(r.Issues) != 1 || r.Issues[0].StableKey != "rule:leak:binary_sensor.ok" {
		t.Fatalf("after: %+v %s", r.Issues, r.State)
	}
	if r := s.poll(now.Add(2*time.Minute), odd, state("binary_sensor.ok", "off", nil)); len(r.Issues) != 0 || string(r.State) != `{"v":1,"since":{}}` {
		t.Fatalf("cleared: %+v %s", r.Issues, r.State)
	}
}
