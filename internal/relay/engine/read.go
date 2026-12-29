package engine

import (
	"context"
	"errors"

	"github.com/zeroaggro/zeroaggro/internal/relay/store"
	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// ErrNotFound is returned by the read methods for an unknown project or
// node.
var ErrNotFound = errors.New("engine: not found")

// The read methods answer the ADR 0003 read API at the current time. Each
// project-scoped one takes the {p} path value and returns ErrNotFound for
// any project but the relay's own.

// Projects lists the relay's single project, with role owner.
func (e *Engine) Projects() api.ProjectsResponse {
	return api.ProjectsResponse{Projects: []api.Project{{ID: e.cfg.ProjectID, Name: e.cfg.ProjectName, Role: api.RoleOwner}}}
}

func (e *Engine) checkProject(p string) error {
	if protocol.ProjectID(p) != e.cfg.ProjectID {
		return ErrNotFound
	}
	return nil
}

// Issues answers GET /api/v1/projects/{p}/issues: open issues, then the
// resolved occurrences still within the resolved retention.
func (e *Engine) Issues(ctx context.Context, p string, q api.IssueQuery) (api.IssuesResponse, error) {
	if err := e.checkProject(p); err != nil {
		return api.IssuesResponse{}, err
	}
	now := e.clock()
	is, err := e.st.ListIssues(ctx, q, now.Add(-e.cfg.Retention.Resolved))
	return api.IssuesResponse{Issues: is}, err
}

func (e *Engine) nodeAgents() []store.NodeAgent {
	out := make([]store.NodeAgent, 0, len(e.cfg.Agents))
	for _, a := range e.cfg.Agents {
		out = append(out, store.NodeAgent{ID: a.ID, Name: a.Name})
	}
	return out
}

// Nodes answers GET /api/v1/projects/{p}/nodes: every configured agent.
func (e *Engine) Nodes(ctx context.Context, p string) (api.NodesResponse, error) {
	if err := e.checkProject(p); err != nil {
		return api.NodesResponse{}, err
	}
	nodes, err := e.st.Nodes(ctx, e.nodeAgents(), e.clock())
	return api.NodesResponse{Nodes: nodes}, err
}

// NodeMetrics answers GET /api/v1/projects/{p}/nodes/{node}/metrics; an
// agent that is not configured is ErrNotFound.
func (e *Engine) NodeMetrics(ctx context.Context, p, node string, q api.WindowQuery) (api.MetricsResponse, error) {
	if err := e.checkProject(p); err != nil {
		return api.MetricsResponse{}, err
	}
	if _, ok := e.cfg.Agent(protocol.AgentID(node)); !ok {
		return api.MetricsResponse{}, ErrNotFound
	}
	return e.st.NodeMetrics(ctx, protocol.AgentID(node), q, e.clock())
}

// Sources answers GET /api/v1/projects/{p}/sources.
func (e *Engine) Sources(ctx context.Context, p string) (api.SourcesResponse, error) {
	if err := e.checkProject(p); err != nil {
		return api.SourcesResponse{}, err
	}
	src, err := e.st.ListSources(ctx)
	return api.SourcesResponse{Sources: src}, err
}

// Homepage answers GET /api/v1/homepage.
func (e *Engine) Homepage(ctx context.Context, limit int) (api.Homepage, error) {
	return e.st.Homepage(ctx, limit, e.clock())
}
