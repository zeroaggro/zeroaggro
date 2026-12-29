package sink_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/sink"
)

// blocked has only IsPermanent, like the cloud SSRF guard's BlockedError
// (which public/ cannot import).
type blocked struct{}

func (blocked) Error() string     { return "blocked" }
func (blocked) IsPermanent() bool { return true }

// down is an unavailable transport failure that wraps its cause.
type down struct{ err error }

func (e down) Error() string       { return "down: " + e.err.Error() }
func (e down) Unwrap() error       { return e.err }
func (e down) IsUnavailable() bool { return true }

// hold names a retry delay.
type hold time.Duration

func (hold) Error() string                       { return "hold" }
func (h hold) RetryDelay() (time.Duration, bool) { return time.Duration(h), true }

// gone claims IsTargetGone without being permanent.
type gone struct{ permanent bool }

func (gone) Error() string       { return "gone" }
func (g gone) IsPermanent() bool { return g.permanent }
func (gone) IsTargetGone() bool  { return true }

func TestClassifyGeneric(t *testing.T) {
	t.Run("a blocked target is permanent, also wrapped", func(t *testing.T) {
		err := fmt.Errorf("dial: %w", blocked{})
		if !sink.IsPermanent(err) || sink.IsUnavailable(err) || sink.IsTargetGone(err) {
			t.Fatalf("blocked: permanent %v unavailable %v gone %v", sink.IsPermanent(err), sink.IsUnavailable(err), sink.IsTargetGone(err))
		}
	})
	t.Run("a cancellation is never unavailable", func(t *testing.T) {
		if sink.IsUnavailable(down{context.Canceled}) {
			t.Fatal("cancelled call classed as unavailable")
		}
		if !sink.IsUnavailable(down{context.DeadlineExceeded}) {
			t.Fatal("timeout not unavailable")
		}
	})
	t.Run("a zero hold is none", func(t *testing.T) {
		if d, ok := sink.RetryAfter(hold(0)); ok || d != 0 {
			t.Fatalf("RetryAfter(0) = %v, %v", d, ok)
		}
		if d, ok := sink.RetryAfter(fmt.Errorf("x: %w", hold(time.Second))); !ok || d != time.Second {
			t.Fatalf("RetryAfter(1s) = %v, %v", d, ok)
		}
	})
	t.Run("target gone implies permanent", func(t *testing.T) {
		if sink.IsTargetGone(gone{permanent: false}) {
			t.Fatal("a temporary error classed as target gone")
		}
		if !sink.IsTargetGone(gone{permanent: true}) {
			t.Fatal("permanent gone not classed as target gone")
		}
	})
	t.Run("unclassified errors", func(t *testing.T) {
		for _, err := range []error{nil, errors.New("x"), context.Canceled, sink.ErrInvalidMessageID} {
			_, held := sink.RetryAfter(err)
			if sink.IsPermanent(err) || sink.IsUnavailable(err) || sink.IsRateLimited(err) || held || sink.IsTargetGone(err) {
				t.Errorf("%v is classified", err)
			}
		}
	})
}
