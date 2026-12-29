package hasink_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/haclient/haclienttest"
	"github.com/zeroaggro/zeroaggro/internal/relay/hasink"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
)

// watcher runs a sink's Watch and records, for each connection that lost
// messages, what Lost returned then.
type watcher struct {
	t    *testing.T
	stop func() // ends Watch and waits for it

	mu       sync.Mutex
	standing []sink.MessageID
	err      error // standing's next answer
	compared int   // connections that asked for the standing messages
	losses   [][]sink.MessageID
}

func newWatched(t *testing.T, f *haclienttest.Server, notify string, logs *bytes.Buffer) *hasink.Sink {
	t.Helper()
	s, err := hasink.New(hasink.Options{ID: "ha", Conn: conn(t, f), NotifyService: notify, Timeout: 5 * time.Second,
		Logger: slog.New(slog.NewTextHandler(logs, nil)), ReconnectDelay: 5 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func watch(t *testing.T, s *hasink.Sink, standing ...sink.MessageID) *watcher {
	return watchAfter(t, s, nil, standing...)
}

// watchAfter is watch with err as standing's first answer.
func watchAfter(t *testing.T, s *hasink.Sink, err error, standing ...sink.MessageID) *watcher {
	w := &watcher{t: t, standing: standing, err: err}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Watch(ctx, func(context.Context) ([]sink.MessageID, error) {
			w.mu.Lock()
			defer w.mu.Unlock()
			if err := w.err; err != nil {
				w.err = nil
				return nil, err
			}
			w.compared++
			return slices.Clone(w.standing), nil
		}, func() {
			lost := s.Lost()
			w.mu.Lock()
			defer w.mu.Unlock()
			w.losses = append(w.losses, lost)
		})
	}()
	w.stop = func() { cancel(); <-done }
	t.Cleanup(w.stop)
	return w
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !cond(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// connection waits for the n-th connection's comparison to begin.
func (w *watcher) connection(n int) {
	w.t.Helper()
	eventually(w.t, "a connection", func() bool { w.mu.Lock(); defer w.mu.Unlock(); return w.compared >= n })
}

// finish ends Watch, which completes a comparison that has begun, and
// checks the losses.
func (w *watcher) finish(want ...[]sink.MessageID) {
	w.t.Helper()
	w.stop()
	w.mu.Lock()
	defer w.mu.Unlock()
	if !slices.EqualFunc(w.losses, want, slices.Equal[[]sink.MessageID]) {
		w.t.Fatalf("losses %q, want %q", w.losses, want)
	}
}

// openN opens n issues and returns their messages, sorted.
func openN(t *testing.T, s *hasink.Sink, n int) []sink.MessageID {
	t.Helper()
	var out []sink.MessageID
	for i := range n {
		id, err := s.Open(ctx, numbered(i), false)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

func numbered(i int) protocol.Issue {
	is := issue(protocol.SeverityCritical)
	is.StableKey = protocol.StableKey("disk" + string(rune('a'+i)))
	return is
}

// A restart loses every standing notification. Refresh re-creates a lost
// one under its ID without a push, a resolve gives the other up, and a
// notification that is there is left alone.
func TestWatchRestart(t *testing.T) {
	f := haclienttest.New(t, false)
	s := newWatched(t, f, "notify.phone", &bytes.Buffer{})
	ids := openN(t, s, 2)
	w := watch(t, s, ids...)
	eventually(t, "the subscription", func() bool { return f.Subscribers() == 1 })
	w.connection(1)
	f.Notify("other")
	f.Restart()
	eventually(t, "the loss", func() bool { return slices.Equal(s.Lost(), ids) })

	before := len(calls(t, f))
	for range 2 { // the second one has nothing to do
		if got, err := s.Refresh(ctx, ids[0], time.Now(), numbered(0)); err != nil || got != ids[0] {
			t.Fatalf("refresh: %q %v", got, err)
		}
	}
	if got := services(calls(t, f)[before:]); !slices.Equal(got, []string{"persistent_notification.create"}) {
		t.Fatalf("calls of the refreshes: %q", got)
	}
	if got := f.Notifications(); len(got) != 1 || !strings.Contains(string(ids[0]), got[0]) {
		t.Fatalf("notifications %q, want %q", got, ids[0])
	}
	if got := s.Lost(); !slices.Equal(got, ids[1:]) {
		t.Fatalf("lost %q, want %q", got, ids[1:])
	}
	if err := s.Resolve(ctx, ids[1], resolved()); err != nil {
		t.Fatal(err)
	}
	if got := s.Lost(); len(got) != 0 {
		t.Fatalf("lost after the resolve: %q", got)
	}
	w.finish(ids)
}

// A network failure loses nothing: anything seen before that is still
// there proves it, and what is missing was dismissed meanwhile.
func TestWatchNetworkFailure(t *testing.T) {
	f := haclienttest.New(t, false)
	s := newWatched(t, f, "", &bytes.Buffer{})
	ids := openN(t, s, 2)
	w := watch(t, s, ids...)
	w.connection(1)
	eventually(t, "the subscription", func() bool { return f.Subscribers() == 1 })
	f.Update(func(b *haclienttest.Behavior) { b.UpgradeStatus = 503 })
	f.DropConnections()
	f.DismissByUser(f.Notifications()[0])
	f.Update(func(b *haclienttest.Behavior) { b.UpgradeStatus = 0 })
	w.connection(2)
	w.finish()
}

// A notification that was seen being dismissed stays away after a restart;
// the others are lost.
func TestWatchDismissalSurvivesRestart(t *testing.T) {
	f := haclienttest.New(t, false)
	s := newWatched(t, f, "", &bytes.Buffer{})
	ids := openN(t, s, 2)
	w := watch(t, s, ids...)
	w.connection(1)
	eventually(t, "the subscription", func() bool { return f.Subscribers() == 1 })
	f.DismissByUser(f.Notifications()[0]) // ids[0]: same order
	f.Restart()
	w.connection(2)
	w.finish(ids[1:])
}

// A dismissed notification that an update brought back while Watch was not
// connected (so its "added" event was missed) counts as shown again: a
// restart before the next connection loses it like the others.
func TestWatchUpdateEndsDismissal(t *testing.T) {
	f := haclienttest.New(t, false)
	s := newWatched(t, f, "", &bytes.Buffer{})
	ids := openN(t, s, 2)
	w := watch(t, s, ids...)
	w.connection(1)
	eventually(t, "the subscription", func() bool { return f.Subscribers() == 1 })
	f.DismissByUser(f.Notifications()[0]) // ids[0]: same order
	// The loss of the other one after a restart shows that the dismissal,
	// which came before it, was seen.
	f.Restart()
	w.connection(2)
	w.finish(ids[1:])

	if _, err := s.Update(ctx, ids[0], numbered(0), false); err != nil {
		t.Fatal(err)
	}
	f.Restart()
	w = watch(t, s, ids...)
	w.connection(1)
	w.finish(ids)
}

// On the first connection of a process a standing notification it did not
// create itself proves that Home Assistant kept them.
func TestWatchFirstConnection(t *testing.T) {
	previous := func(t *testing.T, f *haclienttest.Server) []sink.MessageID {
		return openN(t, newWatched(t, f, "", &bytes.Buffer{}), 2)
	}
	t.Run("all gone", func(t *testing.T) {
		f := haclienttest.New(t, false)
		ids := previous(t, f)
		f.Restart()
		f.Notify("other") // proves nothing: nobody knows since when
		w := watch(t, newWatched(t, f, "", &bytes.Buffer{}), ids...)
		w.connection(1)
		w.finish(ids)
	})
	t.Run("one kept", func(t *testing.T) {
		f := haclienttest.New(t, false)
		ids := previous(t, f)
		f.DismissByUser(f.Notifications()[0])
		w := watch(t, newWatched(t, f, "", &bytes.Buffer{}), ids...)
		w.connection(1)
		w.finish()
	})
	t.Run("only a new one there", func(t *testing.T) {
		f := haclienttest.New(t, false)
		ids := previous(t, f)
		f.Restart()
		s := newWatched(t, f, "", &bytes.Buffer{})
		is := numbered(0)
		is.StableKey = "new"
		id, err := s.Open(ctx, is, false)
		if err != nil {
			t.Fatal(err)
		}
		w := watch(t, s, append(slices.Clone(ids), id)...)
		w.connection(1)
		w.finish(ids)
	})
}

// A failing store only delays the comparison.
func TestWatchStandingError(t *testing.T) {
	f := haclienttest.New(t, false)
	ids := openN(t, newWatched(t, f, "", &bytes.Buffer{}), 1)
	f.Restart()
	s := newWatched(t, f, "", &bytes.Buffer{})
	w := watchAfter(t, s, errors.New("store: busy"), ids...)
	w.connection(1)
	w.finish(ids)
}

// A refused subscription is logged once, without Home Assistant's text,
// and not retried soon.
func TestWatchRefused(t *testing.T) {
	f := haclienttest.New(t, false)
	f.Update(func(b *haclienttest.Behavior) { b.Errors[haclienttest.SubscribeNotifications] = "unauthorized" })
	var logs bytes.Buffer
	w := watch(t, newWatched(t, f, "", &logs))
	eventually(t, "the attempt", func() bool { return len(f.Commands()) == 1 })
	time.Sleep(200 * time.Millisecond) // 40 reconnect delays
	w.finish()
	if n := len(f.Commands()); n != 1 {
		t.Fatalf("%d attempts", n)
	}
	l := logs.String()
	if strings.Count(l, "level=WARN") != 1 {
		t.Fatalf("log: %s", l)
	}
	for _, s := range serverTexts {
		if strings.Contains(l, s) {
			t.Fatalf("log leaks %q: %s", s, l)
		}
	}
}

// Open returns the notification's ID with its error exactly when the
// rollback failed too, because then the notification may be there.
func TestOpenReturnsWhatARollbackLeft(t *testing.T) {
	for _, refuse := range []bool{false, true} {
		f := haclienttest.New(t, false)
		f.Update(func(b *haclienttest.Behavior) {
			b.LoseReply["persistent_notification.create"] = true
			if refuse {
				b.ServiceErrors["persistent_notification.dismiss"] = "home_assistant_error"
			}
		})
		id, err := newWatched(t, f, "", &bytes.Buffer{}).Open(ctx, numbered(0), false)
		if err == nil || (id != "") != refuse || (len(f.Notifications()) == 1) != refuse {
			t.Fatalf("dismiss refused %v: id %q, err %v, shown %q", refuse, id, err, f.Notifications())
		}
	}
}
