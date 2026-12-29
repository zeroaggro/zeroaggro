// Package api is the ZeroAggro read-API contract: the JSON DTOs the relay
// and the cloud serve to the SPA and to Homepage, the error envelope, and the
// pure helpers both receivers use so they compute the same answers (node
// status, metric windows and units, issue ordering, query parsing).
//
// The paths, auth, query parameters and every JSON shape are frozen in
// docs/adr/0003-read-api.md. The SPA mirrors these types in TypeScript.
//
// Encoding rules shared by every type here:
//
//   - slices always encode as [] (never null);
//   - times are RFC3339 in UTC;
//   - a nullable field is a pointer and encodes as null when unset.
package api

import (
	"encoding/json"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// Role is a project member's role.
type Role string

// Roles. The relay always answers RoleOwner for its single project.
const (
	RoleOwner  Role = "owner"
	RoleEditor Role = "editor"
	RoleViewer Role = "viewer"
)

// Project is one entry of GET /api/v1/projects.
type Project struct {
	ID   protocol.ProjectID `json:"id"`
	Name string             `json:"name"`
	Role Role               `json:"role"`
	// AllowedMetricRanges are the metrics ranges the server answers for
	// the project, shortest first. The relay and clouds before it omit it:
	// BaseRanges.
	AllowedMetricRanges []Range `json:"allowed_metric_ranges,omitempty"`
}

// ProjectsResponse is the body of GET /api/v1/projects.
type ProjectsResponse struct {
	Projects []Project `json:"projects"`
}

// MarshalJSON encodes Projects as [] when empty.
func (r ProjectsResponse) MarshalJSON() ([]byte, error) {
	type plain ProjectsResponse
	return json.Marshal(plain{Projects: nonNil(r.Projects)})
}

// IssuesResponse is the body of GET /api/v1/projects/{p}/issues. Issues are
// in IssueOrder: open first, then resolved. Rows are keyed by
// (id, first_seen_at), because a reopened issue keeps its id.
type IssuesResponse struct {
	Issues []protocol.Issue `json:"issues"`
}

// MarshalJSON encodes Issues as [] when empty.
func (r IssuesResponse) MarshalJSON() ([]byte, error) {
	type plain IssuesResponse
	return json.Marshal(plain{Issues: nonNil(r.Issues)})
}

// NodeStatus is the liveness of an agent, derived by NodeStatusAt.
type NodeStatus string

// Node statuses.
const (
	NodeOK        NodeStatus = "ok"
	NodeLate      NodeStatus = "late"
	NodeMissing   NodeStatus = "missing"
	NodeNeverSeen NodeStatus = "never_seen"
)

// LatestMetric is the newest sample of one (source, metric) of a node.
type LatestMetric struct {
	SourceID   protocol.SourceID `json:"source_id"`
	MetricName string            `json:"metric_name"`
	Time       time.Time         `json:"time"`
	Value      float64           `json:"value"`
}

// MarshalJSON encodes Time in UTC.
func (m LatestMetric) MarshalJSON() ([]byte, error) {
	type plain LatestMetric
	p := plain(m)
	p.Time = p.Time.UTC()
	return json.Marshal(p)
}

// Node is one agent (a configured agent on the relay, an agent token in the
// cloud) with its heartbeat state and a summary of its sources.
//
// A node that never sent a heartbeat has status never_seen and null
// interval_sec, first_seen_at, last_seen_at and next_due_at; hostname,
// agent_version, os and arch are "".
type Node struct {
	ID           protocol.AgentID   `json:"id"`
	ProjectID    protocol.ProjectID `json:"project_id"`
	Name         string             `json:"name"`
	Hostname     string             `json:"hostname"`
	AgentVersion string             `json:"agent_version"`
	OS           string             `json:"os"`
	Arch         string             `json:"arch"`
	IntervalSec  *int               `json:"interval_sec"`
	Status       NodeStatus         `json:"status"`
	FirstSeenAt  *time.Time         `json:"first_seen_at"`
	LastSeenAt   *time.Time         `json:"last_seen_at"`
	NextDueAt    *time.Time         `json:"next_due_at"`
	// OpenIssues counts the open issues of the node's sources, its
	// Dead-Man's-Switch source included.
	OpenIssues int `json:"open_issues"`
	// WorstSeverity is the highest severity among those open issues; null
	// when there are none.
	WorstSeverity *protocol.Severity `json:"worst_severity"`
	// Sources are the IDs bound to the agent, sorted.
	Sources []protocol.SourceID `json:"sources"`
	// Latest holds the newest sample per (source_id, metric_name), sorted
	// by source_id then metric_name.
	Latest []LatestMetric `json:"latest"`
	// Update is the update status of the node's last accepted heartbeat
	// (protocol.Heartbeat.Update, issue #115); omitted when it reported
	// none, before the first heartbeat, and when the stored value cannot
	// be read (protocol.DecodeStoredUpdateStatus). Additive (ADR 0003).
	Update *protocol.UpdateStatus `json:"update,omitempty"`
	// Kind is NodeKindRelay for a home relay that reports to the cloud
	// (issue #150) and omitted for an agent. Additive (ADR 0003).
	Kind NodeKind `json:"kind,omitempty"`
	// Collectors is the relay's last reported collector summary
	// (protocol.Heartbeat.Collectors); omitted when it reported none.
	// Additive (ADR 0003).
	Collectors []protocol.CollectorHealth `json:"collectors,omitempty"`
}

// NodeKind is what a node is. The empty value is an agent.
type NodeKind string

// NodeKindRelay marks a home relay that reports to the cloud.
const NodeKindRelay NodeKind = "relay"

// MarshalJSON encodes Sources and Latest as [] when empty and times in UTC.
func (n Node) MarshalJSON() ([]byte, error) {
	type plain Node
	p := plain(n)
	p.FirstSeenAt, p.LastSeenAt, p.NextDueAt = utcPtr(p.FirstSeenAt), utcPtr(p.LastSeenAt), utcPtr(p.NextDueAt)
	p.Sources = nonNil(p.Sources)
	p.Latest = nonNil(p.Latest)
	return json.Marshal(p)
}

// NodesResponse is the body of GET /api/v1/projects/{p}/nodes, sorted by
// node id.
type NodesResponse struct {
	Nodes []Node `json:"nodes"`
}

// MarshalJSON encodes Nodes as [] when empty.
func (r NodesResponse) MarshalJSON() ([]byte, error) {
	type plain NodesResponse
	return json.Marshal(plain{Nodes: nonNil(r.Nodes)})
}

// MetricSeries is one (source, metric) on the shared bucket axis of a
// MetricsResponse. Values has exactly MetricsResponse's bucket count; a nil
// entry (JSON null) is a bucket without samples, otherwise the average of
// the samples in the bucket.
type MetricSeries struct {
	SourceID   protocol.SourceID `json:"source_id"`
	MetricName string            `json:"metric_name"`
	// Unit is MetricUnit(MetricName).
	Unit   string     `json:"unit"`
	Values []*float64 `json:"values"`
}

// MarshalJSON encodes Values as [] when empty.
func (s MetricSeries) MarshalJSON() ([]byte, error) {
	type plain MetricSeries
	p := plain(s)
	p.Values = nonNil(p.Values)
	return json.Marshal(p)
}

// MetricsResponse is the body of
// GET /api/v1/projects/{p}/nodes/{node}/metrics. Bucket i covers
// [start_at + i*step_sec, start_at + (i+1)*step_sec). Series are sorted by
// source_id then metric_name.
type MetricsResponse struct {
	NodeID protocol.AgentID `json:"node_id"`
	// Range is the named range asked for; "" for an explicit window.
	Range   Range     `json:"range"`
	StartAt time.Time `json:"start_at"`
	StepSec int       `json:"step_sec"`
	// Resolution is the coarsest tier whose buckets fit the step (ResolutionOf;
	// always raw on the relay), BucketSec the width of the returned buckets,
	// the same as StepSec.
	Resolution Resolution     `json:"resolution"`
	BucketSec  int            `json:"bucket_sec"`
	Series     []MetricSeries `json:"series"`
}

// MarshalJSON encodes Series as [] when empty and StartAt in UTC.
func (r MetricsResponse) MarshalJSON() ([]byte, error) {
	type plain MetricsResponse
	p := plain(r)
	p.StartAt = p.StartAt.UTC()
	p.Series = nonNil(p.Series)
	return json.Marshal(p)
}

// Source is one entry of GET /api/v1/projects/{p}/sources.
type Source struct {
	ID      protocol.SourceID `json:"id"`
	AgentID protocol.AgentID  `json:"agent_id"`
	Enabled bool              `json:"enabled"`
	// ReceiverOwned is true for sources the receiver creates itself (the
	// Dead-Man's-Switch source, relay-local collector sources), never
	// claimed over ingest.
	ReceiverOwned bool      `json:"receiver_owned"`
	CreatedAt     time.Time `json:"created_at"`
}

// MarshalJSON encodes CreatedAt in UTC.
func (s Source) MarshalJSON() ([]byte, error) {
	type plain Source
	p := plain(s)
	p.CreatedAt = p.CreatedAt.UTC()
	return json.Marshal(p)
}

// SourcesResponse is the body of GET /api/v1/projects/{p}/sources, sorted
// by id.
type SourcesResponse struct {
	Sources []Source `json:"sources"`
}

// MarshalJSON encodes Sources as [] when empty.
func (r SourcesResponse) MarshalJSON() ([]byte, error) {
	type plain SourcesResponse
	return json.Marshal(plain{Sources: nonNil(r.Sources)})
}

// HomepageStatus summarizes whether anything is open.
type HomepageStatus string

// Homepage statuses.
const (
	HomepageZeroAggro HomepageStatus = "zero_aggro"
	HomepageAggro     HomepageStatus = "aggro"
)

// HomepageIssue is one entry of Homepage.Top.
type HomepageIssue struct {
	ID          string            `json:"id"`
	Severity    protocol.Severity `json:"severity"`
	Title       string            `json:"title"`
	SourceID    protocol.SourceID `json:"source_id"`
	URL         string            `json:"url"`
	FirstSeenAt time.Time         `json:"first_seen_at"`
}

// MarshalJSON encodes FirstSeenAt in UTC.
func (h HomepageIssue) MarshalJSON() ([]byte, error) {
	type plain HomepageIssue
	p := plain(h)
	p.FirstSeenAt = p.FirstSeenAt.UTC()
	return json.Marshal(p)
}

// Homepage is the body of GET /api/v1/homepage (relay only), built by
// BuildHomepage.
type Homepage struct {
	Status      HomepageStatus  `json:"status"`
	Open        int             `json:"open"`
	Critical    int             `json:"critical"`
	Warn        int             `json:"warn"`
	Info        int             `json:"info"`
	Top         []HomepageIssue `json:"top"`
	GeneratedAt time.Time       `json:"generated_at"`
}

// MarshalJSON encodes Top as [] when empty and GeneratedAt in UTC.
func (h Homepage) MarshalJSON() ([]byte, error) {
	type plain Homepage
	p := plain(h)
	p.GeneratedAt = p.GeneratedAt.UTC()
	p.Top = nonNil(p.Top)
	return json.Marshal(p)
}

// IngestAck is the 200 body of POST /api/v1/ingest and
// POST /api/v1/heartbeat.
type IngestAck struct {
	Accepted   bool      `json:"accepted"`
	ServerTime time.Time `json:"server_time"`
}

// MarshalJSON encodes ServerTime in UTC.
func (a IngestAck) MarshalJSON() ([]byte, error) {
	type plain IngestAck
	p := plain(a)
	p.ServerTime = p.ServerTime.UTC()
	return json.Marshal(p)
}

// utcPtr returns t in UTC, or nil for nil. It never modifies *t.
func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

// nonNil returns s, or an empty slice if s is nil, so it encodes as [].
func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
