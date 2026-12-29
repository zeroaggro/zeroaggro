package store

import (
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/api"
)

// statusAt returns the status of sink id at now.
func statusAt(t *testing.T, s *Store, id string, now time.Time) api.SinkStatus {
	t.Helper()
	return must(s.SinkStatuses(ctx, now))[id]
}

func TestSinkStatusRules(t *testing.T) {
	at := func(d time.Duration) *time.Time { u := t0.Add(d); return &u }
	type step struct {
		after time.Duration
		kind  api.SinkErrorKind
		hold  time.Duration
	}
	for _, tc := range []struct {
		name            string
		steps           []step
		delivered, held *time.Time
		failed          *time.Time
		kind            api.SinkErrorKind
	}{
		{"nothing yet", nil, nil, nil, nil, ""},
		{"a success", []step{{0, api.SinkOK, 0}}, at(0), nil, nil, ""},
		{"a repeated success is throttled", []step{{0, api.SinkOK, 0}, {59 * time.Second, api.SinkOK, 0}}, at(0), nil, nil, ""},
		{"until the stamp is a minute old", []step{{0, api.SinkOK, 0}, {time.Minute, api.SinkOK, 0}}, at(time.Minute), nil, nil, ""},
		{"a failure after a success is written at once", []step{{0, api.SinkOK, 0}, {time.Second, api.SinkTimeout, 0}},
			at(0), nil, at(time.Second), api.SinkTimeout},
		{"another kind too", []step{{0, api.SinkTimeout, 0}, {time.Second, api.SinkUnreachable, 0}, {2 * time.Second, api.SinkUnreachable, 0}},
			nil, nil, at(time.Second), api.SinkUnreachable},
		{"a success after a failure keeps the failure", []step{{0, api.SinkOK, 0}, {time.Second, api.SinkTimeout, 0}, {2 * time.Second, api.SinkOK, 0}},
			at(2 * time.Second), nil, at(time.Second), api.SinkTimeout},
		{"a 429 holds", []step{{0, api.SinkRateLimited, time.Hour}}, nil, at(time.Hour), at(0), api.SinkRateLimited},
		{"a hold only moves forward", []step{{0, api.SinkRateLimited, time.Hour}, {time.Second, api.SinkRateLimited, time.Minute}},
			nil, at(time.Hour), at(0), api.SinkRateLimited},
		{"a later success ends it", []step{{0, api.SinkRateLimited, time.Hour}, {time.Second, api.SinkOK, 0}},
			at(time.Second), nil, at(0), api.SinkRateLimited},
		{"an expired hold is not shown", []step{{0, api.SinkRateLimited, time.Minute}}, nil, nil, at(0), api.SinkRateLimited},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStore(t)
			for _, st := range tc.steps {
				o := SinkOutcome{At: t0.Add(st.after), Kind: st.kind}
				if st.hold > 0 {
					o.HeldUntil = o.At.Add(st.hold)
				}
				if err := s.RecordSinkOutcome(ctx, "ntfy:a", o); err != nil {
					t.Fatal(err)
				}
			}
			got := statusAt(t, s, "ntfy:a", t0.Add(2*time.Minute))
			same := func(a, b *time.Time) bool { return a == nil && b == nil || a != nil && b != nil && a.Equal(*b) }
			var failed *time.Time
			var kind api.SinkErrorKind
			if e := got.LastError; e != nil {
				failed, kind = &e.At, e.Kind
			}
			if !same(got.LastDeliveredAt, tc.delivered) || !same(got.HeldUntil, tc.held) || !same(failed, tc.failed) || kind != tc.kind {
				t.Fatalf("status %+v (error %+v)", got, got.LastError)
			}
		})
	}
}

// Only a known kind is stored (never free text), and a kind of a newer
// relay reads as unreachable.
func TestSinkStatusKinds(t *testing.T) {
	s := newStore(t)
	if err := s.RecordSinkOutcome(ctx, "ntfy:a", SinkOutcome{At: t0, Kind: "dial tcp 10.0.0.5: refused"}); err == nil {
		t.Fatal("free text was accepted")
	}
	if err := s.RecordSinkOutcome(ctx, "ntfy:a", SinkOutcome{At: t0, Kind: api.SinkTimeout}); err != nil {
		t.Fatal(err)
	}
	must(s.db.Exec(`UPDATE sink_status SET last_error_kind = 'from_the_future'`))
	if e := statusAt(t, s, "ntfy:a", t0).LastError; e == nil || e.Kind != api.SinkUnreachable {
		t.Fatalf("error %+v", e)
	}
}

// A removed or retargeted sink starts without a status.
func TestRetainSinksForgetsStatus(t *testing.T) {
	s := newStore(t)
	all := []SinkTarget{{ID: "ntfy:kept", Fingerprint: "1"}, {ID: "ntfy:moved", Fingerprint: "1"}, {ID: "ntfy:removed", Fingerprint: "1"}}
	must(s.RetainSinks(ctx, all))
	for _, x := range all {
		if err := s.RecordSinkOutcome(ctx, x.ID, SinkOutcome{At: t0, Kind: api.SinkOK}); err != nil {
			t.Fatal(err)
		}
	}
	must(s.RetainSinks(ctx, []SinkTarget{{ID: "ntfy:kept", Fingerprint: "1"}, {ID: "ntfy:moved", Fingerprint: "2"}}))
	got := must(s.SinkStatuses(ctx, t0))
	if len(got) != 1 || got["ntfy:kept"].LastDeliveredAt == nil {
		t.Fatalf("statuses %+v", got)
	}
}
