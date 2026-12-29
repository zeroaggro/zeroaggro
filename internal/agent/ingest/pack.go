// Package ingest turns collected snapshots and metrics into protocol batches
// and delivers them to the receivers (cloud and relay) over HTTP, with
// retries and primary/fallback failover. The wire contract is
// docs/adr/0002-agent-ingest-http.md.
package ingest

import (
	"encoding/json"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// longestStamp is the longest heartbeat stamp the Client sets
// (active_endpoint and failover_reason); PackBatches reserves room for it.
var longestStamp = failedOver(protocol.FailoverReasonUpgradeRequired)

// PackBatches packs snapshots and metrics into as few batches as the wire
// limits allow: at most protocol.MaxSnapshotsPerBatch snapshots,
// protocol.MaxMetricsPerBatch metrics and protocol.MaxBatchBytes encoded
// bytes per batch. A snapshot is never split across batches. Input order is
// kept: snapshots fill batches first, then metrics.
//
// Every batch carries hb and sentAt and passes Batch.Validate. Each batch
// leaves room for the Client's stamp (active_endpoint, failover_reason), so
// it stays within
// protocol.MaxBatchBytes once stamped. No input gives
// no batches. Invalid input (a snapshot or metric failing Validate, more than
// protocol.MaxObservationsPerSnapshot observations, the same source in two
// snapshots, or a bad heartbeat) is a programming error in a collector and is
// rejected as a whole.
func PackBatches(hb protocol.Heartbeat, sentAt time.Time, snaps []protocol.Snapshot, metrics []protocol.MetricSample) ([]protocol.Batch, error) {
	return packBatches(hb, sentAt, snaps, metrics, protocol.MaxBatchBytes)
}

// packBatches is PackBatches with an injectable byte limit for tests.
func packBatches(hb protocol.Heartbeat, sentAt time.Time, snaps []protocol.Snapshot, metrics []protocol.MetricSample, maxBytes int) ([]protocol.Batch, error) {
	if len(snaps) == 0 && len(metrics) == 0 {
		return nil, nil
	}
	sentAt = sentAt.UTC()
	base := protocol.Batch{Version: protocol.Version, SentAt: sentAt, Heartbeat: hb}
	if err := base.Validate(); err != nil {
		return nil, fmt.Errorf("ingest: pack: %w", err)
	}
	// Size the envelope with the longest stamp: the Client stamps each batch
	// for the endpoint it goes to (Client.encode), and that must never push
	// a full batch over the limit.
	sizing := base
	sizing.Heartbeat.ActiveEndpoint, sizing.Heartbeat.FailoverReason = longestStamp.endpoint, longestStamp.reason
	envelope, err := json.Marshal(sizing)
	if err != nil {
		return nil, fmt.Errorf("ingest: pack: %w", err)
	}
	// Upper bound of the encoded size: the envelope, both array wrappers
	// (`,"snapshots":[]` and `,"metrics":[]`), and each element plus a comma.
	const wrappers = len(`,"snapshots":[]`) + len(`,"metrics":[]`)
	emptySize := len(envelope) + wrappers

	var (
		out  []protocol.Batch
		cur  = base
		size = emptySize
	)
	flush := func() {
		out = append(out, cur)
		cur = base
		size = emptySize
	}

	seen := make(map[protocol.SourceID]int, len(snaps))
	for i, s := range snaps {
		if err := s.Validate(); err != nil {
			return nil, fmt.Errorf("ingest: pack: snapshots[%d]: %w", i, err)
		}
		if j, dup := seen[s.SourceID]; dup {
			return nil, fmt.Errorf("ingest: pack: snapshots[%d] and snapshots[%d] share source_id %q", j, i, s.SourceID)
		}
		seen[s.SourceID] = i
		enc, err := json.Marshal(s)
		if err != nil {
			return nil, fmt.Errorf("ingest: pack: snapshots[%d]: %w", i, err)
		}
		n := len(enc) + 1
		if emptySize+n > maxBytes {
			return nil, fmt.Errorf("ingest: pack: snapshots[%d] (source %q) encodes to %d bytes, over the batch limit", i, s.SourceID, len(enc))
		}
		if len(cur.Snapshots) == protocol.MaxSnapshotsPerBatch || size+n > maxBytes {
			flush()
		}
		cur.Snapshots = append(cur.Snapshots, s)
		size += n
	}
	for i, m := range metrics {
		if err := m.Validate(); err != nil {
			return nil, fmt.Errorf("ingest: pack: metrics[%d]: %w", i, err)
		}
		enc, err := json.Marshal(m)
		if err != nil {
			return nil, fmt.Errorf("ingest: pack: metrics[%d]: %w", i, err)
		}
		n := len(enc) + 1
		if emptySize+n > maxBytes {
			return nil, fmt.Errorf("ingest: pack: metrics[%d] encodes to %d bytes, over the batch limit", i, len(enc))
		}
		if len(cur.Metrics) == protocol.MaxMetricsPerBatch || size+n > maxBytes {
			flush()
		}
		cur.Metrics = append(cur.Metrics, m)
		size += n
	}
	flush()

	for i, b := range out {
		if err := b.Validate(); err != nil {
			return nil, fmt.Errorf("ingest: pack: batch %d: %w", i, err)
		}
	}
	return out, nil
}

// Truncate shortens s to at most max runes. A shortened string ends in "…"
// (which counts toward max). It never splits a rune; max <= 0 gives "".
// Use it for observation titles (protocol.MaxTitleLen) and details
// (protocol.MaxDetailLen).
func Truncate(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	n := 0
	for i := range s {
		if n == max-1 {
			return s[:i] + "…"
		}
		n++
	}
	return s
}
