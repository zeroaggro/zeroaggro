package collector

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/agent/ingest"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

type fakeUpgrade struct{ st ingest.UpgradeStatus }

func (f *fakeUpgrade) UpgradeStatus() ingest.UpgradeStatus { return f.st }

var upgradeNow = time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)

func collectProtocol(t *testing.T, c Collector) *protocol.Snapshot {
	t.Helper()
	res, err := c.Collect(context.Background(), upgradeNow)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(res.Metrics) != 0 {
		t.Errorf("metrics = %v, want none", res.Metrics)
	}
	return res.Snapshot
}

func primaryRejection() ingest.UpgradeRejection {
	return ingest.UpgradeRejection{Endpoint: "primary", URL: "https://user:secret@cloud.example:8443/some/path?token=x", MinVersion: 2}
}

func fallbackRejection() ingest.UpgradeRejection {
	return ingest.UpgradeRejection{Endpoint: "fallback", URL: "http://relay.lan:8080", MinVersion: 3}
}

// No refusal is an empty snapshot: the collector judges its whole source,
// so it resolves a refusal the agent no longer meets (after an upgrade).
func TestProtocolHealthyIsEmptySnapshot(t *testing.T) {
	c := NewProtocol("host/protocol", &fakeUpgrade{st: ingest.UpgradeStatus{HasFallback: true}})
	snap := collectProtocol(t, c)
	if snap == nil || snap.SourceID != "host/protocol" || len(snap.Issues) != 0 || snap.Issues == nil {
		t.Errorf("snapshot = %+v, want an empty issue list on host/protocol", snap)
	}
	if c.Name() != "host/protocol" {
		t.Errorf("Name = %q", c.Name())
	}
}

func TestProtocolUpgradeRequiredIssue(t *testing.T) {
	for _, tc := range []struct {
		name     string
		st       ingest.UpgradeStatus
		severity protocol.Severity // critical when empty
		title    string
		contains []string
		absent   []string
	}{
		{
			name:  "primary with fallback",
			st:    ingest.UpgradeStatus{Rejecting: []ingest.UpgradeRejection{primaryRejection()}, HasFallback: true},
			title: "Primary receiver no longer accepts this agent version",
			contains: []string{"(cloud.example:8443)", "protocol version 1", "oldest accepted version is 2",
				"reports to its fallback meanwhile", "15 minutes, doubling up to 6 hours", "Upgrade zeroaggro-agent"},
			absent: []string{"secret", "user", "/some/path", "token"},
		},
		{
			name:     "primary without fallback",
			st:       ingest.UpgradeStatus{Rejecting: []ingest.UpgradeRejection{primaryRejection()}},
			title:    "Primary receiver no longer accepts this agent version",
			contains: []string{"has no fallback and delivers nothing"},
			absent:   []string{"meanwhile"},
		},
		{
			// The agent still reports to its primary: warn, not critical.
			name:     "fallback only",
			st:       ingest.UpgradeStatus{Rejecting: []ingest.UpgradeRejection{fallbackRejection()}, HasFallback: true},
			severity: protocol.SeverityWarn,
			title:    "Fallback receiver no longer accepts this agent version",
			contains: []string{"(relay.lan:8080)", "oldest accepted version is 3", "keeps reporting to its primary"},
		},
		{
			name:     "both",
			st:       ingest.UpgradeStatus{Rejecting: []ingest.UpgradeRejection{primaryRejection(), fallbackRejection()}, HasFallback: true},
			title:    "Primary and fallback receivers no longer accept this agent version",
			contains: []string{"cloud.example:8443", "relay.lan:8080", "delivers nothing until one accepts it again"},
		},
		{
			name:     "unknown oldest version and unparsable URL",
			st:       ingest.UpgradeStatus{Rejecting: []ingest.UpgradeRejection{{Endpoint: "primary", URL: "::bad"}}},
			title:    "Primary receiver no longer accepts this agent version",
			contains: []string{"the primary receiver no longer accepts protocol version 1."},
			absent:   []string{"oldest accepted", "()"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snap := collectProtocol(t, NewProtocol("host/protocol", &fakeUpgrade{st: tc.st}))
			if snap == nil || len(snap.Issues) != 1 {
				t.Fatalf("snapshot = %+v, want one issue", snap)
			}
			o := snap.Issues[0]
			sev := tc.severity
			if sev == "" {
				sev = protocol.SeverityCritical
			}
			if o.StableKey != UpgradeRequiredKey || o.Severity != sev || o.Title != tc.title {
				t.Errorf("issue = %q %q %q", o.StableKey, o.Severity, o.Title)
			}
			for _, s := range tc.contains {
				if !strings.Contains(o.Detail, s) {
					t.Errorf("detail %q lacks %q", o.Detail, s)
				}
			}
			for _, s := range tc.absent {
				if strings.Contains(o.Detail, s) {
					t.Errorf("detail %q contains %q", o.Detail, s)
				}
			}
		})
	}
}

// Once the refusing receiver accepts the agent again, the next round's
// snapshot is empty: the issue resolves on the same source.
func TestProtocolIssueResolvesOnceAccepted(t *testing.T) {
	up := &fakeUpgrade{st: ingest.UpgradeStatus{Rejecting: []ingest.UpgradeRejection{primaryRejection()}, HasFallback: true}}
	c := NewProtocol("host/protocol", up)
	if snap := collectProtocol(t, c); len(snap.Issues) != 1 {
		t.Fatalf("while refused: %+v", snap)
	}
	up.st = ingest.UpgradeStatus{HasFallback: true}
	if snap := collectProtocol(t, c); snap == nil || snap.SourceID != "host/protocol" || snap.Issues == nil || len(snap.Issues) != 0 {
		t.Fatalf("after the receiver accepts again: %+v, want an empty issue list", snap)
	}
}

// The issue's text must not change while only the backoff advances, so a
// sink does not re-notify on every probe.
func TestProtocolUpgradeTextIsStable(t *testing.T) {
	up := &fakeUpgrade{st: ingest.UpgradeStatus{Rejecting: []ingest.UpgradeRejection{primaryRejection()}, HasFallback: true}}
	c := NewProtocol("host/protocol", up)
	first := collectProtocol(t, c).Issues[0]
	// Same receivers refusing, a later round: identical issue.
	res, err := c.Collect(context.Background(), upgradeNow.Add(6*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Snapshot.Issues[0]; !reflect.DeepEqual(got, first) {
		t.Errorf("issue changed between rounds:\n%+v\n%+v", first, got)
	}
}

func TestFormatHours(t *testing.T) {
	for d, want := range map[time.Duration]string{15 * time.Minute: "15 minutes", 6 * time.Hour: "6 hours", 90 * time.Minute: "90 minutes"} {
		if got := formatHours(d); got != want {
			t.Errorf("formatHours(%v) = %q, want %q", d, got, want)
		}
	}
}
