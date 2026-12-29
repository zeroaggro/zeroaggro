package update_test

import (
	"errors"
	"testing"

	"github.com/zeroaggro/zeroaggro/pkg/update"
)

func TestEvaluate(t *testing.T) {
	type tc struct {
		name           string
		current        string
		target         string
		minUpdateFrom  string
		securityForced bool
		policy         update.Policy
		action         update.Action
		major          bool
	}
	tests := []tc{
		{name: "dev build never updates", current: "dev", target: "v1.2.3", policy: update.PolicyAuto, action: update.ActionNone},
		{name: "equal", current: "v1.2.3", target: "v1.2.3", policy: update.PolicyAuto, action: update.ActionNone},
		{name: "ahead of channel (edge build on stable)", current: "v1.2.4-edge.7.gabcdef0", target: "v1.2.3", policy: update.PolicyAuto, action: update.ActionNone},
		{name: "ahead by major", current: "v2.0.0", target: "v1.9.9", policy: update.PolicyNotify, action: update.ActionNone},
		{name: "patch auto", current: "v1.2.3", target: "v1.2.4", policy: update.PolicyAuto, action: update.ActionUpdate},
		{name: "patch notify", current: "v1.2.3", target: "v1.2.4", policy: update.PolicyNotify, action: update.ActionNotify},
		{name: "minor auto", current: "v1.2.3", target: "v1.3.0", policy: update.PolicyAuto, action: update.ActionUpdate},
		{name: "minor notify", current: "v1.2.3", target: "v1.3.0", policy: update.PolicyNotify, action: update.ActionNotify},
		{name: "edge to newer edge auto", current: "v1.2.4-edge.9.gabcdef0", target: "v1.2.4-edge.10.g1234567", policy: update.PolicyAuto, action: update.ActionUpdate},
		{name: "0.1 to 0.2 auto updates", current: "v0.1.5", target: "v0.2.0", policy: update.PolicyAuto, action: update.ActionUpdate},
		{name: "0.x to 1.0 notifies under auto", current: "v0.9.0", target: "v1.0.0", policy: update.PolicyAuto, action: update.ActionNotify, major: true},
		{name: "1.x to 2.0 notifies under auto", current: "v1.9.0", target: "v2.0.0", policy: update.PolicyAuto, action: update.ActionNotify, major: true},
		{name: "1.x to 2.0 notifies under notify", current: "v1.9.0", target: "v2.0.0", policy: update.PolicyNotify, action: update.ActionNotify, major: true},
		{name: "below min_update_from blocked", current: "v1.0.0", target: "v1.3.0", minUpdateFrom: "v1.1.0", policy: update.PolicyAuto, action: update.ActionBlocked},
		{name: "below min_update_from blocked under notify", current: "v1.0.0", target: "v1.3.0", minUpdateFrom: "v1.1.0", policy: update.PolicyNotify, action: update.ActionBlocked},
		{name: "at min_update_from updates", current: "v1.1.0", target: "v1.3.0", minUpdateFrom: "v1.1.0", policy: update.PolicyAuto, action: update.ActionUpdate},
		{name: "security_forced carried, auto", current: "v1.2.3", target: "v1.2.4", securityForced: true, policy: update.PolicyAuto, action: update.ActionUpdate},
		{name: "security_forced never overrides notify", current: "v1.2.3", target: "v1.2.4", securityForced: true, policy: update.PolicyNotify, action: update.ActionNotify},
		{name: "security_forced never overrides a major", current: "v1.2.3", target: "v2.0.0", securityForced: true, policy: update.PolicyAuto, action: update.ActionNotify, major: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := validManifest()
			m.Version, m.MinUpdateFrom, m.SecurityForced = tt.target, tt.minUpdateFrom, tt.securityForced
			d, err := update.Evaluate(tt.current, m, tt.policy)
			if err != nil {
				t.Fatal(err)
			}
			if d.Action != tt.action || d.Major != tt.major || d.SecurityForced != tt.securityForced ||
				d.Current != tt.current || d.Target != tt.target || d.Reason == "" {
				t.Fatalf("decision = %+v, want action %s major %v security %v", d, tt.action, tt.major, tt.securityForced)
			}
		})
	}
}

func TestEvaluateErrors(t *testing.T) {
	m := validManifest()
	if _, err := update.Evaluate("1.2.3", m, update.PolicyAuto); !errors.Is(err, update.ErrInvalidVersion) {
		t.Errorf("invalid current: err = %v", err)
	}
	if _, err := update.Evaluate("", m, update.PolicyAuto); !errors.Is(err, update.ErrInvalidVersion) {
		t.Errorf("empty current: err = %v", err)
	}
	for _, p := range []update.Policy{"", "off", "AUTO"} {
		if _, err := update.Evaluate("v1.0.0", m, p); err == nil {
			t.Errorf("policy %q: want error", p)
		}
	}
	bad := m
	bad.Version = "nope"
	if _, err := update.Evaluate("v1.0.0", bad, update.PolicyAuto); !errors.Is(err, update.ErrInvalidManifest) {
		t.Errorf("invalid manifest version: err = %v", err)
	}
}
