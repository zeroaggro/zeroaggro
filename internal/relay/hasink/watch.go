package hasink

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/haclient"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
)

// Home Assistant keeps persistent notifications in memory only, so a
// restart loses them without a word. Watch keeps one subscription to them
// open. A dismissal is an event on it; a restart only drops the
// connection. What the first message after a reconnect shows then decides:
//
//   - A notification seen before the drop that is still there (same ID and
//     creation time, anyone's) proves that Home Assistant did not restart.
//     Standing notifications that are missing were dismissed meanwhile.
//   - Otherwise it restarted, and every standing notification that is
//     missing is lost, except those seen being dismissed.
//
// On the first connection of a process there is nothing to compare with
// (the relay and Home Assistant often restart together, with their host).
// Then a standing notification that this process did not create itself
// proves that Home Assistant kept them; without one they all count as lost.
// A user who dismissed every one of them sees them once more after a relay
// restart: showing an open issue again beats hiding it.

// Delays before Watch reconnects.
const (
	DefaultReconnectDelay = time.Second
	MaxReconnectDelay     = time.Minute
	// RefusedReconnectDelay follows an answer that a retry will not change
	// soon: the token or the subscription was refused. Home Assistant counts
	// (and may ban for) failed logins.
	RefusedReconnectDelay = 15 * time.Minute
)

// Watch follows Home Assistant's persistent notifications until ctx ends,
// reconnecting as needed. standing returns the messages that should be
// shown now. onLost is called whenever a (re)connection leaves messages in
// Lost; pass each to Refresh. Both run on Watch's goroutine.
func (s *Sink) Watch(ctx context.Context, standing func(context.Context) ([]sink.MessageID, error), onLost func()) {
	delay := s.reconnect
	var logged haclient.Kind // the last failure logged, "" after a session
	for {
		started := time.Now()
		connected := false
		err := s.client.WatchNotifications(ctx, s.timeout, func(c haclient.NotificationChange) error {
			if c.Type != haclient.NotificationsCurrent {
				s.seen.changed(c)
				return nil
			}
			msgs, err := standing(ctx)
			if err != nil {
				return err
			}
			connected, logged = true, ""
			if n := s.seen.connected(c.CreatedAt, notificationIDs(msgs)); n > 0 {
				s.log.Info("home_assistant: notifications were lost in a restart; re-creating them", "sink", s.id, "count", n)
				onLost()
			}
			return nil
		})
		s.seen.disconnected()
		if ctx.Err() != nil {
			return
		}
		var he *haclient.Error
		if !errors.As(err, &he) {
			s.log.Error("home_assistant: could not compare the notifications", "sink", s.id, "err", err)
		} else if !connected && he.Kind != logged {
			logged = he.Kind
			s.log.Warn("home_assistant: cannot watch the notifications; until then a restart's losses are not noticed",
				"sink", s.id, "kind", string(he.Kind))
		}
		// Only a session that lasted resets the delay, so a connection that
		// keeps dropping does not turn into a tight loop.
		if connected && time.Since(started) > MaxReconnectDelay {
			delay = s.reconnect
		}
		wait := delay
		if he != nil && (he.Kind == haclient.KindAuth || he.Code != "") {
			wait = RefusedReconnectDelay
		}
		delay = min(2*delay, MaxReconnectDelay)
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

// Lost returns the messages that a Home Assistant restart lost and that
// were not re-created since, sorted; none while Watch is not connected (a
// call would likely fail, and the next connection compares again).
func (s *Sink) Lost() []sink.MessageID {
	s.seen.mu.Lock()
	defer s.seen.mu.Unlock()
	if !s.seen.live {
		return nil
	}
	var out []sink.MessageID
	for id := range s.seen.lost {
		out = append(out, messageID(id))
	}
	slices.Sort(out)
	return out
}

// notificationIDs returns the notification IDs of msgs, without malformed
// ones (sink.Refresh re-posts those).
func notificationIDs(msgs []sink.MessageID) []string {
	var out []string
	for _, m := range msgs {
		if id, err := checkMessageID(m); err == nil {
			out = append(out, id)
		}
	}
	return out
}

type idSet map[string]struct{}

func (s idSet) has(id string) bool { _, ok := s[id]; return ok }

// observed is what Watch knows about Home Assistant's notifications. The
// zero value is ready to use.
type observed struct {
	mu sync.Mutex
	// live: a subscription is open and compared.
	live bool
	// present maps every notification last seen (anyone's) to its creation
	// time; nil until the first connection.
	present map[string]string
	// made are the notifications this process created before the first
	// connection: they do not prove that Home Assistant kept older ones.
	made idSet
	// dismissed are our notifications that were seen to be gone without a
	// restart; they stay away until their issue's next update.
	dismissed idSet
	lost      idSet
}

// connected compares the current notifications (creation time by ID) with
// what was seen before and what should be standing (see the comment at the
// top), and returns how many are lost now.
func (o *observed) connected(current map[string]string, standing []string) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	kept := false
	if o.present != nil {
		for id, created := range o.present {
			if now, ok := current[id]; ok && now == created {
				kept = true
				break
			}
		}
	} else {
		kept = slices.ContainsFunc(standing, func(id string) bool {
			_, ok := current[id]
			return ok && !o.made.has(id)
		})
	}
	dismissed, lost := idSet{}, idSet{}
	for _, id := range standing {
		if _, ok := current[id]; ok {
			continue
		}
		if o.dismissed.has(id) || (kept && !o.lost.has(id)) {
			dismissed[id] = struct{}{}
		} else {
			lost[id] = struct{}{}
		}
	}
	o.live, o.present, o.made, o.dismissed, o.lost = true, current, nil, dismissed, lost
	return len(lost)
}

// changed applies a change event.
func (o *observed) changed(c haclient.NotificationChange) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.live {
		return // no current set to apply it to
	}
	for id, created := range c.CreatedAt {
		if c.Type == haclient.NotificationsRemoved {
			delete(o.present, id)
			if strings.HasPrefix(id, idPrefix) {
				o.dismissed[id] = struct{}{}
			}
			continue
		}
		o.present[id] = created
		delete(o.dismissed, id)
		delete(o.lost, id)
	}
}

func (o *observed) disconnected() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.live = false
}

// creating notes that a create of id is about to be sent.
func (o *observed) creating(id string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.present != nil {
		return
	}
	if o.made == nil {
		o.made = idSet{}
	}
	o.made[id] = struct{}{}
}

// created notes that id was (re-)created. That ends a dismissal too; Watch
// may not be connected to see the event.
func (o *observed) created(id string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.dismissed, id)
	delete(o.lost, id)
}

// resolved notes that id was dismissed because its issue is over.
func (o *observed) resolved(id string) { o.created(id) }

func (o *observed) isLost(id string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.lost.has(id)
}
