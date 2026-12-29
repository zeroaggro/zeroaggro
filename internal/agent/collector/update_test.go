package collector

import (
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

func TestUpdateCollector(t *testing.T) {
	var issues []protocol.Observation
	ok := false
	c := NewUpdate("host/update", func() ([]protocol.Observation, bool) { return issues, ok })
	if c.Name() != "host/update" {
		t.Errorf("name = %q", c.Name())
	}
	// Unknown: no snapshot, so the standing set stays.
	if res, err := c.Collect(t.Context(), time.Now()); err != nil || res.Snapshot != nil {
		t.Fatalf("unknown: %+v, %v", res, err)
	}
	ok = true
	res, err := c.Collect(t.Context(), time.Now())
	if err != nil || res.Snapshot == nil || res.Snapshot.Issues == nil || len(res.Snapshot.Issues) != 0 {
		t.Fatalf("healthy: %+v, %v; want an empty snapshot", res, err)
	}
	issues = []protocol.Observation{{StableKey: "update:rollback", Severity: protocol.SeverityWarn, Title: "x"}}
	res, err = c.Collect(t.Context(), time.Now())
	if err != nil || res.Snapshot == nil || res.Snapshot.SourceID != "host/update" || len(res.Snapshot.Issues) != 1 {
		t.Fatalf("one issue: %+v, %v", res, err)
	}
	issues[0].Title = ""
	if _, err := c.Collect(t.Context(), time.Now()); err == nil {
		t.Error("an invalid issue passed")
	}
}
