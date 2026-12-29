package collector

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/agent/clockskew"
	"github.com/zeroaggro/zeroaggro/internal/agent/config"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

type fixedClockStatus clockskew.Status

func (f *fixedClockStatus) Status() clockskew.Status { return clockskew.Status(*f) }

func TestClockCollectorStates(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	st := &fixedClockStatus{}
	c := NewClock(config.ClockCollector{SourceID: "box/clock"}, st)
	if c.Name() != "box/clock" {
		t.Fatalf("name %q", c.Name())
	}

	// No measurement yet: no snapshot, so the standing set stays.
	res, err := c.Collect(context.Background(), now)
	if err != nil || res.Snapshot != nil || res.Metrics != nil {
		t.Fatalf("unmeasured: %+v, %v", res, err)
	}

	// Out of range: one stable warning.
	*st = fixedClockStatus{Measured: true, OutOfRange: true}
	res, err = c.Collect(context.Background(), now)
	if err != nil || res.Snapshot == nil || len(res.Snapshot.Issues) != 1 || res.Metrics != nil {
		t.Fatalf("out of range: %+v, %v", res, err)
	}
	obs := res.Snapshot.Issues[0]
	if res.Snapshot.SourceID != "box/clock" || obs.StableKey != "clock:skew" || obs.Severity != protocol.SeverityWarn ||
		!strings.Contains(obs.Title, "5 minutes") || obs.Detail == "" {
		t.Fatalf("issue %+v", obs)
	}
	// The next round gives the same observation: no update, no
	// re-notification.
	again, err := c.Collect(context.Background(), now.Add(time.Minute))
	if err != nil || len(again.Snapshot.Issues) != 1 || again.Snapshot.Issues[0].Title != obs.Title || again.Snapshot.Issues[0].Detail != obs.Detail {
		t.Fatalf("observation changed with the offset: %+v, %v", again, err)
	}

	// Back in range: all clear.
	*st = fixedClockStatus{Measured: true}
	res, err = c.Collect(context.Background(), now)
	if err != nil || res.Snapshot == nil || res.Snapshot.Issues == nil || len(res.Snapshot.Issues) != 0 {
		t.Fatalf("in range: %+v, %v", res, err)
	}
}
