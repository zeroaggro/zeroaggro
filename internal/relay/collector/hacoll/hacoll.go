// Package hacoll is the relay-local Home Assistant collector (issue #53,
// ADR 0006): it reads entity states, registries and repairs from Home
// Assistant's WebSocket API and turns "needs attention" states (unavailable
// entities, low batteries, leaks, repairs, pending updates) into standing
// issues. The long-lived access token never leaves the relay.
//
// # Behaviour
//
//   - One short-lived WebSocket connection per Collect: dial
//     <url>/api/websocket, authenticate, send the needed commands one after
//     another (ids from 1), close. No subscription: the engine pulls (ADR
//     0006 seam A).
//   - The first command is get_config: while Home Assistant is not
//     RUNNING (it serves the WebSocket API during startup, with integrations
//     still loading), the poll fails as unreachable and nothing reconciles.
//   - Otherwise only what the config needs is requested: get_states for
//     entity rules and presets; the entity and device registries plus the
//     area and/or label registry only when a selector, exclusion or template
//     uses areas or labels; repairs/list_issues only for the repairs preset
//     (depending on the Home Assistant version it may need an administrator
//     token; a refusal is an auth failure).
//   - An entity without a reading (unavailable, unknown or missing) does not
//     clear its issues: they are held (see evaluate).
//   - https with certificate verification (system roots or a pinned
//     ca_file); http only with allow_insecure_http. Redirects are never
//     followed.
//   - Each (rule, entity) pair is evaluated independently. for_sec delays
//     an issue until its condition held that long; the start times live in
//     the collector's State. The snapshot is the complete set; over
//     protocol.MaxObservationsPerSnapshot the most severe are kept plus one
//     overflow issue.
//
// Errors carry a collector.FailureKind and never contain the token or text
// from Home Assistant (only HTTP status codes and short error codes).
package hacoll

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/collector"
	"github.com/zeroaggro/zeroaggro/internal/relay/haclient"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// Collector is the Home Assistant collector. It implements
// collector.Collector.
type Collector struct {
	s         *Settings
	routeTags []string
	log       *slog.Logger
	ha        *haclient.Client
}

var _ collector.Collector = (*Collector)(nil)

// New returns a collector for s. routeTags are the default route tags of
// its issues (a rule's or preset's route_tags override them); log receives
// notices that carry no token (nil: slog.Default).
func New(s *Settings, routeTags []string, log *slog.Logger) *Collector {
	if log == nil {
		log = slog.Default()
	}
	tags := slices.Clone(routeTags)
	slices.Sort(tags)
	if len(tags) == 0 {
		tags = nil
	}
	return &Collector{s: s, routeTags: tags, log: log, ha: haclient.New(s.conn)}
}

// Collect implements collector.Collector.
func (c *Collector) Collect(ctx context.Context, now time.Time, prev collector.State) (collector.Result, error) {
	now = now.UTC().Truncate(time.Second)
	prevSt, ok := decodeState(prev)
	if !ok {
		c.log.Warn("home assistant collector: stored state is unusable; for_sec timers restart")
	}
	snap, err := c.fetch(ctx)
	if err != nil {
		return collector.Result{}, err
	}
	res := evaluate(c.s, snap, prevSt, now, c.routeTags)
	if res.omitted > 0 {
		c.log.Warn("home assistant collector: too many issues; kept the most severe",
			"total", res.total, "omitted", res.omitted, "limit", protocol.MaxObservationsPerSnapshot)
	}
	state, dropped, err := res.state.encodeCapped()
	if err != nil {
		return collector.Result{}, collector.Errorf(collector.KindProtocol, "encode state: %v", err)
	}
	if dropped > 0 {
		c.log.Warn("home assistant collector: too many for_sec timers; dropped the newest", "dropped", dropped,
			"limit_entries", MaxStateEntries, "limit_bytes", collector.MaxStateBytes)
	}
	return collector.Result{Issues: res.issues, State: state}, nil
}

// fetch reads what the config needs from Home Assistant.
func (c *Collector) fetch(ctx context.Context) (*snapshot, error) {
	var snap *snapshot
	err := c.ha.Do(ctx, func(conn *haclient.Conn) error {
		var err error
		snap, err = c.commands(ctx, conn)
		return err
	})
	if err != nil {
		return nil, collectorErr(err)
	}
	return snap, nil
}

func (c *Collector) commands(ctx context.Context, ws *haclient.Conn) (*snapshot, error) {
	// The first command is get_config: while Home Assistant is not
	// RUNNING, nothing else is read (see haclient.Conn.CheckRunning).
	if err := ws.CheckRunning(ctx); err != nil {
		return nil, err
	}

	n := c.s.needs
	snap := &snapshot{}
	if n.states {
		if err := ws.Command(ctx, "get_states", &snap.states); err != nil {
			return nil, err
		}
	}
	if n.registry() {
		var (
			ents   []haEntity
			devs   []haDevice
			areas  []haArea
			labels []haLabel
		)
		if err := ws.Command(ctx, "config/entity_registry/list", &ents); err != nil {
			return nil, err
		}
		if err := ws.Command(ctx, "config/device_registry/list", &devs); err != nil {
			return nil, err
		}
		if n.areas {
			if err := ws.Command(ctx, "config/area_registry/list", &areas); err != nil {
				return nil, err
			}
		}
		if n.labels {
			if err := ws.Command(ctx, "config/label_registry/list", &labels); err != nil {
				return nil, err
			}
		}
		snap.registry = newRegistry(ents, devs, areas, labels, n.areas, n.labels)
	}
	if n.repairs {
		var r struct {
			Issues *[]haRepair `json:"issues"`
		}
		if err := ws.Command(ctx, "repairs/list_issues", &r); err != nil {
			return nil, err
		}
		if r.Issues == nil {
			return nil, collector.Errorf(collector.KindProtocol, "repairs/list_issues: result has no issues list")
		}
		snap.repairs = *r.Issues
	}
	return snap, nil
}
