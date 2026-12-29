package store

import (
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// Migration 0009 and the fleet check's agent state (issue #115 slice 3):
// the update status and protocol version of the last accepted heartbeat,
// and the relay's 426 refusal record (ADR 0002 §8).

func fleetHeartbeat() protocol.Heartbeat {
	return protocol.Heartbeat{AgentVersion: "v1.1.0", Hostname: "nas", OS: "linux", Arch: "amd64", IntervalSec: 60}
}

func mustState(t *testing.T, s *Store, id protocol.AgentID) AgentState {
	t.Helper()
	st, ok, err := s.AgentState(ctx, id)
	if err != nil || !ok {
		t.Fatalf("AgentState(%s) = %v %v", id, ok, err)
	}
	return st
}

func TestHeartbeatStoresUpdateAndProtocol(t *testing.T) {
	s := newStore(t)
	hb := fleetHeartbeat()
	if changed, err := s.RecordHeartbeat(ctx, "nas-01", protocol.Version, hb, HeartbeatOnly, t0); err != nil || !changed {
		t.Fatalf("first heartbeat: changed=%v err=%v, want changed", changed, err)
	}
	st := mustState(t, s, "nas-01")
	if st.ProtocolVersion != protocol.Version || st.Update != nil || st.Refusal.Refused() {
		t.Fatalf("state = %+v", st)
	}
	if changed, _ := s.RecordHeartbeat(ctx, "nas-01", protocol.Version, hb, WithData, t0.Add(time.Minute)); changed {
		t.Fatal("an identical heartbeat reported a change")
	}

	check := t0.Add(30 * time.Second).Truncate(time.Second)
	hb.Update = &protocol.UpdateStatus{Component: "relay", CurrentVersion: "v1.2.0", Mode: protocol.UpdateModeAuto,
		Channel: protocol.UpdateChannelStable, State: protocol.UpdateStateAvailable, AvailableVersion: "v1.4.0",
		SecurityForced: true, LastCheckAt: &check}
	if changed, _ := s.RecordHeartbeat(ctx, "nas-01", protocol.Version, hb, HeartbeatOnly, t0.Add(2*time.Minute)); !changed {
		t.Fatal("a new update status reported no change")
	}
	st = mustState(t, s, "nas-01")
	if !reflect.DeepEqual(st.Update, hb.Update) {
		t.Fatalf("Update round trip = %+v, want %+v", st.Update, hb.Update)
	}
	nodes, err := s.Nodes(ctx, []NodeAgent{{ID: "nas-01", Name: "NAS"}}, t0.Add(2*time.Minute))
	if err != nil || len(nodes) != 1 || !reflect.DeepEqual(nodes[0].Update, hb.Update) {
		t.Fatalf("Node.Update = %+v (%v), want %+v", nodes, err, hb.Update)
	}

	// Each judged field counts as a change: agent_version, the protocol
	// version, the update status (also back to none) and active_endpoint.
	for name, edit := range map[string]func(hb *protocol.Heartbeat, proto *int){
		"agent_version":   func(hb *protocol.Heartbeat, _ *int) { hb.AgentVersion = "v1.1.1" },
		"protocol":        func(_ *protocol.Heartbeat, proto *int) { *proto = protocol.Version + 1 },
		"update_cleared":  func(hb *protocol.Heartbeat, _ *int) { hb.Update = nil },
		"active_endpoint": func(hb *protocol.Heartbeat, _ *int) { hb.ActiveEndpoint = protocol.ActiveEndpointPrimary },
	} {
		next, proto := hb, protocol.Version
		edit(&next, &proto)
		if changed, err := s.RecordHeartbeat(ctx, "nas-01", proto, next, HeartbeatOnly, t0.Add(3*time.Minute)); err != nil || !changed {
			t.Fatalf("%s: changed=%v err=%v, want changed", name, changed, err)
		}
		if got := mustState(t, s, "nas-01"); got.ProtocolVersion != proto || !reflect.DeepEqual(got.Update, next.Update) {
			t.Fatalf("%s: state = %+v", name, got)
		}
		if _, err := s.RecordHeartbeat(ctx, "nas-01", protocol.Version, hb, HeartbeatOnly, t0.Add(3*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.RecordHeartbeat(ctx, "nas-01", 0, hb, HeartbeatOnly, t0); err == nil {
		t.Fatal("protocol version 0 accepted")
	}
}

// An update status the store cannot read back (written by a newer release,
// or damaged) reads as none instead of failing the agent's reads.
func TestUnreadableStoredUpdateReadsAsNone(t *testing.T) {
	s := newStore(t)
	hb := fleetHeartbeat()
	hb.Update = &protocol.UpdateStatus{Mode: protocol.UpdateModeAuto, State: protocol.UpdateStateIdle}
	if _, err := s.RecordHeartbeat(ctx, "nas-01", protocol.Version, hb, HeartbeatOnly, t0); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{`{"mode":`, `{"mode":"sometimes","state":"idle"}`, `[]`, `null`} {
		if _, err := s.db.Exec(`UPDATE agents SET update_status_json = ? WHERE id = 'nas-01'`, raw); err != nil {
			t.Fatal(err)
		}
		if st := mustState(t, s, "nas-01"); st.Update != nil || st.AgentVersion != "v1.1.0" {
			t.Fatalf("%s: state = %+v, want Update nil", raw, st)
		}
		nodes, err := s.Nodes(ctx, []NodeAgent{{ID: "nas-01", Name: "NAS"}}, t0)
		if err != nil || len(nodes) != 1 || nodes[0].Update != nil {
			t.Fatalf("%s: nodes = %+v %v", raw, nodes, err)
		}
	}
}

func TestRefusalRecord(t *testing.T) {
	s := newStore(t)
	// Never seen: nothing is written and no row is created.
	if wrote, err := s.RecordRefusal(ctx, "nas-01", 1, 2, t0); err != nil || wrote {
		t.Fatalf("refusal of an unseen agent: wrote=%v err=%v", wrote, err)
	}
	if _, ok, _ := s.AgentState(ctx, "nas-01"); ok {
		t.Fatal("a refusal created the agent's row")
	}
	for _, v := range [][2]int{{0, 2}, {2, 2}, {3, 2}} {
		if _, err := s.RecordRefusal(ctx, "nas-01", v[0], v[1], t0); err == nil {
			t.Fatalf("refusal %v accepted", v)
		}
	}

	hb := fleetHeartbeat()
	if _, err := s.RecordHeartbeat(ctx, "nas-01", protocol.Version, hb, WithData, t0); err != nil {
		t.Fatal(err)
	}
	before := mustState(t, s, "nas-01")
	at := t0.Add(10 * time.Minute)
	if wrote, err := s.RecordRefusal(ctx, "nas-01", 1, 2, at); err != nil || !wrote {
		t.Fatalf("refusal: wrote=%v err=%v", wrote, err)
	}
	st := mustState(t, s, "nas-01")
	if want := (Refusal{At: at, ProtocolVersion: 1, MinProtocol: 2}); st.Refusal != want || !st.Refusal.Refused() {
		t.Fatalf("refusal = %+v, want %+v", st.Refusal, want)
	}
	// Liveness and the heartbeat fields are untouched.
	st.Refusal = Refusal{}
	if !reflect.DeepEqual(st, before) {
		t.Fatalf("a refusal changed the agent's state: %+v, was %+v", st, before)
	}
	// Bounded: at most one write per RefusalWriteEvery.
	if wrote, _ := s.RecordRefusal(ctx, "nas-01", 1, 3, at.Add(RefusalWriteEvery-time.Second)); wrote {
		t.Fatal("a second refusal inside the bound was written")
	}
	if got := mustState(t, s, "nas-01").Refusal; got.At != at || got.MinProtocol != 2 {
		t.Fatalf("refusal after a bounded write = %+v", got)
	}
	later := at.Add(RefusalWriteEvery)
	if wrote, _ := s.RecordRefusal(ctx, "nas-01", 1, 3, later); !wrote {
		t.Fatal("a refusal after the bound was not written")
	}
	if got := mustState(t, s, "nas-01").Refusal; got.At != later || got.MinProtocol != 3 {
		t.Fatalf("refusal = %+v", got)
	}
	// An accepted batch clears it and counts as a change.
	if changed, err := s.RecordHeartbeat(ctx, "nas-01", protocol.Version, hb, HeartbeatOnly, later.Add(time.Second)); err != nil || !changed {
		t.Fatalf("accepted batch: changed=%v err=%v, want changed", changed, err)
	}
	if got := mustState(t, s, "nas-01").Refusal; got.Refused() || got != (Refusal{}) {
		t.Fatalf("refusal after an accepted batch = %+v", got)
	}
}

// Migration 0009 applies to a database 0008 left: existing agents read as
// protocol unknown, no update status and no refusal.
func TestUpdateStatusMigrationAppliesToAnExistingDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relay.db")
	s := openStore(t, path, Options{Routes: routeByTag})
	if _, err := s.RecordHeartbeat(ctx, "nas-01", protocol.Version, fleetHeartbeat(), HeartbeatOnly, t0); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`ALTER TABLE agents DROP COLUMN update_status_json`,
		`ALTER TABLE agents DROP COLUMN protocol_version`,
		`ALTER TABLE agents DROP COLUMN refused_at`,
		`ALTER TABLE agents DROP COLUMN refused_protocol`,
		`ALTER TABLE agents DROP COLUMN refused_min_protocol`,
		`DELETE FROM schema_migrations WHERE version = '0009_agents_update_status'`,
	} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	s.Close()

	s = openStore(t, path, Options{Routes: routeByTag})
	st := mustState(t, s, "nas-01")
	if st.ProtocolVersion != 0 || st.Update != nil || st.Refusal != (Refusal{}) || st.AgentVersion != "v1.1.0" {
		t.Fatalf("state after migration = %+v", st)
	}
	if changed, err := s.RecordHeartbeat(ctx, "nas-01", protocol.Version, fleetHeartbeat(), HeartbeatOnly, t0.Add(time.Minute)); err != nil || !changed {
		t.Fatalf("first heartbeat after migration: changed=%v err=%v, want changed (protocol now known)", changed, err)
	}
	// The CHECK bounds hold.
	if _, err := s.db.Exec(`UPDATE agents SET protocol_version = -1`); err == nil {
		t.Fatal("negative protocol_version stored")
	}
}
