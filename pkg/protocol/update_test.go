package protocol_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// withUpdate inserts a heartbeat "update" member into validBatch.
func withUpdate(update string) string {
	return strings.Replace(validBatch, `"interval_sec": 60`, `"interval_sec": 60, "update": `+update, 1)
}

func TestDecodeBatchUpdateStatusRoundTrip(t *testing.T) {
	in := withUpdate(`{"mode": "auto", "channel": "stable", "state": "available", "available_version": "v1.4.0",
		"security_forced": true, "last_check_at": "2026-12-11T13:00:00Z", "last_error": "feed_unreachable",
		"rolled_back_from": "v1.3.0-edge.4.gabc1234"}`)
	b, err := protocol.DecodeBatch(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	checked := ts("2026-12-11T13:00:00Z")
	want := &protocol.UpdateStatus{
		Mode: protocol.UpdateModeAuto, Channel: protocol.UpdateChannelStable, State: protocol.UpdateStateAvailable,
		AvailableVersion: "v1.4.0", SecurityForced: true, LastCheckAt: &checked, LastError: "feed_unreachable",
		RolledBackFrom: "v1.3.0-edge.4.gabc1234",
	}
	if !reflect.DeepEqual(b.Heartbeat.Update, want) {
		t.Fatalf("update = %+v, want %+v", b.Heartbeat.Update, want)
	}
	enc, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	again, err := protocol.DecodeBatch(strings.NewReader(string(enc)))
	if err != nil {
		t.Fatalf("re-decode: %v", err)
	}
	if !reflect.DeepEqual(again, b) {
		t.Fatalf("round trip mismatch\n got: %+v\nwant: %+v", again, b)
	}
}

// The host updater's status names the service it updates and its running
// version; both stay off the wire when empty (TestDecodeBatchUpdateStatusMinimal).
func TestDecodeBatchUpdateStatusHostUpdater(t *testing.T) {
	in := withUpdate(`{"component": "cloud", "current_version": "v1.3.0", "mode": "auto", "channel": "edge",
		"state": "rolled_back", "last_error": "unhealthy", "rolled_back_from": "v1.4.0"}`)
	b, err := protocol.DecodeBatch(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	want := &protocol.UpdateStatus{
		Component: "cloud", CurrentVersion: "v1.3.0", Mode: protocol.UpdateModeAuto, Channel: protocol.UpdateChannelEdge,
		State: protocol.UpdateStateRolledBack, LastError: "unhealthy", RolledBackFrom: "v1.4.0",
	}
	if !reflect.DeepEqual(b.Heartbeat.Update, want) {
		t.Fatalf("update = %+v, want %+v", b.Heartbeat.Update, want)
	}
}

func TestDecodeBatchUpdateStatusMinimal(t *testing.T) {
	b, err := protocol.DecodeBatch(strings.NewReader(withUpdate(`{"mode": "off", "state": "off"}`)))
	if err != nil {
		t.Fatal(err)
	}
	enc, err := json.Marshal(b.Heartbeat.Update)
	if err != nil {
		t.Fatal(err)
	}
	// Optional members stay off the wire.
	if got := string(enc); got != `{"mode":"off","state":"off"}` {
		t.Fatalf("encoded update = %s", got)
	}
}

func TestDecodeBatchUpdateStatusOmitted(t *testing.T) {
	for _, in := range []string{validBatch, withUpdate(`null`)} {
		b, err := protocol.DecodeBatch(strings.NewReader(in))
		if err != nil {
			t.Fatal(err)
		}
		if b.Heartbeat.Update != nil {
			t.Fatalf("update = %+v, want nil", b.Heartbeat.Update)
		}
		enc, err := json.Marshal(b.Heartbeat)
		if err != nil {
			t.Fatal(err)
		}
		// Older receivers see exactly the bytes they saw before.
		if strings.Contains(string(enc), "update") {
			t.Fatalf("encoded heartbeat %s", enc)
		}
	}
}

// TestDecodeBatchUpdateStatusOpenCodes pins the compatibility exception:
// state and last_error are open, so a code this build does not know passes.
func TestDecodeBatchUpdateStatusOpenCodes(t *testing.T) {
	in := withUpdate(`{"mode": "notify", "channel": "edge", "state": "staged_for_reboot_2", "last_error": "some_future_code"}`)
	b, err := protocol.DecodeBatch(strings.NewReader(in))
	if err != nil {
		t.Fatalf("unknown state must be accepted, got %v", err)
	}
	if b.Heartbeat.Update.State != "staged_for_reboot_2" || b.Heartbeat.Update.LastError != "some_future_code" {
		t.Fatalf("update = %+v", b.Heartbeat.Update)
	}
	for _, s := range []protocol.UpdateState{
		protocol.UpdateStateOff, protocol.UpdateStateIdle, protocol.UpdateStateUpToDate, protocol.UpdateStateAvailable,
		protocol.UpdateStateDeferred, protocol.UpdateStateVerifying, protocol.UpdateStateRolledBack,
		protocol.UpdateStateBlocked, protocol.UpdateStateError,
	} {
		if err := (protocol.UpdateStatus{Mode: protocol.UpdateModeAuto, State: s}).Validate(); err != nil {
			t.Errorf("state %q: %v", s, err)
		}
	}
}

func TestDecodeBatchUpdateStatusRejects(t *testing.T) {
	long := func(n int) string { return strings.Repeat("a", n) }
	for _, tc := range []struct {
		name, update, field string
	}{
		{"mode missing", `{"state": "idle"}`, "heartbeat.update.mode"},
		{"mode unknown", `{"mode": "manual", "state": "idle"}`, "heartbeat.update.mode"},
		{"mode wrong case", `{"mode": "Auto", "state": "idle"}`, "heartbeat.update.mode"},
		{"channel unknown", `{"mode": "auto", "channel": "beta", "state": "idle"}`, "heartbeat.update.channel"},
		{"state missing", `{"mode": "auto"}`, "heartbeat.update.state"},
		{"state uppercase", `{"mode": "auto", "state": "Idle"}`, "heartbeat.update.state"},
		{"state with dash", `{"mode": "auto", "state": "up-to-date"}`, "heartbeat.update.state"},
		{"state with space", `{"mode": "auto", "state": "up to date"}`, "heartbeat.update.state"},
		{"state too long", `{"mode": "auto", "state": "` + long(protocol.MaxUpdateCodeLen+1) + `"}`, "heartbeat.update.state"},
		{"available_version too long", `{"mode": "auto", "state": "available", "available_version": "` + long(protocol.MaxUpdateVersionLen+1) + `"}`, "heartbeat.update.available_version"},
		{"available_version with space", `{"mode": "auto", "state": "available", "available_version": "v1 .0"}`, "heartbeat.update.available_version"},
		{"available_version non-ASCII", `{"mode": "auto", "state": "available", "available_version": "v1.0ä"}`, "heartbeat.update.available_version"},
		{"available_version control", `{"mode": "auto", "state": "available", "available_version": "v1\u0000"}`, "heartbeat.update.available_version"},
		{"last_check_at zero", `{"mode": "auto", "state": "idle", "last_check_at": "0001-01-01T00:00:00Z"}`, "heartbeat.update.last_check_at"},
		{"last_error free text", `{"mode": "auto", "state": "error", "last_error": "dial tcp: refused"}`, "heartbeat.update.last_error"},
		{"last_error too long", `{"mode": "auto", "state": "error", "last_error": "` + long(protocol.MaxUpdateErrorLen+1) + `"}`, "heartbeat.update.last_error"},
		{"rolled_back_from with space", `{"mode": "auto", "state": "rolled_back", "rolled_back_from": "v 1"}`, "heartbeat.update.rolled_back_from"},
		{"rolled_back_from too long", `{"mode": "auto", "state": "rolled_back", "rolled_back_from": "` + long(protocol.MaxUpdateVersionLen+1) + `"}`, "heartbeat.update.rolled_back_from"},
		{"component uppercase", `{"component": "Cloud", "mode": "auto", "state": "idle"}`, "heartbeat.update.component"},
		{"component too long", `{"component": "` + long(protocol.MaxUpdateCodeLen+1) + `", "mode": "auto", "state": "idle"}`, "heartbeat.update.component"},
		{"current_version with space", `{"component": "cloud", "current_version": "v1 .0", "mode": "auto", "state": "idle"}`, "heartbeat.update.current_version"},
		{"current_version too long", `{"component": "cloud", "current_version": "` + long(protocol.MaxUpdateVersionLen+1) + `", "mode": "auto", "state": "idle"}`, "heartbeat.update.current_version"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := protocol.DecodeBatch(strings.NewReader(withUpdate(tc.update)))
			var ve *protocol.ValidationError
			if !errors.As(err, &ve) || !errors.Is(err, protocol.ErrInvalid) {
				t.Fatalf("err = %v, want a *ValidationError", err)
			}
			if ve.Field != tc.field {
				t.Fatalf("field = %q (%v), want %q", ve.Field, err, tc.field)
			}
		})
	}
}

func TestUpdateStatusLimitsAccepted(t *testing.T) {
	u := protocol.UpdateStatus{
		Mode: protocol.UpdateModeNotify, State: protocol.UpdateState(strings.Repeat("s", protocol.MaxUpdateCodeLen)),
		AvailableVersion: strings.Repeat("v", protocol.MaxUpdateVersionLen),
		LastError:        strings.Repeat("e", protocol.MaxUpdateErrorLen),
		RolledBackFrom:   "!~" + strings.Repeat("r", protocol.MaxUpdateVersionLen-2),
	}
	if err := u.Validate(); err != nil {
		t.Fatal(err)
	}
	if protocol.UpdateMode("").Valid() || protocol.UpdateChannel("").Valid() ||
		!protocol.UpdateModeAuto.Valid() || !protocol.UpdateModeNotify.Valid() || !protocol.UpdateModeOff.Valid() ||
		!protocol.UpdateChannelStable.Valid() || !protocol.UpdateChannelEdge.Valid() {
		t.Fatal("Valid is wrong")
	}
}

// TestDecodeStoredUpdateStatus pins that a stored status reads back, and
// that anything unreadable reads as nil instead of failing (issue #115).
func TestDecodeStoredUpdateStatus(t *testing.T) {
	at := time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)
	want := protocol.UpdateStatus{Mode: protocol.UpdateModeAuto, Channel: protocol.UpdateChannelStable,
		State: protocol.UpdateStateAvailable, AvailableVersion: "v1.4.0", LastCheckAt: &at}
	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	got := protocol.DecodeStoredUpdateStatus(raw)
	if got == nil || !reflect.DeepEqual(*got, want) {
		t.Fatalf("round trip = %+v, want %+v", got, want)
	}
	for _, bad := range []string{"", "null", "{", `"x"`, `{"mode":"auto"}`, `{"mode":"sometimes","state":"idle"}`, `{"mode":"auto","state":"idle","last_error":"Free text"}`} {
		if got := protocol.DecodeStoredUpdateStatus([]byte(bad)); got != nil {
			t.Errorf("DecodeStoredUpdateStatus(%q) = %+v, want nil", bad, got)
		}
	}
}
