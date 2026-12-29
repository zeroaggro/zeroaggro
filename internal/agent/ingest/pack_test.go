package ingest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

var (
	t0 = time.Date(2026, 12, 11, 14, 0, 0, 0, time.UTC)
	hb = protocol.Heartbeat{AgentVersion: "test", Hostname: "box", OS: "linux", Arch: "amd64", IntervalSec: 60}
)

func snap(i, obs int, detail string) protocol.Snapshot {
	s := protocol.Snapshot{SourceID: protocol.SourceID(fmt.Sprintf("box/s%d", i)), ObservedAt: t0, Issues: []protocol.Observation{}}
	for k := range obs {
		s.Issues = append(s.Issues, protocol.Observation{
			StableKey: protocol.StableKey(fmt.Sprintf("k%d", k)), Severity: protocol.SeverityWarn, Title: "t", Detail: detail,
		})
	}
	return s
}

func snaps(n int) []protocol.Snapshot {
	out := make([]protocol.Snapshot, n)
	for i := range out {
		out[i] = snap(i, 1, "")
	}
	return out
}

func metrics(n int) []protocol.MetricSample {
	out := make([]protocol.MetricSample, n)
	for i := range out {
		out[i] = protocol.MetricSample{Time: t0.Add(time.Duration(i) * time.Second), SourceID: "box/cpu", MetricName: "cpu_usage_percent", Value: float64(i)}
	}
	return out
}

// roundTrip encodes every batch, decodes it with the receivers' decoder and
// checks the shared invariants; it returns per-batch snapshot and metric
// counts and the total of both.
func roundTrip(t *testing.T, batches []protocol.Batch, maxBytes int) (counts []string, nSnaps, nMetrics int) {
	t.Helper()
	want := hb
	want.ActiveEndpoint, want.FailoverReason = longestStamp.endpoint, longestStamp.reason
	for i, b := range batches {
		if !reflect.DeepEqual(b.Heartbeat, hb) {
			t.Errorf("batch %d heartbeat = %+v, want the input unchanged", i, b.Heartbeat)
		}
		// The size limit holds for the bytes on the wire, which the Client
		// stamps with active_endpoint and failover_reason.
		b.Heartbeat.ActiveEndpoint, b.Heartbeat.FailoverReason = longestStamp.endpoint, longestStamp.reason
		enc, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		if len(enc) > maxBytes {
			t.Errorf("batch %d is %d bytes, over %d", i, len(enc), maxBytes)
		}
		if bytes.Contains(enc, []byte("project_id")) {
			t.Errorf("batch %d contains project_id", i)
		}
		dec, err := protocol.DecodeBatch(bytes.NewReader(enc))
		if err != nil {
			t.Fatalf("batch %d does not round-trip: %v", i, err)
		}
		if !reflect.DeepEqual(dec.Heartbeat, want) || !dec.SentAt.Equal(t0) || dec.Version != protocol.Version {
			t.Errorf("batch %d envelope = %+v", i, dec)
		}
		counts = append(counts, fmt.Sprintf("%d/%d", len(dec.Snapshots), len(dec.Metrics)))
		nSnaps += len(dec.Snapshots)
		nMetrics += len(dec.Metrics)
	}
	return counts, nSnaps, nMetrics
}

// A batch that fits only without the longest stamp (active_endpoint plus
// failover_reason) must not be produced: the Client adds the stamp before
// sending.
func TestPackReservesRoomForActiveEndpoint(t *testing.T) {
	for _, e := range []protocol.ActiveEndpoint{protocol.ActiveEndpointPrimary, protocol.ActiveEndpointFallback} {
		if len(e) > len(longestStamp.endpoint) {
			t.Fatalf("longestStamp endpoint %q is shorter than %q", longestStamp.endpoint, e)
		}
	}
	in := []protocol.Snapshot{snap(0, 1, "")}
	stamped := protocol.Batch{Version: protocol.Version, SentAt: t0, Heartbeat: hb, Snapshots: in}
	stamped.Heartbeat.ActiveEndpoint, stamped.Heartbeat.FailoverReason = longestStamp.endpoint, longestStamp.reason
	enc, err := json.Marshal(stamped)
	if err != nil {
		t.Fatal(err)
	}
	// packBatches' upper bound also counts the metrics wrapper and a comma
	// per element.
	exact := len(enc) + len(`,"metrics":[]`) + 1
	if got, err := packBatches(hb, t0, in, nil, exact); err != nil || len(got) != 1 {
		t.Fatalf("at the stamped size: %d batches, err %v", len(got), err)
	}
	if _, err := packBatches(hb, t0, in, nil, exact-1); err == nil {
		t.Fatal("packed a snapshot that only fits without the active_endpoint stamp")
	}
}

func TestPackEmpty(t *testing.T) {
	got, err := PackBatches(hb, t0, nil, nil)
	if err != nil || len(got) != 0 {
		t.Fatalf("got %d batches, err %v", len(got), err)
	}
}

func TestPackCountLimits(t *testing.T) {
	cases := []struct {
		name        string
		snaps, mets int
		want        string
	}{
		{"one snapshot", 1, 0, "[1/0]"},
		{"metrics only", 0, 3, "[0/3]"},
		{"64 snapshots fit", 64, 0, "[64/0]"},
		{"65 snapshots split", 65, 0, "[64/0 1/0]"},
		{"130 snapshots", 130, 2, "[64/0 64/0 2/2]"},
		{"5000 metrics fit", 0, 5000, "[0/5000]"},
		{"5001 metrics split", 0, 5001, "[0/5000 0/1]"},
		{"mixed", 64, 5001, "[64/5000 0/1]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := PackBatches(hb, t0, snaps(tc.snaps), metrics(tc.mets))
			if err != nil {
				t.Fatal(err)
			}
			counts, ns, nm := roundTrip(t, got, protocol.MaxBatchBytes)
			if fmt.Sprint(counts) != tc.want {
				t.Errorf("counts = %v, want %s", counts, tc.want)
			}
			if ns != tc.snaps || nm != tc.mets {
				t.Errorf("total = %d/%d, want %d/%d", ns, nm, tc.snaps, tc.mets)
			}
		})
	}
}

func TestPackSplitsByBytesWithoutSplittingSnapshots(t *testing.T) {
	const limit = 4000
	in := []protocol.Snapshot{
		snap(0, 3, strings.Repeat("a", 300)),
		snap(1, 3, strings.Repeat("b", 300)),
		snap(2, 3, strings.Repeat("c", 300)),
		snap(3, 1, ""),
	}
	got, err := packBatches(hb, t0, in, metrics(40), limit)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) < 2 {
		t.Fatalf("expected a byte split, got %d batch(es)", len(got))
	}
	_, ns, nm := roundTrip(t, got, limit)
	if ns != len(in) || nm != 40 {
		t.Fatalf("total = %d/%d", ns, nm)
	}
	// Every snapshot arrives whole and in order.
	wantIssues := map[protocol.SourceID]int{"box/s0": 3, "box/s1": 3, "box/s2": 3, "box/s3": 1}
	var order []string
	for _, b := range got {
		for _, s := range b.Snapshots {
			if len(s.Issues) != wantIssues[s.SourceID] {
				t.Errorf("snapshot %s has %d issues", s.SourceID, len(s.Issues))
			}
			order = append(order, string(s.SourceID))
		}
	}
	if fmt.Sprint(order) != "[box/s0 box/s1 box/s2 box/s3]" {
		t.Errorf("order = %v", order)
	}
}

func TestPackRealLimitWithLargeDetails(t *testing.T) {
	// 12 snapshots of 500 observations with 2000-rune, 3-byte-per-rune
	// details (~3 MiB each) exceed the real 32 MiB limit.
	if testing.Short() {
		t.Skip("allocates ~100 MiB")
	}
	detail := strings.Repeat("日", protocol.MaxDetailLen)
	in := make([]protocol.Snapshot, 12)
	for i := range in {
		in[i] = snap(i, protocol.MaxObservationsPerSnapshot, detail)
	}
	got, err := PackBatches(hb, t0, in, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) < 2 {
		t.Fatalf("expected a byte split, got %d", len(got))
	}
	if _, ns, _ := roundTrip(t, got, protocol.MaxBatchBytes); ns != len(in) {
		t.Fatalf("snapshots = %d", ns)
	}
}

func TestPackRejectsInvalidInput(t *testing.T) {
	over := snap(0, protocol.MaxObservationsPerSnapshot+1, "")
	nilIssues := protocol.Snapshot{SourceID: "box/x", ObservedAt: t0}
	badMetric := protocol.MetricSample{Time: t0, SourceID: "box/cpu", MetricName: "Bad"}
	cases := []struct {
		name  string
		hb    protocol.Heartbeat
		snaps []protocol.Snapshot
		mets  []protocol.MetricSample
		want  string
	}{
		{"over-cap snapshot", hb, []protocol.Snapshot{over}, nil, "snapshots[0]"},
		{"nil issues", hb, []protocol.Snapshot{nilIssues}, nil, "issues"},
		{"duplicate source", hb, []protocol.Snapshot{snap(1, 0, ""), snap(1, 0, "")}, nil, "share source_id"},
		{"bad metric", hb, nil, []protocol.MetricSample{badMetric}, "metrics[0]"},
		{"bad heartbeat", protocol.Heartbeat{}, snaps(1), nil, "heartbeat"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := PackBatches(tc.hb, t0, tc.snaps, tc.mets)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
	// A single snapshot that cannot fit the limit is an error, not a split.
	if _, err := packBatches(hb, t0, []protocol.Snapshot{snap(0, 3, strings.Repeat("z", 500))}, nil, 600); err == nil {
		t.Fatal("oversized snapshot accepted")
	}
}

func TestPackNormalizesSentAtToUTC(t *testing.T) {
	got, err := PackBatches(hb, t0.In(time.FixedZone("x", 3600)), snaps(1), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].SentAt.Location() != time.UTC {
		t.Errorf("sent_at location = %v", got[0].SentAt.Location())
	}
}

func TestTruncate(t *testing.T) {
	cases := []struct {
		in   string
		max  int
		want string
	}{
		{"hello", 10, "hello"},
		{"hello", 5, "hello"},
		{"hello", 4, "hel…"},
		{"hello", 1, "…"},
		{"hello", 0, ""},
		{"grüße welt", 5, "grüß…"},
		{"日本語テキスト", 3, "日本…"},
	}
	for _, tc := range cases {
		if got := Truncate(tc.in, tc.max); got != tc.want {
			t.Errorf("Truncate(%q, %d) = %q, want %q", tc.in, tc.max, got, tc.want)
		}
	}
	long := strings.Repeat("ä", protocol.MaxTitleLen+10)
	o := protocol.Observation{StableKey: "k", Severity: protocol.SeverityInfo, Title: Truncate(long, protocol.MaxTitleLen)}
	if err := o.Validate(); err != nil {
		t.Errorf("truncated title invalid: %v", err)
	}
}
