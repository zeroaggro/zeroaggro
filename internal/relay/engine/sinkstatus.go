package engine

import (
	"context"
	"slices"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/store"
	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
)

// recordSuccess notes a successful call to sink id in its delivery status.
func (e *Engine) recordSuccess(ctx context.Context, id string, at time.Time) {
	e.recordOutcome(ctx, id, store.SinkOutcome{At: at, Kind: api.SinkOK})
}

// recordFailure notes a failed call to sink id: its kind only, never the
// error's text, and after a 429 how long the sink is held.
func (e *Engine) recordFailure(ctx context.Context, id string, err error, at time.Time) {
	o := store.SinkOutcome{At: at, Kind: sink.ErrorKindOf(err)}
	if o.Kind == api.SinkRateLimited {
		o.HeldUntil = at.Add(pauseFor(err))
	}
	e.recordOutcome(ctx, id, o)
}

// recordOutcome is best effort: the next call records the status again.
func (e *Engine) recordOutcome(ctx context.Context, id string, o store.SinkOutcome) {
	if err := e.st.RecordSinkOutcome(ctx, id, o); err != nil {
		e.log.Warn("could not record the sink status", "sink", id, "kind", o.Kind, "err", err)
	}
}

// Sinks answers GET /api/v1/projects/{p}/sinks: every configured sink with
// its delivery status, sorted by ID.
func (e *Engine) Sinks(ctx context.Context, p string) ([]api.RelaySink, error) {
	if err := e.checkProject(p); err != nil {
		return nil, err
	}
	status, err := e.st.SinkStatuses(ctx, e.clock())
	if err != nil {
		return nil, err
	}
	out := []api.RelaySink{}
	for _, spec := range sinkSpecs(e.cfg) {
		s := spec.view
		s.Status = status[spec.id]
		out = append(out, s)
	}
	return out, nil
}

// newRelaySink is the API's view of a sink, without its status.
func newRelaySink(id, typ, name string, r sink.Route) api.RelaySink {
	s := api.RelaySink{ID: id, Type: typ, Name: name, RouteTags: slices.Clone(r.Tags), MinSeverity: r.MinSeverity}
	if s.RouteTags == nil {
		s.RouteTags = []string{}
	}
	if s.MinSeverity == "" {
		s.MinSeverity = protocol.SeverityInfo
	}
	return s
}

// legacyTags returns the tags the legacy telegram block routes to chat.
func legacyTags(routes map[string]int64, chat int64) []string {
	var tags []string
	for tag, c := range routes {
		if c == chat {
			tags = append(tags, tag)
		}
	}
	slices.Sort(tags)
	return tags
}
