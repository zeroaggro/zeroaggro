package protocol_test

import (
	"slices"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

func TestFutureDatedBoundary(t *testing.T) {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		at   time.Time
		want bool
	}{
		{now.Add(-time.Hour), false},
		{now, false},
		{now.Add(protocol.MaxClockSkew), false},
		{now.Add(protocol.MaxClockSkew + time.Microsecond), true},
		{now.Add(365 * 24 * time.Hour), true},
		// The zone of either time does not matter.
		{now.Add(protocol.MaxClockSkew).In(time.FixedZone("x", 3600)), false},
	} {
		if got := protocol.FutureDated(tc.at, now); got != tc.want {
			t.Errorf("FutureDated(%v) = %v, want %v", tc.at, got, tc.want)
		}
	}
}

func TestDropFutureMetrics(t *testing.T) {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	sample := func(at time.Time, v float64) protocol.MetricSample {
		return protocol.MetricSample{Time: at, SourceID: "a", MetricName: "cpu_usage_percent", Value: v}
	}
	in := []protocol.MetricSample{
		sample(now.Add(protocol.MaxClockSkew+time.Microsecond), 1),
		sample(now, 2),
		sample(now.Add(protocol.MaxClockSkew), 3),
		sample(now.Add(time.Hour), 4),
		sample(now.Add(-time.Minute), 5),
	}
	orig := slices.Clone(in)
	kept, dropped := protocol.DropFutureMetrics(in, now)
	if dropped != 2 {
		t.Fatalf("dropped %d, want 2", dropped)
	}
	var vals []float64
	for _, m := range kept {
		vals = append(vals, m.Value)
	}
	if !slices.Equal(vals, []float64{2, 3, 5}) {
		t.Fatalf("kept %v", vals)
	}
	if !slices.Equal(in, orig) {
		t.Fatalf("input modified: %+v", in)
	}
	// Appending to kept must not write into the caller's backing array.
	_ = append(kept, sample(now, 9))
	if !slices.Equal(in, orig) {
		t.Fatalf("input modified by append: %+v", in)
	}

	// Nothing dropped: the input comes back as is.
	clean := in[1:3]
	kept, dropped = protocol.DropFutureMetrics(clean, now)
	if dropped != 0 || len(kept) != 2 || &kept[0] != &clean[0] {
		t.Fatalf("clean input: dropped %d, kept %+v", dropped, kept)
	}
	if kept, dropped := protocol.DropFutureMetrics(nil, now); kept != nil || dropped != 0 {
		t.Fatalf("nil input: %v %d", kept, dropped)
	}
}

func TestPruneFutureBoundIsLooserThanIngest(t *testing.T) {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	b := protocol.PruneFutureBound(now)
	if !b.Equal(now.Add(protocol.MaxClockSkew + protocol.PruneClockMargin)) {
		t.Fatalf("bound %v", b)
	}
	// Everything ingest accepts at now is kept by retention at now.
	if protocol.FutureDated(b, now) == false || protocol.FutureDated(now.Add(protocol.MaxClockSkew), now) {
		t.Fatal("retention bound must lie beyond the ingest bound")
	}
}
