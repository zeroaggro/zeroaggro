package haclient

import (
	"context"
	"encoding/json"
	"time"
)

// NotificationChangeType says what a NotificationChange reports.
type NotificationChangeType string

// The changes Home Assistant reports.
const (
	// NotificationsCurrent is the first change of a subscription: every
	// notification there is.
	NotificationsCurrent NotificationChangeType = "current"
	NotificationsAdded   NotificationChangeType = "added"
	NotificationsUpdated NotificationChangeType = "updated"
	NotificationsRemoved NotificationChangeType = "removed"
)

// NotificationChange is a change of Home Assistant's persistent
// notifications. Their texts are not decoded.
type NotificationChange struct {
	Type NotificationChangeType
	// CreatedAt maps the ID of each notification concerned to its creation
	// time as Home Assistant wrote it. A notification created again under
	// its ID has a new one. Never nil.
	CreatedAt map[string]string
}

// WatchNotifications subscribes to the persistent notifications and calls
// fn with the current ones and then with every change, until ctx ends, the
// connection fails or fn returns an error. timeout bounds connecting and
// subscribing. The error is never nil: an *Error, or fn's unchanged. Any
// user's token may subscribe (unlike to homeassistant_started events, which
// need an administrator's).
func (c *Client) WatchNotifications(ctx context.Context, timeout time.Duration, fn func(NotificationChange) error) error {
	const stage = "persistent_notification/subscribe"
	conn, id, err := func() (*Conn, int, error) {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		conn, err := c.connect(ctx)
		if err != nil {
			return nil, 0, err
		}
		env, err := conn.roundTrip(ctx, stage, func(id int) any {
			return struct {
				ID   int    `json:"id"`
				Type string `json:"type"`
			}{id, stage}
		})
		if err != nil {
			_ = conn.c.CloseNow()
			return nil, 0, err
		}
		return conn, *env.ID, nil
	}()
	if err != nil {
		return err
	}
	defer conn.c.CloseNow()
	pctx, stop := context.WithCancel(ctx)
	defer stop()
	go c.keepAlive(pctx, conn)
	for {
		env, err := conn.read(ctx, stage)
		if err != nil {
			return err
		}
		var ev struct {
			Type          NotificationChangeType `json:"type"`
			Notifications map[string]struct {
				CreatedAt LooseString `json:"created_at"`
			} `json:"notifications"`
		}
		if env.Type != "event" || env.ID == nil || *env.ID != id || json.Unmarshal(env.Event, &ev) != nil {
			return newErr(KindProtocol, stage, nil, "%s: unexpected message (type %s)", stage, safeCode(env.Type))
		}
		ch := NotificationChange{Type: ev.Type, CreatedAt: make(map[string]string, len(ev.Notifications))}
		for id, n := range ev.Notifications {
			ch.CreatedAt[id] = string(n.CreatedAt)
		}
		if err := fn(ch); err != nil {
			return err
		}
	}
}

// keepAlive pings conn until ctx ends and closes it when a ping gets no
// answer: a Home Assistant whose host died never closes the connection.
func (c *Client) keepAlive(ctx context.Context, conn *Conn) {
	t := time.NewTicker(c.pingEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		pctx, cancel := context.WithTimeout(ctx, c.pingTimeout)
		err := conn.c.Ping(pctx)
		cancel()
		if err != nil {
			_ = conn.c.CloseNow()
			return
		}
	}
}
