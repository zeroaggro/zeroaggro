package haclient_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/haclient"
	"github.com/zeroaggro/zeroaggro/internal/relay/haclient/haclienttest"
)

// The subscription reports the current notifications, then every change,
// each create with a new creation time, and outlives the timeout that
// bounds connecting.
func TestWatchNotifications(t *testing.T) {
	f := haclienttest.New(t, true)
	f.Notify("old")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const timeout = 2 * time.Second
	changes := make(chan haclient.NotificationChange, 10)
	done := make(chan error, 1)
	go func() {
		done <- haclient.New(compile(t, f.Config(), token)).WatchNotifications(ctx, timeout, func(c haclient.NotificationChange) error {
			changes <- c
			return nil
		})
	}()
	next := func(want haclient.NotificationChangeType, ids ...string) haclient.NotificationChange {
		t.Helper()
		select {
		case c := <-changes:
			var got []string
			for id, at := range c.CreatedAt {
				if at == "" {
					t.Fatalf("%s: no creation time", id)
				}
				got = append(got, id)
			}
			if slices.Sort(got); c.Type != want || !slices.Equal(got, ids) {
				t.Fatalf("change %+v, want %s of %q", c, want, ids)
			}
			return c
		case err := <-done:
			t.Fatalf("the watch ended: %v", err)
		case <-time.After(10 * time.Second):
			t.Fatalf("no %s", want)
		}
		panic("unreachable")
	}
	next(haclient.NotificationsCurrent, "old")
	f.Notify("a")
	added := next(haclient.NotificationsAdded, "a")
	time.Sleep(timeout + 200*time.Millisecond)
	f.Notify("a")
	updated := next(haclient.NotificationsUpdated, "a")
	if added.CreatedAt["a"] == updated.CreatedAt["a"] {
		t.Fatal("a second create kept the creation time")
	}
	f.DismissByUser("old")
	next(haclient.NotificationsRemoved, "old")

	f.DropConnections()
	select {
	case err := <-done:
		wantErr(t, err, haclient.KindUnreachable, "persistent_notification/subscribe")
	case <-time.After(10 * time.Second):
		t.Fatal("the watch outlived its connection")
	}
}

func TestWatchNotificationsEnds(t *testing.T) {
	watch := func(f *haclienttest.Server, fn func(haclient.NotificationChange) error) error {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return haclient.New(compile(t, f.Config(), token)).WatchNotifications(ctx, 5*time.Second, fn)
	}
	ignore := func(haclient.NotificationChange) error { return nil }

	t.Run("fn's error", func(t *testing.T) {
		stop := errors.New("stop")
		if err := watch(haclienttest.New(t, false), func(haclient.NotificationChange) error { return stop }); err != stop {
			t.Fatalf("err %v", err)
		}
	})
	t.Run("refused", func(t *testing.T) {
		f := haclienttest.New(t, false)
		f.Update(func(b *haclienttest.Behavior) { b.Errors[haclienttest.SubscribeNotifications] = "unauthorized" })
		err := watch(f, ignore)
		var he *haclient.Error
		if !errors.As(err, &he) || he.Code != "unauthorized" || strings.Contains(fmt.Sprint(err), token) {
			t.Fatalf("err %v", err)
		}
	})
	t.Run("not an event", func(t *testing.T) {
		f := haclienttest.New(t, false)
		f.Update(func(b *haclienttest.Behavior) {
			b.Reply[haclienttest.SubscribeNotifications] = `[{"id":%d,"type":"result","success":true,"result":null},{"id":%d,"type":"pong"}]`
		})
		if err := watch(f, ignore); err == nil {
			t.Fatal("no error")
		}
	})
}
