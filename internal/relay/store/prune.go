package store

import (
	"context"
	"fmt"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// pruneBatch is how many metric rows one DELETE removes, so pruning never
// holds the write lock for long.
const pruneBatch = 5000

// PruneResult counts what Prune deleted.
type PruneResult struct {
	Issues  int64
	Metrics int64
}

// Prune deletes resolved occurrences resolved before resolvedBefore and
// metric samples older than metricsBefore. Defensively it also deletes
// future-dated samples, after protocol.PruneFutureBound(clock()) (an
// InsertMetrics never stores them; this cleans up any that got in another
// way). clock is read for every batch, and the bound carries
// protocol.PruneClockMargin: ingest runs between the batches with its own,
// later now, and a bound fixed at the start would delete the samples it
// accepts. A resolved occurrence that still has delivery state (a
// sink_messages row, e.g. a pending resolve) is kept until that is
// delivered. Metrics are deleted in batches of pruneBatch, each its own
// transaction.
func (s *Store) Prune(ctx context.Context, clock func() time.Time, resolvedBefore, metricsBefore time.Time) (PruneResult, error) {
	var res PruneResult
	r, err := s.db.ExecContext(ctx, `DELETE FROM issues
		WHERE project_id = ? AND status = 'resolved' AND resolved_at < ?
			AND NOT EXISTS (SELECT 1 FROM sink_messages m WHERE m.issue_id = issues.id AND m.first_seen_at = issues.first_seen_at)`,
		string(s.project), fmtTime(resolvedBefore))
	if err != nil {
		return res, fmt.Errorf("store: prune issues: %w", err)
	}
	res.Issues, _ = r.RowsAffected()
	cutoff := metricsBefore.UnixMicro()
	for {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		future := protocol.PruneFutureBound(clock()).UnixMicro()
		r, err := s.db.ExecContext(ctx, `DELETE FROM metrics WHERE (project_id, source_id, metric_name, time_us) IN (
			SELECT project_id, source_id, metric_name, time_us FROM metrics WHERE time_us < ? OR time_us > ? LIMIT ?)`,
			cutoff, future, pruneBatch)
		if err != nil {
			return res, fmt.Errorf("store: prune metrics: %w", err)
		}
		n, _ := r.RowsAffected()
		res.Metrics += n
		if n < pruneBatch {
			return res, nil
		}
	}
}
