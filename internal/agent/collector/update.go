package collector

import (
	"context"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// NewUpdate returns the collector of the self-updater's standing issues
// (selfupdate.Manager.Issues) on source; the agent uses
// config.Config.UpdateSourceID, "<host>/update". While issues reports that
// it cannot judge them yet (ok is false) there is no snapshot, so the
// standing set stays. It has no metrics.
func NewUpdate(source protocol.SourceID, issues func() (obs []protocol.Observation, ok bool)) Collector {
	return &updateCollector{source: source, issues: issues}
}

type updateCollector struct {
	source protocol.SourceID
	issues func() ([]protocol.Observation, bool)
}

func (c *updateCollector) Name() string { return string(c.source) }

func (c *updateCollector) Collect(_ context.Context, now time.Time) (Result, error) {
	obs, ok := c.issues()
	if !ok {
		return Result{}, nil
	}
	return finish(c.source, now, obs, nil)
}
