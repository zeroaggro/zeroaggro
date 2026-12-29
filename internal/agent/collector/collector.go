// Package collector defines what the agent's collect loop runs each round.
// The system and local JSON collectors live here (#4 slices 2 and 3).
package collector

import (
	"context"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// Collector produces one source's state per round.
type Collector interface {
	// Name identifies the collector in logs (usually its source ID).
	Name() string
	// Collect gathers the source's state as of now. It must honour ctx: the
	// runner gives every round a deadline and abandons a collector that
	// overruns it.
	//
	// A nil Result.Snapshot or a non-nil error means "could not check": the
	// source's snapshot is omitted, so the receiver keeps its standing set.
	// An error also omits the metrics. A successful check with nothing wrong
	// returns a snapshot with an empty (non-nil) Issues slice.
	Collect(ctx context.Context, now time.Time) (Result, error)
}

// Result is one collector's output for a round.
type Result struct {
	// Snapshot is the complete current issue set of the source, or nil.
	Snapshot *protocol.Snapshot
	// Metrics are samples measured this round.
	Metrics []protocol.MetricSample
}
