package reconciler_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/reconciler"
)

var (
	scopeA = reconciler.Scope{Project: "proj_a", Source: "src_x"}
	t0     = time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	t1     = t0.Add(time.Minute)
)

func obs(key string, sev protocol.Severity, title string, tags ...string) protocol.Observation {
	return protocol.Observation{StableKey: protocol.StableKey(key), Severity: sev, Title: title, RouteTags: tags}
}

// standing builds an open issue in scopeA first seen at t0.
func standing(key string, sev protocol.Severity, title string, tags ...string) protocol.Issue {
	if tags == nil {
		tags = []string{}
	}
	return protocol.Issue{
		ID:          protocol.IssueKey{Project: scopeA.Project, Source: scopeA.Source, StableKey: protocol.StableKey(key)}.String(),
		ProjectID:   scopeA.Project,
		SourceID:    scopeA.Source,
		StableKey:   protocol.StableKey(key),
		Severity:    sev,
		Title:       title,
		RouteTags:   tags,
		Status:      protocol.StatusOpen,
		FirstSeenAt: t0,
		LastSeenAt:  t0,
	}
}

// at returns is with LastSeenAt set to t.
func at(is protocol.Issue, t time.Time) protocol.Issue { is.LastSeenAt = t; return is }

func resolved(is protocol.Issue, t time.Time) protocol.Issue {
	is.Status = protocol.StatusResolved
	is.ResolvedAt = &t
	return is
}

func ptr(is protocol.Issue) *protocol.Issue { return &is }

func opened(key string, sev protocol.Severity, title string, tags ...string) protocol.Issue {
	is := standing(key, sev, title, tags...)
	is.FirstSeenAt, is.LastSeenAt = t1, t1
	return is
}

func TestReconcile(t *testing.T) {
	diskWarn := standing("disk", protocol.SeverityWarn, "Disk 85%")
	diskCrit := standing("disk", protocol.SeverityCritical, "Disk 95%")
	pr := standing("github:repo#pr-4", protocol.SeverityInfo, "PR #4", "dev", "ops")

	tests := []struct {
		name         string
		standing     []protocol.Issue
		observed     []protocol.Observation
		wantEvents   []reconciler.Event
		wantStanding []protocol.Issue
	}{
		{
			name:         "appear warn: open, silent",
			observed:     []protocol.Observation{obs("disk", protocol.SeverityWarn, "Disk 85%")},
			wantEvents:   []reconciler.Event{{Kind: reconciler.EventOpen, Issue: opened("disk", protocol.SeverityWarn, "Disk 85%")}},
			wantStanding: []protocol.Issue{opened("disk", protocol.SeverityWarn, "Disk 85%")},
		},
		{
			name:         "appear critical: open, notify",
			observed:     []protocol.Observation{obs("disk", protocol.SeverityCritical, "Disk 95%")},
			wantEvents:   []reconciler.Event{{Kind: reconciler.EventOpen, Issue: opened("disk", protocol.SeverityCritical, "Disk 95%"), Notify: true}},
			wantStanding: []protocol.Issue{opened("disk", protocol.SeverityCritical, "Disk 95%")},
		},
		{
			name:     "appear info with unsorted tags: normalized",
			observed: []protocol.Observation{obs("pr", protocol.SeverityInfo, "PR", "ops", "dev")},
			wantEvents: []reconciler.Event{{Kind: reconciler.EventOpen,
				Issue: opened("pr", protocol.SeverityInfo, "PR", "dev", "ops")}},
			wantStanding: []protocol.Issue{opened("pr", protocol.SeverityInfo, "PR", "dev", "ops")},
		},
		{
			name:     "title change: update, silent",
			standing: []protocol.Issue{diskWarn},
			observed: []protocol.Observation{obs("disk", protocol.SeverityWarn, "Disk 88%")},
			wantEvents: []reconciler.Event{{Kind: reconciler.EventUpdate,
				Issue: at(standing("disk", protocol.SeverityWarn, "Disk 88%"), t1), Previous: ptr(diskWarn)}},
			wantStanding: []protocol.Issue{at(standing("disk", protocol.SeverityWarn, "Disk 88%"), t1)},
		},
		{
			name:     "escalate warn to critical: update, notify",
			standing: []protocol.Issue{diskWarn},
			observed: []protocol.Observation{obs("disk", protocol.SeverityCritical, "Disk 85%")},
			wantEvents: []reconciler.Event{{Kind: reconciler.EventUpdate,
				Issue: at(standing("disk", protocol.SeverityCritical, "Disk 85%"), t1), Previous: ptr(diskWarn), Notify: true}},
			wantStanding: []protocol.Issue{at(standing("disk", protocol.SeverityCritical, "Disk 85%"), t1)},
		},
		{
			name:     "de-escalate critical to warn: update, silent",
			standing: []protocol.Issue{diskCrit},
			observed: []protocol.Observation{obs("disk", protocol.SeverityWarn, "Disk 95%")},
			wantEvents: []reconciler.Event{{Kind: reconciler.EventUpdate,
				Issue: at(standing("disk", protocol.SeverityWarn, "Disk 95%"), t1), Previous: ptr(diskCrit)}},
			wantStanding: []protocol.Issue{at(standing("disk", protocol.SeverityWarn, "Disk 95%"), t1)},
		},
		{
			name:     "critical stays critical with new title: update, silent",
			standing: []protocol.Issue{diskCrit},
			observed: []protocol.Observation{obs("disk", protocol.SeverityCritical, "Disk 97%")},
			wantEvents: []reconciler.Event{{Kind: reconciler.EventUpdate,
				Issue: at(standing("disk", protocol.SeverityCritical, "Disk 97%"), t1), Previous: ptr(diskCrit)}},
			wantStanding: []protocol.Issue{at(standing("disk", protocol.SeverityCritical, "Disk 97%"), t1)},
		},
		{
			name:     "info to warn: update, silent",
			standing: []protocol.Issue{standing("disk", protocol.SeverityInfo, "Disk 85%")},
			observed: []protocol.Observation{obs("disk", protocol.SeverityWarn, "Disk 85%")},
			wantEvents: []reconciler.Event{{Kind: reconciler.EventUpdate,
				Issue: at(standing("disk", protocol.SeverityWarn, "Disk 85%"), t1), Previous: ptr(standing("disk", protocol.SeverityInfo, "Disk 85%"))}},
			wantStanding: []protocol.Issue{at(standing("disk", protocol.SeverityWarn, "Disk 85%"), t1)},
		},
		{
			name:     "detail and url change: update",
			standing: []protocol.Issue{diskWarn},
			observed: []protocol.Observation{{StableKey: "disk", Severity: protocol.SeverityWarn, Title: "Disk 85%", Detail: "sda1", URL: "https://host/disk"}},
			wantEvents: []reconciler.Event{{Kind: reconciler.EventUpdate,
				Issue: func() protocol.Issue {
					is := at(diskWarn, t1)
					is.Detail, is.URL = "sda1", "https://host/disk"
					return is
				}(), Previous: ptr(diskWarn)}},
			wantStanding: []protocol.Issue{func() protocol.Issue {
				is := at(diskWarn, t1)
				is.Detail, is.URL = "sda1", "https://host/disk"
				return is
			}()},
		},
		{
			name:     "route tag set change: update",
			standing: []protocol.Issue{pr},
			observed: []protocol.Observation{obs("github:repo#pr-4", protocol.SeverityInfo, "PR #4", "dev")},
			wantEvents: []reconciler.Event{{Kind: reconciler.EventUpdate,
				Issue: at(standing("github:repo#pr-4", protocol.SeverityInfo, "PR #4", "dev"), t1), Previous: ptr(pr)}},
			wantStanding: []protocol.Issue{at(standing("github:repo#pr-4", protocol.SeverityInfo, "PR #4", "dev"), t1)},
		},
		{
			name:         "unchanged: no event, last_seen bumped, first_seen kept",
			standing:     []protocol.Issue{diskWarn},
			observed:     []protocol.Observation{obs("disk", protocol.SeverityWarn, "Disk 85%")},
			wantStanding: []protocol.Issue{at(diskWarn, t1)},
		},
		{
			name:         "route tag reorder: no event",
			standing:     []protocol.Issue{pr},
			observed:     []protocol.Observation{obs("github:repo#pr-4", protocol.SeverityInfo, "PR #4", "ops", "dev")},
			wantStanding: []protocol.Issue{at(pr, t1)},
		},
		{
			name:         "nil vs empty route tags: no event",
			standing:     []protocol.Issue{func() protocol.Issue { is := diskWarn; is.RouteTags = nil; return is }()},
			observed:     []protocol.Observation{{StableKey: "disk", Severity: protocol.SeverityWarn, Title: "Disk 85%", RouteTags: []string{}}},
			wantStanding: []protocol.Issue{at(diskWarn, t1)},
		},
		{
			name:         "disappear: resolve, silent, last_seen unchanged",
			standing:     []protocol.Issue{diskCrit, pr},
			observed:     []protocol.Observation{obs("github:repo#pr-4", protocol.SeverityInfo, "PR #4", "dev", "ops")},
			wantEvents:   []reconciler.Event{{Kind: reconciler.EventResolve, Issue: resolved(diskCrit, t1), Previous: ptr(diskCrit)}},
			wantStanding: []protocol.Issue{at(pr, t1)},
		},
		{
			name:     "all clear: empty snapshot resolves everything, sorted",
			standing: []protocol.Issue{pr, diskWarn},
			observed: []protocol.Observation{},
			wantEvents: []reconciler.Event{
				{Kind: reconciler.EventResolve, Issue: resolved(diskWarn, t1), Previous: ptr(diskWarn)},
				{Kind: reconciler.EventResolve, Issue: resolved(pr, t1), Previous: ptr(pr)},
			},
		},
		{
			name:     "mixed round: events sorted by stable key",
			standing: []protocol.Issue{standing("b", protocol.SeverityWarn, "B"), standing("d", protocol.SeverityWarn, "D")},
			observed: []protocol.Observation{
				obs("c", protocol.SeverityCritical, "C"),
				obs("a", protocol.SeverityInfo, "A"),
				obs("b", protocol.SeverityCritical, "B"),
			},
			wantEvents: []reconciler.Event{
				{Kind: reconciler.EventOpen, Issue: opened("a", protocol.SeverityInfo, "A")},
				{Kind: reconciler.EventUpdate, Issue: at(standing("b", protocol.SeverityCritical, "B"), t1), Previous: ptr(standing("b", protocol.SeverityWarn, "B")), Notify: true},
				{Kind: reconciler.EventOpen, Issue: opened("c", protocol.SeverityCritical, "C"), Notify: true},
				{Kind: reconciler.EventResolve, Issue: resolved(standing("d", protocol.SeverityWarn, "D"), t1), Previous: ptr(standing("d", protocol.SeverityWarn, "D"))},
			},
			wantStanding: []protocol.Issue{
				opened("a", protocol.SeverityInfo, "A"),
				at(standing("b", protocol.SeverityCritical, "B"), t1),
				opened("c", protocol.SeverityCritical, "C"),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			standingCopy := deepCopy(tt.standing)
			observedCopy := slices.Clone(tt.observed)
			for i := range observedCopy {
				observedCopy[i].RouteTags = slices.Clone(tt.observed[i].RouteTags)
			}

			res, err := reconciler.Reconcile(scopeA, tt.standing, tt.observed, t1)
			if err != nil {
				t.Fatalf("Reconcile: %v", err)
			}
			if !reflect.DeepEqual(res.Events, tt.wantEvents) {
				t.Errorf("events\n got: %s\nwant: %s", fmtEvents(res.Events), fmtEvents(tt.wantEvents))
			}
			if !reflect.DeepEqual(res.Standing, tt.wantStanding) {
				t.Errorf("standing\n got: %+v\nwant: %+v", res.Standing, tt.wantStanding)
			}
			for _, is := range res.Standing {
				if err := is.Validate(); err != nil {
					t.Errorf("standing issue invalid: %v", err)
				}
			}
			for _, ev := range res.Events {
				if err := ev.Issue.Validate(); err != nil {
					t.Errorf("event issue invalid: %v", err)
				}
			}
			if !reflect.DeepEqual(tt.standing, standingCopy) {
				t.Error("Reconcile mutated standing")
			}
			if !reflect.DeepEqual(tt.observed, observedCopy) {
				t.Error("Reconcile mutated observed")
			}
		})
	}
}

func TestReconcileDoesNotAliasInputs(t *testing.T) {
	in := []protocol.Observation{obs("k", protocol.SeverityInfo, "T", "b", "a")}
	res, err := reconciler.Reconcile(scopeA, nil, in, t1)
	if err != nil {
		t.Fatal(err)
	}
	res.Standing[0].RouteTags[0] = "zzz"
	if in[0].RouteTags[0] != "b" || in[0].RouteTags[1] != "a" {
		t.Fatalf("observed route tags changed: %v", in[0].RouteTags)
	}

	st := []protocol.Issue{standing("k", protocol.SeverityInfo, "T", "a")}
	res, err = reconciler.Reconcile(scopeA, st, nil, t1)
	if err != nil {
		t.Fatal(err)
	}
	res.Events[0].Issue.RouteTags[0] = "zzz"
	res.Events[0].Previous.RouteTags[0] = "yyy"
	if st[0].RouteTags[0] != "a" || st[0].ResolvedAt != nil {
		t.Fatalf("standing changed: %+v", st[0])
	}
}

func TestReconcileErrors(t *testing.T) {
	other := standing("disk", protocol.SeverityWarn, "Disk")
	other.SourceID = "src_y"
	notOpen := resolved(standing("disk", protocol.SeverityWarn, "Disk"), t0)
	tests := []struct {
		name     string
		scope    reconciler.Scope
		standing []protocol.Issue
		observed []protocol.Observation
		now      time.Time
		want     string
	}{
		{"invalid scope", reconciler.Scope{Project: "a:b", Source: "s"}, nil, nil, t1, "invalid scope"},
		{"empty scope", reconciler.Scope{}, nil, nil, t1, "invalid scope"},
		{"zero now", scopeA, nil, nil, time.Time{}, "now must be set"},
		{"standing outside scope", scopeA, []protocol.Issue{other}, nil, t1, "outside scope"},
		{"standing not open", scopeA, []protocol.Issue{notOpen}, nil, t1, "want open"},
		{"duplicate standing", scopeA, []protocol.Issue{standing("k", protocol.SeverityInfo, "T"), standing("k", protocol.SeverityInfo, "T")}, nil, t1, "duplicate standing"},
		{"duplicate observed", scopeA, nil, []protocol.Observation{obs("k", protocol.SeverityInfo, "T"), obs("k", protocol.SeverityWarn, "U")}, t1, "duplicate observed"},
		{"invalid observation", scopeA, nil, []protocol.Observation{obs("k", protocol.SeverityInfo, "T"), obs("j", "loud", "T")}, t1, "observed[1]: protocol: severity"},
		{"observation with javascript url", scopeA, nil, []protocol.Observation{{StableKey: "k", Severity: protocol.SeverityInfo, Title: "T", URL: "javascript:alert(1)"}}, t1, "observed[0]: protocol: url"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := reconciler.Reconcile(tt.scope, tt.standing, tt.observed, tt.now)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want containing %q", err, tt.want)
			}
			if res.Events != nil || res.Standing != nil {
				t.Errorf("want empty result on error, got %+v", res)
			}
		})
	}
}

func TestReconcileNormalizesNowToUTC(t *testing.T) {
	berlin := time.FixedZone("CET", 3600)
	res, err := reconciler.Reconcile(scopeA, nil, []protocol.Observation{obs("k", protocol.SeverityInfo, "T")}, t1.In(berlin))
	if err != nil {
		t.Fatal(err)
	}
	if loc := res.Standing[0].FirstSeenAt.Location(); loc != time.UTC {
		t.Fatalf("first_seen_at location = %v, want UTC", loc)
	}
}

func deepCopy(in []protocol.Issue) []protocol.Issue {
	if in == nil {
		return nil
	}
	out := make([]protocol.Issue, len(in))
	for i, is := range in {
		is.RouteTags = slices.Clone(is.RouteTags)
		out[i] = is
	}
	return out
}

func fmtEvents(evs []reconciler.Event) string {
	var b strings.Builder
	for _, ev := range evs {
		b.WriteString("\n  ")
		b.WriteString(string(ev.Kind))
		b.WriteString(" ")
		b.WriteString(string(ev.Issue.StableKey))
		b.WriteString(" ")
		b.WriteString(string(ev.Issue.Severity))
		if ev.Notify {
			b.WriteString(" notify")
		}
		if ev.Previous != nil {
			b.WriteString(" prev=" + string(ev.Previous.Severity) + "/" + ev.Previous.Title)
		}
		b.WriteString(" " + ev.Issue.Title)
	}
	return b.String()
}

// Occurrences are keyed by (ID, FirstSeenAt), so stamped times must survive a
// round trip through microsecond-precision storage unchanged.
func TestReconcileStampsMicrosecondUTC(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 123456789, time.FixedZone("CET", 3600))
	res, err := reconciler.Reconcile(scopeA, nil, []protocol.Observation{obs("k", protocol.SeverityInfo, "T")}, now)
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 12, 11, 11, 0, 0, 123456000, time.UTC)
	got := res.Standing[0]
	if got.FirstSeenAt != want || got.LastSeenAt != want {
		t.Fatalf("first/last = %v/%v, want %v (UTC, truncated to µs)", got.FirstSeenAt, got.LastSeenAt, want)
	}
}
