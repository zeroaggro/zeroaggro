package store

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// MetricsInsertResult counts the samples InsertMetrics was given.
type MetricsInsertResult struct {
	// Accepted samples lie in the time window; duplicates of stored samples
	// count as accepted (they are ignored).
	Accepted int
	// Dropped samples were older than now - retention or future-dated
	// (protocol.FutureDated) and not stored.
	Dropped int
}

// InsertMetrics stores samples in the project, deduplicated on
// (source_id, metric_name, time) at microsecond precision; the time zone of
// a sample's time does not matter. Duplicates are ignored. Samples dated
// before now - retention or future-dated (protocol.FutureDated: more than
// protocol.MaxClockSkew after now) are dropped (not an error) and counted,
// so the caller can log them. retention <= 0 means no lower bound. An
// invalid sample fails the whole call and stores nothing.
func (s *Store) InsertMetrics(ctx context.Context, samples []protocol.MetricSample, now time.Time, retention time.Duration) (MetricsInsertResult, error) {
	var res MetricsInsertResult
	if len(samples) == 0 {
		return res, nil
	}
	oldest := int64(math.MinInt64)
	if retention > 0 {
		oldest = now.Add(-retention).UnixMicro()
	}
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, `INSERT INTO metrics (project_id, source_id, metric_name, time_us, value)
			VALUES (?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for i, m := range samples {
			if err := m.Validate(); err != nil {
				return fmt.Errorf("sample %d: %w", i, err)
			}
			us := m.Time.UnixMicro()
			if us < oldest || protocol.FutureDated(m.Time, now) {
				res.Dropped++
				continue
			}
			if _, err := stmt.ExecContext(ctx, string(s.project), string(m.SourceID), m.MetricName, us, m.Value); err != nil {
				return err
			}
			res.Accepted++
		}
		return nil
	})
	if err != nil {
		return MetricsInsertResult{}, fmt.Errorf("store: insert metrics: %w", err)
	}
	return res, nil
}

// sourceFilter returns " AND source_id IN (?, ...)" and its args, or "" for
// nil sources (all sources). An empty non-nil slice matches nothing.
func sourceFilter(sources []protocol.SourceID) (string, []any) {
	if sources == nil {
		return "", nil
	}
	if len(sources) == 0 {
		return " AND 0", nil
	}
	args := make([]any, len(sources))
	for i, s := range sources {
		args[i] = string(s)
	}
	return " AND source_id IN (" + strings.TrimSuffix(strings.Repeat("?, ", len(sources)), ", ") + ")", args
}

// MetricSeries returns, for each (source, metric) of sources with at least
// one sample in [start, start + n*step), the average per bucket on that
// shared axis: Values[i] covers [start + i*step, start + (i+1)*step) and is
// nil without samples. Series are sorted by source then metric. nil sources
// means every source.
func (s *Store) MetricSeries(ctx context.Context, sources []protocol.SourceID, start time.Time, step time.Duration, n int) ([]api.MetricSeries, error) {
	if step < time.Microsecond || n < 1 {
		return nil, fmt.Errorf("store: metric series: invalid step %v or n %d", step, n)
	}
	startUS, stepUS := start.UnixMicro(), step.Microseconds()
	filter, fargs := sourceFilter(sources)
	args := append([]any{startUS, stepUS, string(s.project), startUS, startUS + int64(n)*stepUS}, fargs...)
	rows, err := s.db.QueryContext(ctx, `SELECT source_id, metric_name, (time_us - ?) / ? AS bucket, AVG(value)
		FROM metrics WHERE project_id = ? AND time_us >= ? AND time_us < ?`+filter+`
		GROUP BY source_id, metric_name, bucket ORDER BY source_id, metric_name, bucket`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: metric series: %w", err)
	}
	defer rows.Close()
	out := []api.MetricSeries{}
	for rows.Next() {
		var src, name string
		var bucket int64
		var avg float64
		if err := rows.Scan(&src, &name, &bucket, &avg); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].SourceID != protocol.SourceID(src) || out[len(out)-1].MetricName != name {
			out = append(out, api.MetricSeries{
				SourceID: protocol.SourceID(src), MetricName: name, Unit: api.MetricUnit(name),
				Values: make([]*float64, n),
			})
		}
		if bucket >= 0 && bucket < int64(n) {
			v := avg
			out[len(out)-1].Values[bucket] = &v
		}
	}
	return out, rows.Err()
}

// NodeMetrics answers the metrics query q of agentID's node at now: the
// series of every source bound to the agent, averaged from raw samples. A
// named range has its own step, an explicit window api.RawWindowStep; both
// at least q.MinTier's. The caller checks that agentID is a configured agent.
func (s *Store) NodeMetrics(ctx context.Context, agentID protocol.AgentID, q api.WindowQuery, now time.Time) (api.MetricsResponse, error) {
	var sources []protocol.SourceID
	all, err := s.ListSources(ctx)
	if err != nil {
		return api.MetricsResponse{}, err
	}
	sources = []protocol.SourceID{}
	for _, src := range all {
		if src.AgentID == agentID {
			sources = append(sources, src.ID)
		}
	}
	var step time.Duration
	if q.Range != "" {
		step = q.RangeStep()
	} else {
		step = api.RawWindowStep(q.Span(), q.MinTier)
	}
	start, n := q.Window(now, step)
	series, err := s.MetricSeries(ctx, sources, start, step, n)
	if err != nil {
		return api.MetricsResponse{}, err
	}
	return api.MetricsResponse{
		NodeID: agentID, Range: q.Range, StartAt: start, StepSec: int(step / time.Second),
		Resolution: api.ResolutionRaw, BucketSec: int(step / time.Second), Series: series,
	}, nil
}

// LatestMetrics returns the newest sample per (source, metric) of sources
// (nil = every source), sorted by source then metric.
//
// It never scans the samples: a recursive skip-scan walks the distinct
// (source_id, metric_name) pairs of the primary key with one index seek per
// pair, then reads each pair's newest sample with one more seek (ORDER BY
// time_us DESC LIMIT 1 on the same key). TestLatestMetricsQueryPlan checks
// this with EXPLAIN QUERY PLAN.
func (s *Store) LatestMetrics(ctx context.Context, sources []protocol.SourceID) ([]api.LatestMetric, error) {
	filter, fargs := sourceFilter(sources)
	rows, err := s.db.QueryContext(ctx, latestMetricsQuery(filter), append([]any{string(s.project)}, fargs...)...)
	if err != nil {
		return nil, fmt.Errorf("store: latest metrics: %w", err)
	}
	defer rows.Close()
	out := []api.LatestMetric{}
	for rows.Next() {
		var m api.LatestMetric
		var src string
		var us int64
		if err := rows.Scan(&src, &m.MetricName, &us, &m.Value); err != nil {
			return nil, err
		}
		m.SourceID = protocol.SourceID(src)
		m.Time = time.UnixMicro(us).UTC()
		out = append(out, m)
	}
	return out, rows.Err()
}

// latestMetricsQuery builds the LatestMetrics query; filter is a
// sourceFilter clause and ?1 the project. Each recursive step finds the
// next (source_id, metric_name) pair with exact primary-key seeks: the next
// metric of the same source, else the first metric of the next source.
func latestMetricsQuery(filter string) string {
	const nextMetric = `(SELECT n.metric_name FROM metrics n
		WHERE n.project_id = ?1 AND n.source_id = p.source_id AND n.metric_name > p.metric_name
		ORDER BY n.metric_name LIMIT 1)`
	nextSource := func(col string) string {
		return `(SELECT n.` + col + ` FROM metrics n WHERE n.project_id = ?1 AND n.source_id > p.source_id
		ORDER BY n.source_id, n.metric_name LIMIT 1)`
	}
	const newest = `FROM metrics m WHERE m.project_id = ?1 AND m.source_id = p.source_id AND m.metric_name = p.metric_name
		ORDER BY m.time_us DESC LIMIT 1`
	return `WITH RECURSIVE p(source_id, metric_name) AS (
			SELECT * FROM (SELECT source_id, metric_name FROM metrics WHERE project_id = ?1
				ORDER BY source_id, metric_name LIMIT 1)
			UNION ALL
			SELECT CASE WHEN ` + nextMetric + ` IS NOT NULL THEN p.source_id ELSE ` + nextSource("source_id") + ` END,
				COALESCE(` + nextMetric + `, ` + nextSource("metric_name") + `)
			FROM p WHERE p.source_id IS NOT NULL
		)
		SELECT source_id, metric_name, (SELECT m.time_us ` + newest + `), (SELECT m.value ` + newest + `)
		FROM p WHERE source_id IS NOT NULL` + filter + `
		ORDER BY source_id, metric_name`
}
