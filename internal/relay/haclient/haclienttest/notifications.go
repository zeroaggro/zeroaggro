package haclienttest

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"

	"github.com/coder/websocket"
)

// SubscribeNotifications is the command type that subscribes to the
// persistent notifications.
const SubscribeNotifications = "persistent_notification/subscribe"

// notificationSet is persistent notifications by ID, as events carry them.
type notificationSet map[string]map[string]any

// notifications is the server's persistent notification state with its
// open connections and subscriptions. Events are sent under mu, so every
// subscriber sees the changes in order.
type notifications struct {
	mu    sync.Mutex
	seq   int
	byID  notificationSet
	conns map[*websocket.Conn]int // the subscription's command id, 0 = none
}

// join registers a connection; the returned func removes it.
func (n *notifications) join(c *websocket.Conn) (leave func()) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.conns == nil {
		n.conns = map[*websocket.Conn]int{}
	}
	n.conns[c] = 0
	return func() {
		n.mu.Lock()
		defer n.mu.Unlock()
		delete(n.conns, c)
	}
}

func writeEvent(ctx context.Context, c *websocket.Conn, id int, typ string, set notificationSet) {
	if set == nil {
		set = notificationSet{}
	}
	b, _ := json.Marshal(map[string]any{"id": id, "type": "event", "event": map[string]any{"type": typ, "notifications": set}})
	_ = c.Write(ctx, websocket.MessageText, b)
}

// subscribe answers the subscribe command id on c, then sends the current
// set, like Home Assistant.
func (n *notifications) subscribe(ctx context.Context, c *websocket.Conn, id int) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.conns[c] = id
	res, _ := json.Marshal(map[string]any{"id": id, "type": "result", "success": true, "result": nil})
	_ = c.Write(ctx, websocket.MessageText, res)
	writeEvent(ctx, c, id, "current", n.byID)
}

// publish sends a change to every subscriber. The caller holds mu.
func (n *notifications) publish(ctx context.Context, typ string, set notificationSet) {
	for c, id := range n.conns {
		if id != 0 {
			writeEvent(ctx, c, id, typ, set)
		}
	}
}

// serviceCalled applies a successful persistent_notification service call.
func (n *notifications) serviceCalled(ctx context.Context, cmd Command) {
	var d map[string]string
	if cmd.Domain != "persistent_notification" || json.Unmarshal(cmd.ServiceData, &d) != nil {
		return
	}
	switch id := d["notification_id"]; cmd.Service {
	case "create":
		n.create(ctx, id, d["title"], d["message"])
	case "dismiss":
		n.dismiss(ctx, id)
	}
}

func (n *notifications) create(ctx context.Context, id, title, message string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	typ := "added"
	if n.byID[id] != nil {
		typ = "updated"
	}
	if n.byID == nil {
		n.byID = notificationSet{}
	}
	n.seq++
	// Every create gets its own creation time, also under the same ID.
	n.byID[id] = map[string]any{"notification_id": id, "title": title, "message": message,
		"created_at": fmt.Sprintf("2026-12-13T12:00:00.%06d+00:00", n.seq)}
	n.publish(ctx, typ, notificationSet{id: n.byID[id]})
}

func (n *notifications) dismiss(ctx context.Context, id string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	old := n.byID[id]
	if old == nil {
		return // Home Assistant ignores an unknown ID
	}
	delete(n.byID, id)
	n.publish(ctx, "removed", notificationSet{id: old})
}

// Notifications returns the IDs of the persistent notifications shown
// now, sorted.
func (s *Server) Notifications() []string {
	s.notifications.mu.Lock()
	defer s.notifications.mu.Unlock()
	out := []string{}
	for id := range s.notifications.byID {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

// Notify creates a notification that is not the client's (another
// integration's).
func (s *Server) Notify(id string) { s.notifications.create(s.ctx, id, "Other", "Not ours") }

// DismissByUser removes a notification as a user does in the frontend.
func (s *Server) DismissByUser(id string) { s.notifications.dismiss(s.ctx, id) }

// Subscribers counts the open notification subscriptions.
func (s *Server) Subscribers() int {
	s.notifications.mu.Lock()
	defer s.notifications.mu.Unlock()
	n := 0
	for _, id := range s.notifications.conns {
		if id != 0 {
			n++
		}
	}
	return n
}

// Restart loses every notification without an event and drops every
// connection, like a Home Assistant restart.
func (s *Server) Restart() { s.disconnect(true) }

// DropConnections drops every connection and keeps the notifications, like
// a network failure.
func (s *Server) DropConnections() { s.disconnect(false) }

func (s *Server) disconnect(lose bool) {
	s.notifications.mu.Lock()
	defer s.notifications.mu.Unlock()
	if lose {
		s.notifications.byID = nil
	}
	for c := range s.notifications.conns {
		s.notifications.conns[c] = 0 // no longer a subscriber, whatever the close takes
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			_ = c.CloseNow()
		}()
	}
}
