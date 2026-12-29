package haclient

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/zeroaggro/zeroaggro/internal/relay/collector/collectortest"
)

// A quiet connection stays open as long as the server answers pings, and
// ends once it stops (a Home Assistant whose host died sends nothing, not
// even a close). haclienttest cannot be imported here.
func TestWatchNotificationsKeepAlive(t *testing.T) {
	for _, tc := range []struct {
		name  string
		alive bool
	}{{"answers", true}, {"dead", false}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				c, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer c.CloseNow()
				write := func(s string) { _ = c.Write(ctx, websocket.MessageText, []byte(s)) }
				write(`{"type":"auth_required"}`)
				_, _, _ = c.Read(ctx)
				write(`{"type":"auth_ok"}`)
				_, _, _ = c.Read(ctx)
				write(`{"id":1,"type":"result","success":true,"result":null}`)
				write(`{"id":1,"type":"event","event":{"type":"current","notifications":{}}}`)
				if tc.alive {
					_, _, _ = c.Read(ctx) // reading answers the pings
				}
				<-ctx.Done()
			}))
			defer srv.Close()
			defer cancel()
			s, err := Config{URL: srv.URL, AllowInsecureHTTP: true}.Compile(collectortest.Secret("tok"))
			if err != nil {
				t.Fatal(err)
			}
			c := New(s)
			c.pingEvery, c.pingTimeout = 20*time.Millisecond, 500*time.Millisecond
			current, done := make(chan struct{}), make(chan error, 1)
			go func() {
				done <- c.WatchNotifications(ctx, 10*time.Second, func(NotificationChange) error { close(current); return nil })
			}()
			select {
			case <-current:
			case err := <-done:
				t.Fatalf("the watch ended early: %v", err)
			}
			if tc.alive {
				select {
				case err := <-done:
					t.Fatalf("the watch ended although the server answers: %v", err)
				case <-time.After(1500 * time.Millisecond): // three ping timeouts
				}
				return
			}
			select {
			case err := <-done:
				var he *Error
				if !errors.As(err, &he) || he.Kind != KindUnreachable {
					t.Fatalf("err %v, want unreachable", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the watch hangs on a dead connection")
			}
		})
	}
}
