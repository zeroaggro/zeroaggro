package store

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

func TestInsertMetricsDropsOutOfWindowSamples(t *testing.T) {
	s := newStore(t)
	now := time.Date(2026, 12, 11, 14, 0, 0, 0, time.UTC)
	retention := 48 * time.Hour
	sample := func(at time.Time, v float64) protocol.MetricSample {
		return protocol.MetricSample{Time: at, SourceID: "a", MetricName: "cpu_usage_percent", Value: v}
	}
	res, err := s.InsertMetrics(ctx, []protocol.MetricSample{
		sample(now.Add(-retention), 1),                  // oldest kept
		sample(now.Add(-retention-time.Microsecond), 2), // too old
		sample(now, 3), // now
		sample(now.Add(protocol.MaxClockSkew), 4),                  // newest kept
		sample(now.Add(protocol.MaxClockSkew+time.Microsecond), 5), // too new
		sample(now.Add(365*24*time.Hour), 6),                       // far future
	}, now, retention)
	if err != nil {
		t.Fatal(err)
	}
	if res.Accepted != 3 || res.Dropped != 3 {
		t.Fatalf("result: %+v", res)
	}
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM metrics`).Scan(&n)
	if n != 3 {
		t.Fatalf("stored %d samples, want 3", n)
	}
	latest, _ := s.LatestMetrics(ctx, nil)
	if len(latest) != 1 || latest[0].Value != 4 {
		t.Fatalf("latest: %+v", latest)
	}
	// An invalid sample fails the call and stores nothing.
	if _, err := s.InsertMetrics(ctx, []protocol.MetricSample{sample(now, 7), {Time: now, SourceID: "a"}}, now, retention); err == nil {
		t.Fatal("invalid sample accepted")
	}
	s.db.QueryRow(`SELECT COUNT(*) FROM metrics`).Scan(&n)
	if n != 3 {
		t.Fatalf("failed call stored samples: %d", n)
	}
}

// fixedClock is a clock that stays at now.
func fixedClock(now time.Time) func() time.Time { return func() time.Time { return now } }

func TestPruneDeletesFutureDatedMetrics(t *testing.T) {
	s := newStore(t)
	now := time.Date(2026, 12, 11, 14, 0, 0, 0, time.UTC)
	edge := protocol.PruneFutureBound(now)
	// Written under an earlier, wrong relay clock (or before this check).
	for i, at := range []time.Time{now.Add(-time.Hour), now.Add(protocol.MaxClockSkew), edge, edge.Add(time.Microsecond), now.Add(30 * 24 * time.Hour)} {
		if _, err := s.db.Exec(`INSERT INTO metrics VALUES (?, 'a', 'm', ?, ?)`, string(project), at.UnixMicro(), i); err != nil {
			t.Fatal(err)
		}
	}
	res, err := s.Prune(ctx, fixedClock(now), now.Add(-7*24*time.Hour), now.Add(-48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if res.Metrics != 2 {
		t.Fatalf("pruned %d, want 2", res.Metrics)
	}
	latest, _ := s.LatestMetrics(ctx, nil)
	if len(latest) != 1 || latest[0].Value != 2 {
		t.Fatalf("latest after prune: %+v", latest)
	}
}

// Prune reads its clock for every batch: a sample ingest accepts between two
// batches, at a later now than Prune's start, is kept (#123 review P1-1).
// With the clock read only once, the second batch would delete it.
func TestPruneFutureBoundFollowsTheClock(t *testing.T) {
	s := newStore(t)
	start := time.Date(2026, 12, 11, 14, 0, 0, 0, time.UTC)
	later := start.Add(10 * time.Minute)
	current := later.Add(protocol.MaxClockSkew) // beyond PruneFutureBound(start)
	metricsBefore := start.Add(-48 * time.Hour)

	// pruneBatch+1 expired rows, so Prune needs a second batch.
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := range pruneBatch + 1 {
		at := metricsBefore.Add(-time.Duration(i+1) * time.Second)
		if _, err := tx.Exec(`INSERT INTO metrics VALUES (?, 'a', 'm', ?, 0)`, string(project), at.UnixMicro()); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	calls := 0
	clock := func() time.Time {
		calls++
		if calls == 1 {
			return start
		}
		if calls == 2 { // ingest ran between the batches, at a later now
			if _, err := s.db.Exec(`INSERT INTO metrics VALUES (?, 'a', 'm', ?, 1)`, string(project), current.UnixMicro()); err != nil {
				t.Fatal(err)
			}
		}
		return later
	}
	res, err := s.Prune(ctx, clock, start.Add(-7*24*time.Hour), metricsBefore)
	if err != nil || res.Metrics != pruneBatch+1 || calls < 2 {
		t.Fatalf("prune: %+v, %v (clock read %d times), want %d metrics pruned over 2+ reads", res, err, calls, pruneBatch+1)
	}
	latest, _ := s.LatestMetrics(ctx, nil)
	if len(latest) != 1 || latest[0].Value != 1 || !latest[0].Time.Equal(current) {
		t.Fatalf("the sample ingested mid-prune was not kept: %+v", latest)
	}
}

func TestLatestMetricsSkipScan(t *testing.T) {
	s := newStore(t)
	base := time.Date(2026, 12, 11, 13, 0, 0, 0, time.UTC)
	var samples []protocol.MetricSample
	for _, src := range []protocol.SourceID{"a", "b", "c"} {
		for _, name := range []string{"m1", "m2"} {
			for i := range 5 {
				samples = append(samples, protocol.MetricSample{Time: base.Add(time.Duration(i) * time.Minute), SourceID: src, MetricName: name, Value: float64(i)})
			}
		}
	}
	insertMetrics(t, s, samples)
	// Another project's samples are never seen.
	if _, err := s.db.Exec(`INSERT INTO metrics VALUES ('other', 'a', 'm0', ?, 99)`, base.Add(time.Hour).UnixMicro()); err != nil {
		t.Fatal(err)
	}
	all, err := s.LatestMetrics(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range all {
		if m.Value != 4 || !m.Time.Equal(base.Add(4*time.Minute)) {
			t.Fatalf("not the newest sample: %+v", m)
		}
		got = append(got, string(m.SourceID)+"/"+m.MetricName)
	}
	if !slices.Equal(got, []string{"a/m1", "a/m2", "b/m1", "b/m2", "c/m1", "c/m2"}) {
		t.Fatalf("pairs: %v", got)
	}
	if some, _ := s.LatestMetrics(ctx, []protocol.SourceID{"c", "a"}); len(some) != 4 || some[0].SourceID != "a" || some[3].SourceID != "c" {
		t.Fatalf("filtered: %+v", some)
	}
	if none, _ := s.LatestMetrics(ctx, []protocol.SourceID{}); none == nil || len(none) != 0 {
		t.Fatalf("empty filter: %+v", none)
	}
}

// LatestMetrics must seek the primary key, never scan the metrics table.
func TestLatestMetricsQueryPlan(t *testing.T) {
	s := newStore(t)
	for _, filter := range []string{"", " AND source_id IN (?)"} {
		args := []any{string(project)}
		if filter != "" {
			args = append(args, "a")
		}
		rows, err := s.db.Query(`EXPLAIN QUERY PLAN `+latestMetricsQuery(filter), args...)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		rows.Close()
		joined := strings.Join(plan, "\n")
		for _, line := range plan {
			if strings.HasPrefix(line, "SCAN") && strings.Contains(line, "metrics") {
				t.Fatalf("plan scans metrics (%q):\n%s", line, joined)
			}
		}
		// Every seek that finds the next pair is exact: no range on
		// source_id alone walks a whole source's samples.
		for _, want := range []string{
			"(project_id=? AND source_id=? AND metric_name>?)",
			"(project_id=? AND source_id>?)",
			"(project_id=? AND source_id=? AND metric_name=?)",
		} {
			if !strings.Contains(joined, want) {
				t.Fatalf("plan lacks seek %s:\n%s", want, joined)
			}
		}
	}
}
