package collector

import (
	"context"
	"fmt"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/agent/clockskew"
	"github.com/zeroaggro/zeroaggro/internal/agent/config"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// ClockSkewKey is the stable key of the clock collector's issue.
const ClockSkewKey protocol.StableKey = "clock:skew"

// ClockStatus is what the clock collector reads: the agent's latest clock
// comparison with a receiver (*clockskew.Monitor).
type ClockStatus interface {
	Status() clockskew.Status
}

// NewClock returns the clock-skew collector: issue clock:skew (warning)
// while the latest answer of any receiver shows the agent's clock off by
// more than protocol.MaxClockSkew, all clear once every receiver's latest
// answer shows it within. Before the first answer it has no snapshot (the
// standing set stays). It has no metrics. The title and detail never contain
// the measured offset, so a standing issue does not update (and re-notify)
// every round; the agent logs the offset instead (clockskew.Monitor).
func NewClock(cfg config.ClockCollector, status ClockStatus) Collector {
	return &clockCollector{source: cfg.SourceID, status: status}
}

type clockCollector struct {
	source protocol.SourceID
	status ClockStatus
}

func (c *clockCollector) Name() string { return string(c.source) }

func (c *clockCollector) Collect(_ context.Context, now time.Time) (Result, error) {
	st := c.status.Status()
	if !st.Measured {
		return Result{}, nil
	}
	var issues []protocol.Observation
	if st.OutOfRange {
		issues = []protocol.Observation{{
			StableKey: ClockSkewKey,
			Severity:  protocol.SeverityWarn,
			Title:     "System clock is off by more than " + formatSkew(protocol.MaxClockSkew),
			Detail: "The agent's clock differs from a receiver's by more than " + formatSkew(protocol.MaxClockSkew) +
				". Metric samples carry wrong times, and receivers drop those dated in their future. " +
				"Sync the clock (NTP); the agent log shows the measured offset.",
		}}
	}
	return finish(c.source, now, issues, nil)
}

// formatSkew renders a duration of whole minutes as "5 minutes".
func formatSkew(d time.Duration) string {
	return fmt.Sprintf("%d minutes", int(d/time.Minute))
}
