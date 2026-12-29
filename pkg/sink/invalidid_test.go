package sink_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/reconciler"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
	"github.com/zeroaggro/zeroaggro/pkg/sink/sinktest"
)

func invalidID() error { return fmt.Errorf("fake: %w %q", sink.ErrInvalidMessageID, "bad") }

func methods(f *sinktest.Fake) []string {
	var out []string
	for _, c := range f.Calls() {
		out = append(out, c.Method)
	}
	return out
}

// A stored ID the sink rejects as invalid counts as "no message": Deliver
// posts afresh instead of failing forever.
func TestDeliverInvalidPrev(t *testing.T) {
	ctx := context.Background()
	warn := issue()
	warn.Severity = protocol.SeverityWarn

	for _, tc := range []struct {
		name        string
		kind        reconciler.EventKind
		is          protocol.Issue
		notify      bool
		failMethod  string
		wantMethods []string
		wantID      sink.MessageID
		wantNotify  bool
	}{
		{"open skips leftover resolve", reconciler.EventOpen, warn, false, sinktest.MethodResolve,
			[]string{sinktest.MethodResolve, sinktest.MethodOpen}, "msg-1", false},
		{"update falls back to open", reconciler.EventUpdate, warn, false, sinktest.MethodUpdate,
			[]string{sinktest.MethodUpdate, sinktest.MethodOpen}, "msg-1", false},
		{"update fallback stays silent for a critical issue", reconciler.EventUpdate, issue(), false, sinktest.MethodUpdate,
			[]string{sinktest.MethodUpdate, sinktest.MethodOpen}, "msg-1", false},
		{"update fallback alerts when the event notifies", reconciler.EventUpdate, warn, true, sinktest.MethodUpdate,
			[]string{sinktest.MethodUpdate, sinktest.MethodOpen}, "msg-1", true},
		{"resolve is a no-op", reconciler.EventResolve, warn, false, sinktest.MethodResolve,
			[]string{sinktest.MethodResolve}, "", false},
	} {
		f := &sinktest.Fake{}
		f.FailNext(tc.failMethod, invalidID())
		got, err := sink.Deliver(ctx, f, reconciler.Event{Kind: tc.kind, Issue: tc.is, Notify: tc.notify}, "bad")
		if err != nil {
			t.Errorf("%s: err = %v", tc.name, err)
			continue
		}
		if got != tc.wantID {
			t.Errorf("%s: id = %q, want %q", tc.name, got, tc.wantID)
		}
		calls := f.Calls()
		if m := methods(f); fmt.Sprint(m) != fmt.Sprint(tc.wantMethods) {
			t.Errorf("%s: calls = %v, want %v", tc.name, m, tc.wantMethods)
		}
		if last := calls[len(calls)-1]; last.Method == sinktest.MethodOpen && last.Notify != tc.wantNotify {
			t.Errorf("%s: open notify = %v, want %v", tc.name, last.Notify, tc.wantNotify)
		}
	}
}

// If the fallback Open fails too, Deliver hands back prev and the Open's
// error, so the caller keeps its stored value and retries.
func TestDeliverInvalidPrevFallbackFails(t *testing.T) {
	boom := errors.New("down")
	f := &sinktest.Fake{}
	f.FailNext(sinktest.MethodUpdate, invalidID())
	f.FailNext(sinktest.MethodOpen, boom)
	got, err := sink.Deliver(context.Background(), f, reconciler.Event{Kind: reconciler.EventUpdate, Issue: issue()}, "bad")
	if !errors.Is(err, boom) || got != "bad" {
		t.Errorf("id %q err %v, want prev and the Open error", got, err)
	}
}

func TestRefresh(t *testing.T) {
	ctx := context.Background()
	posted := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)

	// Normal refresh passes through.
	f := &sinktest.Fake{RotateBefore: posted.Add(time.Hour)}
	if got, err := sink.Refresh(ctx, f, "keep", posted, issue()); err != nil || got != "msg-1" {
		t.Errorf("rotation: id %q err %v, want msg-1", got, err)
	}

	// An invalid stored ID is re-posted silently.
	f = &sinktest.Fake{}
	f.FailNext(sinktest.MethodRefresh, invalidID())
	got, err := sink.Refresh(ctx, f, "bad", posted, issue())
	if err != nil || got != "msg-1" {
		t.Fatalf("invalid ID: id %q err %v, want a fresh msg-1", got, err)
	}
	calls := f.Calls()
	if m := methods(f); fmt.Sprint(m) != fmt.Sprint([]string{sinktest.MethodRefresh, sinktest.MethodOpen}) || calls[1].Notify {
		t.Errorf("invalid ID: calls %v (notify %v), want Refresh then a silent Open", m, calls[len(calls)-1].Notify)
	}

	// Other errors keep the stored ID.
	boom := errors.New("down")
	f = &sinktest.Fake{}
	f.FailNext(sinktest.MethodRefresh, boom)
	if got, err := sink.Refresh(ctx, f, "keep", posted, issue()); !errors.Is(err, boom) || got != "keep" {
		t.Errorf("error: id %q err %v, want keep and the error", got, err)
	}
}
