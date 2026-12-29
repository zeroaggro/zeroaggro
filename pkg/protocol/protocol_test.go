package protocol_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

const validBatch = `{
  "version": 1,
  "sent_at": "2026-12-11T14:00:00Z",
  "heartbeat": {"agent_version": "0.1.0", "hostname": "home-server", "os": "linux", "arch": "amd64", "interval_sec": 60},
  "snapshots": [
    {
      "source_id": "src_github",
      "observed_at": "2026-12-11T13:59:58Z",
      "issues": [
        {
          "stable_key": "github:HomeWarden#pr-4",
          "severity": "warn",
          "title": "HomeWarden #4: bump vite",
          "detail": "Opened by dependabot 2d ago",
          "url": "https://github.com/example/HomeWarden/pull/4",
          "route_tags": ["ops"]
        }
      ]
    },
    {"source_id": "src_disk", "observed_at": "2026-12-11T13:59:59Z", "issues": []}
  ],
  "metrics": [
    {"time": "2026-12-11T13:59:59Z", "source_id": "src_host", "metric_name": "cpu_usage_percent", "value": 12.5}
  ]
}`

func ts(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestDecodeBatchValid(t *testing.T) {
	got, err := protocol.DecodeBatch(strings.NewReader(validBatch))
	if err != nil {
		t.Fatalf("DecodeBatch: %v", err)
	}
	want := protocol.Batch{
		Version: 1,
		SentAt:  ts("2026-12-11T14:00:00Z"),
		Heartbeat: protocol.Heartbeat{
			AgentVersion: "0.1.0", Hostname: "home-server", OS: "linux", Arch: "amd64", IntervalSec: 60,
		},
		Snapshots: []protocol.Snapshot{
			{
				SourceID:   "src_github",
				ObservedAt: ts("2026-12-11T13:59:58Z"),
				Issues: []protocol.Observation{{
					StableKey: "github:HomeWarden#pr-4",
					Severity:  protocol.SeverityWarn,
					Title:     "HomeWarden #4: bump vite",
					Detail:    "Opened by dependabot 2d ago",
					URL:       "https://github.com/example/HomeWarden/pull/4",
					RouteTags: []string{"ops"},
				}},
			},
			{SourceID: "src_disk", ObservedAt: ts("2026-12-11T13:59:59Z"), Issues: []protocol.Observation{}},
		},
		Metrics: []protocol.MetricSample{
			{Time: ts("2026-12-11T13:59:59Z"), SourceID: "src_host", MetricName: "cpu_usage_percent", Value: 12.5},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("decoded batch mismatch\n got: %+v\nwant: %+v", got, want)
	}

	// Round trip: encode and decode again yields the same batch, and the
	// all-clear snapshot keeps "issues": [].
	enc, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(enc), `"source_id":"src_disk","observed_at":"2026-12-11T13:59:59Z","issues":[]`) {
		t.Errorf("all-clear snapshot lost its empty array: %s", enc)
	}
	again, err := protocol.DecodeBatch(strings.NewReader(string(enc)))
	if err != nil {
		t.Fatalf("re-decode: %v", err)
	}
	if !reflect.DeepEqual(again, want) {
		t.Fatalf("round trip mismatch\n got: %+v\nwant: %+v", again, want)
	}
}

func TestDecodeBatchAcceptsUnknownFields(t *testing.T) {
	in := strings.Replace(validBatch, `"version": 1,`, `"version": 1, "future_field": {"x": 1}, "project_id": "proj_evil",`, 1)
	in = strings.Replace(in, `"severity": "warn",`, `"severity": "warn", "new_optional": true,`, 1)
	if _, err := protocol.DecodeBatch(strings.NewReader(in)); err != nil {
		t.Fatalf("unknown fields must be ignored, got %v", err)
	}
}

func TestDecodeBatchActiveEndpoint(t *testing.T) {
	for _, tc := range []struct {
		name string
		json string // inserted after interval_sec
		want protocol.ActiveEndpoint
	}{
		{"omitted (older agent)", ``, ""},
		{"explicit empty", `, "active_endpoint": ""`, ""},
		{"null", `, "active_endpoint": null`, ""},
		{"primary", `, "active_endpoint": "primary"`, protocol.ActiveEndpointPrimary},
		{"fallback", `, "active_endpoint": "fallback"`, protocol.ActiveEndpointFallback},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := strings.Replace(validBatch, `"interval_sec": 60`, `"interval_sec": 60`+tc.json, 1)
			b, err := protocol.DecodeBatch(strings.NewReader(in))
			if err != nil {
				t.Fatal(err)
			}
			if b.Heartbeat.ActiveEndpoint != tc.want {
				t.Fatalf("active_endpoint = %q, want %q", b.Heartbeat.ActiveEndpoint, tc.want)
			}
			enc, err := json.Marshal(b.Heartbeat)
			if err != nil {
				t.Fatal(err)
			}
			// Unset stays off the wire, so receivers of older builds see
			// exactly the bytes they saw before.
			if has := strings.Contains(string(enc), "active_endpoint"); has != (tc.want != "") {
				t.Fatalf("encoded heartbeat %s", enc)
			}
		})
	}
	if protocol.ActiveEndpoint("").Valid() || protocol.ActiveEndpoint("relay").Valid() ||
		!protocol.ActiveEndpointPrimary.Valid() || !protocol.ActiveEndpointFallback.Valid() {
		t.Fatal("ActiveEndpoint.Valid is wrong")
	}
}

// failover_reason is an open code (ADR 0002 §8): a receiver accepts a
// reason it does not know, so a later agent never loses its data to it.
func TestDecodeBatchFailoverReason(t *testing.T) {
	for _, tc := range []struct {
		name string
		json string // inserted after interval_sec
		want protocol.FailoverReason
	}{
		{"omitted (ordinary failover or older agent)", `, "active_endpoint": "fallback"`, ""},
		{"explicit empty", `, "active_endpoint": "fallback", "failover_reason": ""`, ""},
		{"empty beside primary", `, "active_endpoint": "primary", "failover_reason": ""`, ""},
		{"upgrade_required", `, "active_endpoint": "fallback", "failover_reason": "upgrade_required"`, protocol.FailoverReasonUpgradeRequired},
		{"unknown reason", `, "active_endpoint": "fallback", "failover_reason": "maintenance_2027"`, "maintenance_2027"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := strings.Replace(validBatch, `"interval_sec": 60`, `"interval_sec": 60`+tc.json, 1)
			b, err := protocol.DecodeBatch(strings.NewReader(in))
			if err != nil {
				t.Fatal(err)
			}
			if b.Heartbeat.FailoverReason != tc.want {
				t.Fatalf("failover_reason = %q, want %q", b.Heartbeat.FailoverReason, tc.want)
			}
			enc, err := json.Marshal(b.Heartbeat)
			if err != nil {
				t.Fatal(err)
			}
			if has := strings.Contains(string(enc), "failover_reason"); has != (tc.want != "") {
				t.Fatalf("encoded heartbeat %s", enc)
			}
		})
	}
}

func TestDecodeBatchRecoveryProbeSec(t *testing.T) {
	for _, tc := range []struct {
		name string
		json string // inserted after interval_sec
		want int
	}{
		{"omitted (older agent or no fallback)", ``, 0},
		{"explicit zero", `, "recovery_probe_sec": 0`, 0},
		{"null", `, "recovery_probe_sec": null`, 0},
		{"one second", `, "recovery_probe_sec": 1`, 1},
		{"default", `, "recovery_probe_sec": 60`, 60},
		{"maximum", `, "recovery_probe_sec": 86400`, protocol.MaxIntervalSec},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := strings.Replace(validBatch, `"interval_sec": 60`, `"interval_sec": 60`+tc.json, 1)
			b, err := protocol.DecodeBatch(strings.NewReader(in))
			if err != nil {
				t.Fatal(err)
			}
			if b.Heartbeat.RecoveryProbeSec != tc.want {
				t.Fatalf("recovery_probe_sec = %d, want %d", b.Heartbeat.RecoveryProbeSec, tc.want)
			}
			enc, err := json.Marshal(b.Heartbeat)
			if err != nil {
				t.Fatal(err)
			}
			// 0 stays off the wire, so older receivers see the bytes they
			// saw before.
			if has := strings.Contains(string(enc), "recovery_probe_sec"); has != (tc.want != 0) {
				t.Fatalf("encoded heartbeat %s", enc)
			}
		})
	}
	if protocol.DefaultRecoveryProbeInterval != 60*time.Second {
		t.Fatalf("DefaultRecoveryProbeInterval = %v, want the documented 60s (ADR 0002)", protocol.DefaultRecoveryProbeInterval)
	}
}

func TestDecodeBatchRejects(t *testing.T) {
	tests := []struct {
		name        string
		old, new    string // replace old with new in validBatch
		field       string // expected ValidationError.Field ("-" = don't check)
		unsupported bool
	}{
		{"unknown severity", `"severity": "warn"`, `"severity": "fatal"`, "severity", false},
		{"empty severity", `"severity": "warn"`, `"severity": ""`, "severity", false},
		{"empty stable_key", `"stable_key": "github:HomeWarden#pr-4"`, `"stable_key": ""`, "snapshots[0].issues[0].stable_key", false},
		{"missing version", `"version": 1,`, ``, "version", false},
		{"version 2", `"version": 1,`, `"version": 2,`, "version", true},
		{"version negative", `"version": 1,`, `"version": -1,`, "version", false},
		{"missing hostname", `"hostname": "home-server",`, ``, "heartbeat.hostname", false},
		{"missing agent_version", `"agent_version": "0.1.0",`, ``, "heartbeat.agent_version", false},
		{"interval zero", `"interval_sec": 60`, `"interval_sec": 0`, "heartbeat.interval_sec", false},
		{"interval too large", `"interval_sec": 60`, `"interval_sec": 86401`, "heartbeat.interval_sec", false},
		{"unknown active_endpoint", `"interval_sec": 60`, `"interval_sec": 60, "active_endpoint": "relay"`, "heartbeat.active_endpoint", false},
		{"active_endpoint wrong case", `"interval_sec": 60`, `"interval_sec": 60, "active_endpoint": "Primary"`, "heartbeat.active_endpoint", false},
		{"active_endpoint not a string", `"interval_sec": 60`, `"interval_sec": 60, "active_endpoint": 1`, "", false},
		{"failover_reason without fallback", `"interval_sec": 60`, `"interval_sec": 60, "failover_reason": "upgrade_required"`, "heartbeat.failover_reason", false},
		{"failover_reason on primary", `"interval_sec": 60`, `"interval_sec": 60, "active_endpoint": "primary", "failover_reason": "upgrade_required"`, "heartbeat.failover_reason", false},
		{"failover_reason bad charset", `"interval_sec": 60`, `"interval_sec": 60, "active_endpoint": "fallback", "failover_reason": "Upgrade-Required"`, "heartbeat.failover_reason", false},
		{"failover_reason too long", `"interval_sec": 60`, `"interval_sec": 60, "active_endpoint": "fallback", "failover_reason": "` + strings.Repeat("x", protocol.MaxUpdateCodeLen+1) + `"`, "heartbeat.failover_reason", false},
		{"failover_reason not a string", `"interval_sec": 60`, `"interval_sec": 60, "active_endpoint": "fallback", "failover_reason": 1`, "", false},
		{"recovery_probe_sec negative", `"interval_sec": 60`, `"interval_sec": 60, "recovery_probe_sec": -1`, "heartbeat.recovery_probe_sec", false},
		{"recovery_probe_sec too large", `"interval_sec": 60`, `"interval_sec": 60, "recovery_probe_sec": 86401`, "heartbeat.recovery_probe_sec", false},
		{"recovery_probe_sec not a number", `"interval_sec": 60`, `"interval_sec": 60, "recovery_probe_sec": "60"`, "", false},
		{"missing sent_at", `"sent_at": "2026-12-11T14:00:00Z",`, ``, "sent_at", false},
		{"duplicate stable_key", `"issues": [
        {`, `"issues": [
        {"stable_key": "github:HomeWarden#pr-4", "severity": "info", "title": "dup"},
        {`, "snapshots[0].issues[1].stable_key", false},
		{"duplicate source_id", `"source_id": "src_disk"`, `"source_id": "src_github"`, "snapshots[1].source_id", false},
		{"issues null", `"issues": []`, `"issues": null`, "snapshots[1].issues", false},
		{"issues missing", `, "issues": []`, ``, "snapshots[1].issues", false},
		{"javascript url", `"url": "https://github.com/example/HomeWarden/pull/4"`, `"url": "javascript:alert(1)"`, "snapshots[0].issues[0].url", false},
		{"data url", `"url": "https://github.com/example/HomeWarden/pull/4"`, `"url": "data:text/html,x"`, "snapshots[0].issues[0].url", false},
		{"relative url", `"url": "https://github.com/example/HomeWarden/pull/4"`, `"url": "/pull/4"`, "snapshots[0].issues[0].url", false},
		{"title too long", `"title": "HomeWarden #4: bump vite"`, `"title": "` + strings.Repeat("x", protocol.MaxTitleLen+1) + `"`, "snapshots[0].issues[0].title", false},
		{"blank title", `"title": "HomeWarden #4: bump vite"`, `"title": "   "`, "snapshots[0].issues[0].title", false},
		{"title control char", `"title": "HomeWarden #4: bump vite"`, `"title": "a\nb"`, "snapshots[0].issues[0].title", false},
		{"uppercase route tag", `"route_tags": ["ops"]`, `"route_tags": ["Ops"]`, "snapshots[0].issues[0].route_tags[0]", false},
		{"duplicate route tag", `"route_tags": ["ops"]`, `"route_tags": ["ops", "ops"]`, "snapshots[0].issues[0].route_tags[1]", false},
		{"empty route tag", `"route_tags": ["ops"]`, `"route_tags": [""]`, "snapshots[0].issues[0].route_tags[0]", false},
		{"source_id with colon", `"source_id": "src_disk"`, `"source_id": "src:disk"`, "snapshots[1].source_id", false},
		{"bad metric name", `"metric_name": "cpu_usage_percent"`, `"metric_name": "CPU usage"`, "metrics[0].metric_name", false},
		{"metric name starts with digit", `"metric_name": "cpu_usage_percent"`, `"metric_name": "1cpu"`, "metrics[0].metric_name", false},
		{"metric missing time", `"time": "2026-12-11T13:59:59Z", `, ``, "metrics[0].time", false},
		{"trailing garbage", `}
  ]
}`, `}
  ]
} {"x": 1}`, "", false},
		{"malformed json", `"version": 1,`, `"version": 1,,`, "", false},
		{"wrong type", `"interval_sec": 60`, `"interval_sec": "60"`, "", false},
		{"unparsable sent_at", `"sent_at": "2026-12-11T14:00:00Z"`, `"sent_at": "yesterday"`, "", false},
		{"sent_at month 13", `"sent_at": "2026-12-11T14:00:00Z"`, `"sent_at": "2026-13-11T14:00:00Z"`, "", false},
		{"unparsable observed_at", `"observed_at": "2026-12-11T13:59:58Z"`, `"observed_at": "13:59"`, "", false},
		{"truncated body", `"metrics": [`, `"metrics": [{"time"`, "-", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := strings.Replace(validBatch, tt.old, tt.new, 1)
			if in == validBatch {
				t.Fatalf("test fixture: %q not found", tt.old)
			}
			b, err := protocol.DecodeBatch(strings.NewReader(in))
			if err == nil {
				t.Fatal("expected an error")
			}
			if !reflect.DeepEqual(b, protocol.Batch{}) {
				t.Errorf("want zero Batch on error, got %+v", b)
			}
			if !errors.Is(err, protocol.ErrInvalid) {
				t.Errorf("errors.Is(err, ErrInvalid) = false for %v", err)
			}
			if got := errors.Is(err, protocol.ErrUnsupportedVersion); got != tt.unsupported {
				t.Errorf("errors.Is(err, ErrUnsupportedVersion) = %v, want %v (%v)", got, tt.unsupported, err)
			}
			var ve *protocol.ValidationError
			if !errors.As(err, &ve) {
				t.Fatalf("want *ValidationError, got %T: %v", err, err)
			}
			if tt.field != "-" && ve.Field != tt.field {
				t.Errorf("field = %q, want %q (%v)", ve.Field, tt.field, err)
			}
		})
	}
}

func TestErrorMessageFormat(t *testing.T) {
	in := strings.Replace(validBatch, `"stable_key": "github:HomeWarden#pr-4"`, `"stable_key": ""`, 1)
	_, err := protocol.DecodeBatch(strings.NewReader(in))
	const want = "protocol: snapshots[0].issues[0].stable_key: must not be empty"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
	if !errors.Is(protocol.ErrUnsupportedVersion, protocol.ErrInvalid) {
		t.Fatal("ErrUnsupportedVersion must match ErrInvalid")
	}
}

// TestDecodeBatchWithRange pins the version classes of the 426 cutoff (ADR
// 0002 §3): older than the receiver's oldest is ErrUpgradeRequired (which
// still matches ErrUnsupportedVersion and ErrInvalid for older callers),
// newer than its newest is ErrUnsupportedVersion only, and a version below 1
// is plain invalid input whatever the range.
func TestDecodeBatchWithRange(t *testing.T) {
	withVersion := func(v string) string {
		if !strings.Contains(validBatch, `"version": 1,`) {
			t.Fatal("test fixture: version not found")
		}
		return strings.Replace(validBatch, `"version": 1,`, `"version": `+v+`,`, 1)
	}
	tests := []struct {
		name               string
		version            string
		min, max           int
		ok, upgrade, unsup bool
	}{
		{"in range", "1", 1, 1, true, false, false},
		{"in a wider range", "2", 1, 3, true, false, false},
		{"older than min", "1", 2, 2, false, true, true},
		{"older than min above max (test seam)", "1", 2, 1, false, true, true},
		{"newer than max", "3", 1, 2, false, false, true},
		{"zero is missing, not old", "0", 2, 2, false, false, false},
		{"negative is invalid, not old", "-1", 2, 2, false, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, err := protocol.DecodeBatchWithRange(strings.NewReader(withVersion(tt.version)), tt.min, tt.max)
			if tt.ok {
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				if b.Version == 0 {
					t.Fatal("zero batch")
				}
				return
			}
			if err == nil {
				t.Fatal("expected an error")
			}
			if !errors.Is(err, protocol.ErrInvalid) {
				t.Errorf("errors.Is(err, ErrInvalid) = false for %v", err)
			}
			if got := errors.Is(err, protocol.ErrUpgradeRequired); got != tt.upgrade {
				t.Errorf("errors.Is(err, ErrUpgradeRequired) = %v, want %v (%v)", got, tt.upgrade, err)
			}
			if got := errors.Is(err, protocol.ErrUnsupportedVersion); got != tt.unsup {
				t.Errorf("errors.Is(err, ErrUnsupportedVersion) = %v, want %v (%v)", got, tt.unsup, err)
			}
			var ve *protocol.ValidationError
			if !errors.As(err, &ve) || ve.Field != "version" {
				t.Errorf("want *ValidationError on field version, got %T %v", err, err)
			}
			v, min, ok := protocol.RefusedVersion(err)
			if ok != tt.upgrade {
				t.Fatalf("RefusedVersion ok = %v, want %v", ok, tt.upgrade)
			}
			if ok && (strconv.Itoa(v) != tt.version || min != tt.min) {
				t.Errorf("RefusedVersion = %d, %d, want %s, %d", v, min, tt.version, tt.min)
			}
		})
	}
	if _, _, ok := protocol.RefusedVersion(protocol.ErrUpgradeRequired); ok {
		t.Error("RefusedVersion(ErrUpgradeRequired) ok, want false: the sentinel names no version")
	}
	// DecodeBatch is the package's own range.
	if _, err := protocol.DecodeBatch(strings.NewReader(withVersion(strconv.Itoa(protocol.MinSupportedVersion)))); err != nil {
		t.Fatalf("DecodeBatch(MinSupportedVersion): %v", err)
	}
	if _, err := protocol.DecodeBatch(strings.NewReader(withVersion(strconv.Itoa(protocol.Version + 1)))); !errors.Is(err, protocol.ErrUnsupportedVersion) || errors.Is(err, protocol.ErrUpgradeRequired) {
		t.Fatalf("DecodeBatch(Version+1) = %v, want ErrUnsupportedVersion only", err)
	}
	if !errors.Is(protocol.ErrUpgradeRequired, protocol.ErrInvalid) || !errors.Is(protocol.ErrUpgradeRequired, protocol.ErrUnsupportedVersion) {
		t.Fatal("ErrUpgradeRequired must match ErrInvalid and ErrUnsupportedVersion")
	}
	if errors.Is(protocol.ErrUnsupportedVersion, protocol.ErrUpgradeRequired) {
		t.Fatal("ErrUnsupportedVersion must not match ErrUpgradeRequired")
	}
}

func baseBatch() protocol.Batch {
	b, err := protocol.DecodeBatch(strings.NewReader(validBatch))
	if err != nil {
		panic(err)
	}
	return b
}

func TestBatchValidateLimitsAndGoOnlyCases(t *testing.T) {
	many := func(n int) []protocol.Observation {
		out := make([]protocol.Observation, n)
		for i := range out {
			out[i] = protocol.Observation{StableKey: protocol.StableKey(strings.Repeat("k", 1+i%200) + string(rune('a'+i/200))), Severity: protocol.SeverityInfo, Title: "t"}
		}
		return out
	}
	tests := []struct {
		name   string
		mutate func(b *protocol.Batch)
		field  string
	}{
		{"metric +Inf", func(b *protocol.Batch) { b.Metrics[0].Value = math.Inf(1) }, "metrics[0].value"},
		{"metric NaN", func(b *protocol.Batch) { b.Metrics[0].Value = math.NaN() }, "metrics[0].value"},
		{"nil issues slice", func(b *protocol.Batch) { b.Snapshots[1].Issues = nil }, "snapshots[1].issues"},
		{"too many observations", func(b *protocol.Batch) { b.Snapshots[1].Issues = many(protocol.MaxObservationsPerSnapshot + 1) }, "snapshots[1].issues"},
		{"too many snapshots", func(b *protocol.Batch) {
			b.Snapshots = make([]protocol.Snapshot, protocol.MaxSnapshotsPerBatch+1)
		}, "snapshots"},
		{"too many metrics", func(b *protocol.Batch) {
			b.Metrics = make([]protocol.MetricSample, protocol.MaxMetricsPerBatch+1)
		}, "metrics"},
		{"too many route tags", func(b *protocol.Batch) {
			b.Snapshots[0].Issues[0].RouteTags = []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"}
		}, "snapshots[0].issues[0].route_tags"},
		{"route tag too long", func(b *protocol.Batch) {
			b.Snapshots[0].Issues[0].RouteTags = []string{strings.Repeat("a", protocol.MaxRouteTagLen+1)}
		}, "snapshots[0].issues[0].route_tags[0]"},
		{"detail too long", func(b *protocol.Batch) {
			b.Snapshots[0].Issues[0].Detail = strings.Repeat("ä", protocol.MaxDetailLen+1)
		}, "snapshots[0].issues[0].detail"},
		{"invalid utf8 stable key", func(b *protocol.Batch) { b.Snapshots[0].Issues[0].StableKey = "a\xffb" }, "snapshots[0].issues[0].stable_key"},
		{"stable key too long", func(b *protocol.Batch) {
			b.Snapshots[0].Issues[0].StableKey = protocol.StableKey(strings.Repeat("k", protocol.MaxStableKeyLen+1))
		}, "snapshots[0].issues[0].stable_key"},
		{"missing observed_at", func(b *protocol.Batch) { b.Snapshots[0].ObservedAt = time.Time{} }, "snapshots[0].observed_at"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := baseBatch()
			tt.mutate(&b)
			err := b.Validate()
			var ve *protocol.ValidationError
			if !errors.As(err, &ve) {
				t.Fatalf("want *ValidationError, got %v", err)
			}
			if ve.Field != tt.field {
				t.Errorf("field = %q, want %q (%v)", ve.Field, tt.field, err)
			}
		})
	}

	// Exactly at the limits is fine; multi-byte runes count as one.
	b := baseBatch()
	b.Snapshots[1].Issues = many(protocol.MaxObservationsPerSnapshot)
	b.Snapshots[0].Issues[0].Title = strings.Repeat("ü", protocol.MaxTitleLen)
	b.Snapshots[0].Issues[0].Detail = strings.Repeat("ä", protocol.MaxDetailLen)
	if err := b.Validate(); err != nil {
		t.Fatalf("batch at limits rejected: %v", err)
	}
}

func TestIssueKeyRoundTrip(t *testing.T) {
	tests := []protocol.IssueKey{
		{Project: "proj_01", Source: "src_github", StableKey: "github:HomeWarden#pr-4"},
		{Project: "p", Source: "s", StableKey: "a:b:c::"},
		{Project: "proj.a/b-c", Source: "src_1", StableKey: "plain"},
	}
	for _, k := range tests {
		s := k.String()
		got, err := protocol.ParseIssueKey(s)
		if err != nil {
			t.Fatalf("ParseIssueKey(%q): %v", s, err)
		}
		if got != k {
			t.Errorf("ParseIssueKey(%q) = %+v, want %+v", s, got, k)
		}
	}
	if got := (protocol.IssueKey{Project: "proj_01", Source: "src_github", StableKey: "github:HomeWarden#pr-4"}).String(); got != "proj_01:src_github:github:HomeWarden#pr-4" {
		t.Errorf("String() = %q", got)
	}
	for _, bad := range []string{"", "p:s", "p::k", ":s:k", "p:s:", "p q:s:k"} {
		if _, err := protocol.ParseIssueKey(bad); !errors.Is(err, protocol.ErrInvalid) {
			t.Errorf("ParseIssueKey(%q) error = %v, want ErrInvalid", bad, err)
		}
	}
}

func TestSeverity(t *testing.T) {
	if !(protocol.SeverityInfo.Rank() < protocol.SeverityWarn.Rank() && protocol.SeverityWarn.Rank() < protocol.SeverityCritical.Rank()) {
		t.Fatal("rank order must be info < warn < critical")
	}
	for _, s := range []protocol.Severity{"", "Critical", "error"} {
		if s.Valid() || s.Rank() != 0 {
			t.Errorf("%q must be invalid with rank 0", s)
		}
	}
	var st protocol.Status
	if err := json.Unmarshal([]byte(`"closed"`), &st); !errors.Is(err, protocol.ErrInvalid) {
		t.Errorf("Status unmarshal of unknown value: %v", err)
	}
	if err := json.Unmarshal([]byte(`"resolved"`), &st); err != nil || st != protocol.StatusResolved {
		t.Errorf("Status unmarshal: %v, %q", err, st)
	}
}

func openIssue() protocol.Issue {
	return protocol.Issue{
		ID:          "proj_01:src_github:github:HomeWarden#pr-4",
		ProjectID:   "proj_01",
		SourceID:    "src_github",
		StableKey:   "github:HomeWarden#pr-4",
		Severity:    protocol.SeverityWarn,
		Title:       "HomeWarden #4: bump vite",
		Status:      protocol.StatusOpen,
		FirstSeenAt: ts("2026-12-11T10:00:00Z"),
		LastSeenAt:  ts("2026-12-11T14:00:00Z"),
	}
}

func TestIssueJSONGolden(t *testing.T) {
	is := openIssue()
	got, err := json.Marshal(is)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"id":"proj_01:src_github:github:HomeWarden#pr-4","project_id":"proj_01","source_id":"src_github","stable_key":"github:HomeWarden#pr-4","severity":"warn","title":"HomeWarden #4: bump vite","detail":"","url":"","route_tags":[],"status":"open","first_seen_at":"2026-12-11T10:00:00Z","last_seen_at":"2026-12-11T14:00:00Z","resolved_at":null}`
	if string(got) != want {
		t.Fatalf("Issue JSON\n got: %s\nwant: %s", got, want)
	}

	var back protocol.Issue
	if err := json.Unmarshal(got, &back); err != nil {
		t.Fatal(err)
	}
	if err := back.Validate(); err != nil {
		t.Fatalf("decoded issue invalid: %v", err)
	}

	// Pointer receiver path marshals the same way.
	if p, _ := json.Marshal(&is); string(p) != want {
		t.Fatalf("pointer marshal differs: %s", p)
	}
}

func TestIssueValidate(t *testing.T) {
	resolvedAt := ts("2026-12-11T15:00:00Z")
	tests := []struct {
		name   string
		mutate func(*protocol.Issue)
		field  string // "" = valid
	}{
		{"valid open", func(*protocol.Issue) {}, ""},
		{"valid resolved", func(i *protocol.Issue) { i.Status = protocol.StatusResolved; i.ResolvedAt = &resolvedAt }, ""},
		{"id mismatch", func(i *protocol.Issue) { i.ID = "proj_01:src_x:github:HomeWarden#pr-4" }, "id"},
		{"resolved without resolved_at", func(i *protocol.Issue) { i.Status = protocol.StatusResolved }, "resolved_at"},
		{"open with resolved_at", func(i *protocol.Issue) { i.ResolvedAt = &resolvedAt }, "resolved_at"},
		{"unknown status", func(i *protocol.Issue) { i.Status = "closed" }, "status"},
		{"bad url", func(i *protocol.Issue) { i.URL = "javascript:alert(1)" }, "url"},
		{"last before first", func(i *protocol.Issue) { i.LastSeenAt = ts("2026-12-11T09:00:00Z") }, "last_seen_at"},
		{"project with colon", func(i *protocol.Issue) { i.ProjectID = "a:b" }, "project_id"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			is := openIssue()
			tt.mutate(&is)
			err := is.Validate()
			if tt.field == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			var ve *protocol.ValidationError
			if !errors.As(err, &ve) || ve.Field != tt.field {
				t.Fatalf("error = %v, want field %q", err, tt.field)
			}
		})
	}
}

func TestDecodeBatchSizeLimit(t *testing.T) {
	// Leading whitespace pads the input without changing its meaning.
	pad := func(total int) string {
		return strings.Repeat(" ", total-len(validBatch)) + validBatch
	}

	if _, err := protocol.DecodeBatch(strings.NewReader(pad(protocol.MaxBatchBytes))); err != nil {
		t.Fatalf("batch of exactly MaxBatchBytes rejected: %v", err)
	}

	b, err := protocol.DecodeBatch(strings.NewReader(pad(protocol.MaxBatchBytes + 1)))
	if !errors.Is(err, protocol.ErrBatchTooLarge) || !errors.Is(err, protocol.ErrInvalid) {
		t.Fatalf("oversized batch: err = %v, want ErrBatchTooLarge matching ErrInvalid", err)
	}
	if !reflect.DeepEqual(b, protocol.Batch{}) {
		t.Fatalf("want zero Batch on error, got %+v", b)
	}

	// Oversized trailing data is also reported as too large.
	_, err = protocol.DecodeBatch(strings.NewReader(validBatch + strings.Repeat(" ", protocol.MaxBatchBytes)))
	if !errors.Is(err, protocol.ErrBatchTooLarge) {
		t.Fatalf("oversized trailing data: err = %v, want ErrBatchTooLarge", err)
	}
}

func TestDecodeBatchReadErrorIsNotInvalid(t *testing.T) {
	connErr := errors.New("connection reset")
	_, err := protocol.DecodeBatch(iotest.ErrReader(connErr))
	if !errors.Is(err, connErr) {
		t.Fatalf("err = %v, want the read error wrapped", err)
	}
	if errors.Is(err, protocol.ErrInvalid) {
		t.Fatalf("a read failure must not match ErrInvalid: %v", err)
	}

	// A body truncated without a reader error is the sender's fault.
	if _, err := protocol.DecodeBatch(strings.NewReader(validBatch[:40])); !errors.Is(err, protocol.ErrInvalid) {
		t.Fatalf("truncated body: err = %v, want ErrInvalid", err)
	}

	// The reader's error wins even when the decoder reports it as a syntax
	// problem, e.g. http.MaxBytesReader cutting the body.
	limited := http.MaxBytesReader(nil, io.NopCloser(strings.NewReader(validBatch)), 100)
	_, err = protocol.DecodeBatch(limited)
	var mbe *http.MaxBytesError
	if !errors.As(err, &mbe) || errors.Is(err, protocol.ErrInvalid) {
		t.Fatalf("MaxBytesReader: err = %v, want *http.MaxBytesError not matching ErrInvalid", err)
	}

	// A read failure after valid bytes is still a read failure.
	half := io.MultiReader(strings.NewReader(validBatch[:40]), iotest.ErrReader(connErr))
	if _, err := protocol.DecodeBatch(half); !errors.Is(err, connErr) || errors.Is(err, protocol.ErrInvalid) {
		t.Fatalf("mid-body read failure: err = %v", err)
	}
}

// TestWorstCaseSnapshotFitsBatchLimit guards the limit arithmetic: a snapshot
// at every limit must fit into one batch, or an agent could never send it.
// encoding/json escapes '<' and '&' as < / & (6 bytes per rune).
// No JSON encoder needs more than 12 bytes per rune (a surrogate pair escape),
// so the Go encoding must fit twice into MaxBatchBytes.
func TestWorstCaseSnapshotFitsBatchLimit(t *testing.T) {
	obs := make([]protocol.Observation, protocol.MaxObservationsPerSnapshot)
	for i := range obs {
		key := fmt.Sprintf("%06d", i) + strings.Repeat("<", protocol.MaxStableKeyLen-6)
		tags := make([]string, protocol.MaxRouteTags)
		for j := range tags {
			tags[j] = fmt.Sprintf("%d", j) + strings.Repeat("t", protocol.MaxRouteTagLen-1)
		}
		obs[i] = protocol.Observation{
			StableKey: protocol.StableKey(key),
			Severity:  protocol.SeverityCritical,
			Title:     strings.Repeat("<", protocol.MaxTitleLen),
			Detail:    strings.Repeat("<", protocol.MaxDetailLen),
			URL:       "https://h/?" + strings.Repeat("&", protocol.MaxURLLen-len("https://h/?")),
			RouteTags: tags,
		}
	}
	long := strings.Repeat("x", protocol.MaxHeartbeatFieldLen)
	b := protocol.Batch{
		Version: protocol.Version,
		SentAt:  ts("2026-12-11T14:00:00Z"),
		Heartbeat: protocol.Heartbeat{
			AgentVersion: long, Hostname: long, OS: long, Arch: long, IntervalSec: protocol.MaxIntervalSec,
		},
		Snapshots: []protocol.Snapshot{{
			SourceID:   protocol.SourceID(strings.Repeat("s", protocol.MaxIDLen)),
			ObservedAt: ts("2026-12-11T14:00:00Z"),
			Issues:     obs,
		}},
	}
	if err := b.Validate(); err != nil {
		t.Fatalf("worst-case batch must be valid: %v", err)
	}
	enc, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if 2*len(enc) > protocol.MaxBatchBytes {
		t.Fatalf("worst-case snapshot encodes to %d bytes; 2x (%d) exceeds MaxBatchBytes %d", len(enc), 2*len(enc), protocol.MaxBatchBytes)
	}
	if _, err := protocol.DecodeBatch(bytes.NewReader(enc)); err != nil {
		t.Fatalf("worst-case batch does not decode: %v", err)
	}
}
