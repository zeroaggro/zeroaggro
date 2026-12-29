package store

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

func TestEnsureRelaySource(t *testing.T) {
	s := openStore(t, "", Options{})
	src := protocol.SourceID("zeroaggro/collector/mail")
	for range 2 { // idempotent
		if err := s.EnsureRelaySource(ctx, src, t0); err != nil {
			t.Fatal(err)
		}
	}
	srcs, err := s.ListSources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(srcs) != 1 || srcs[0].ID != src || srcs[0].AgentID != "" || !srcs[0].ReceiverOwned || !srcs[0].Enabled {
		t.Fatalf("sources: %+v", srcs)
	}

	if err := s.EnsureRelaySource(ctx, "nas/disk", t0); err == nil {
		t.Fatal("an unreserved ID was accepted")
	}
	// Other reserved IDs (an agent's DMS source) are not collector sources.
	if err := s.EnsureRelaySource(ctx, protocol.DeadMansSwitchSourceID("nas-01"), t0); err == nil {
		t.Fatal("a DMS source ID was accepted")
	}
	// A collector-prefixed source that an agent owns is not taken over.
	owned := protocol.SourceID("zeroaggro/collector-health/owned")
	if err := s.EnsureReceiverSource(ctx, owned, "nas-01", t0); err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureRelaySource(ctx, owned, t0); err == nil {
		t.Fatal("a source owned by an agent was accepted")
	}
	// A collector source cannot be taken over as an agent's receiver source.
	if err := s.EnsureReceiverSource(ctx, src, "nas-01", t0); err == nil {
		t.Fatal("EnsureReceiverSource took over a collector source")
	}
	// Nor can an agent claim it.
	if _, err := s.ClaimSources(ctx, "nas-01", []protocol.SourceID{src}, t0); err == nil {
		t.Fatal("an agent claimed a collector source")
	}
}

func TestCollectorStateRoundTrip(t *testing.T) {
	s := openStore(t, "", Options{})
	if st, ok, err := s.CollectorState(ctx, "mail"); err != nil || ok || st != nil {
		t.Fatalf("empty: %s %v %v", st, ok, err)
	}
	if err := s.SaveCollectorState(ctx, "mail", json.RawMessage(`{"v":1,"uid":7}`), t0); err != nil {
		t.Fatal(err)
	}
	t1 := t0.Add(time.Minute)
	if err := s.SaveCollectorState(ctx, "mail", json.RawMessage(`{"v":1,"uid":9}`), t1); err != nil {
		t.Fatal(err)
	}
	st, ok, err := s.CollectorState(ctx, "mail")
	if err != nil || !ok || string(st) != `{"v":1,"uid":9}` {
		t.Fatalf("state: %s %v %v", st, ok, err)
	}
	at, ok, err := s.CollectorStateUpdatedAt(ctx, "mail")
	if err != nil || !ok || !at.Equal(t1) {
		t.Fatalf("updated_at: %s %v %v", at, ok, err)
	}
	if err := s.SaveCollectorState(ctx, "mail", json.RawMessage(`{"v":`), t1); err == nil {
		t.Fatal("invalid JSON was saved")
	}
	if err := s.SaveCollectorState(ctx, "", json.RawMessage(`{}`), t1); err == nil {
		t.Fatal("empty collector ID was accepted")
	}
}

func TestRetainCollectorStates(t *testing.T) {
	s := openStore(t, "", Options{})
	for _, id := range []string{"a", "b", "c"} {
		if err := s.SaveCollectorState(ctx, id, json.RawMessage(`{}`), t0); err != nil {
			t.Fatal(err)
		}
	}
	n, err := s.RetainCollectorStates(ctx, []string{"b", "zzz"})
	if err != nil || n != 2 {
		t.Fatalf("retain: %d %v", n, err)
	}
	var left []string
	for _, id := range []string{"a", "b", "c"} {
		if _, ok, err := s.CollectorState(ctx, id); err != nil {
			t.Fatal(err)
		} else if ok {
			left = append(left, id)
		}
	}
	if !slices.Equal(left, []string{"b"}) {
		t.Fatalf("left: %v", left)
	}
	if n, err := s.RetainCollectorStates(ctx, nil); err != nil || n != 1 {
		t.Fatalf("retain none: %d %v", n, err)
	}
}
