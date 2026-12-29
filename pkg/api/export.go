package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// Account data export (DSGVO "Download my data", cloud GET
// /api/v1/me/export, issue #54). The relay has no accounts and does not
// serve it.
//
// AccountExport is the document's schema: decode a download into it. The
// cloud never builds one in memory; it writes the same JSON piece by piece
// through an ExportStream, so an export of any size streams. The encoding
// rules of the package apply: lists are [] when empty, times are RFC 3339
// in UTC, nullable fields are null.
//
// The document holds only the exporting user's own data: their profile,
// their memberships, the pending invitations addressed to them and, for
// every project they own (billing owner and still a member), the
// project's data. It never holds another user's email or ID: an owned
// project lists a member count, not its members.

// ExportVersion is the schema version of AccountExport. A change that
// renames, removes or retypes a field takes a new version; adding a field
// does not.
const ExportVersion = 1

// AccountExport is the body of GET /api/v1/me/export.
type AccountExport struct {
	ExportVersion int                `json:"export_version"`
	ExportedAt    time.Time          `json:"exported_at"`
	User          ExportUser         `json:"user"`
	Memberships   []ExportMembership `json:"memberships"`
	// Invitations are the pending invitations addressed to the user's
	// verified address; they never name the inviter.
	Invitations []ExportInvitation `json:"invitations"`
	// Passkeys are the user's passkeys (cloud ADR 0016): metadata only,
	// never the credential ID, public key or WebAuthn user handle.
	Passkeys []ExportPasskey `json:"passkeys"`
	// Projects are the projects the user owns, with their data.
	Projects []ExportProject `json:"projects"`
}

// MarshalJSON encodes the lists as [] when empty and times in UTC.
func (e AccountExport) MarshalJSON() ([]byte, error) {
	type plain AccountExport
	p := plain(e)
	p.ExportedAt = p.ExportedAt.UTC()
	p.Memberships, p.Invitations, p.Projects = nonNil(p.Memberships), nonNil(p.Invitations), nonNil(p.Projects)
	p.Passkeys = nonNil(p.Passkeys)
	return json.Marshal(p)
}

// ExportUser is the exporting user's profile.
type ExportUser struct {
	ID            string    `json:"id"`
	Email         string    `json:"email"`
	EmailVerified bool      `json:"email_verified"`
	CreatedAt     time.Time `json:"created_at"`
}

// MarshalJSON encodes CreatedAt in UTC.
func (u ExportUser) MarshalJSON() ([]byte, error) {
	type plain ExportUser
	p := plain(u)
	p.CreatedAt = p.CreatedAt.UTC()
	return json.Marshal(p)
}

// ExportMembership is one project the user is a member of. Owned is true
// when the user is the project's billing owner; only owned projects have
// their data in AccountExport.Projects.
type ExportMembership struct {
	ProjectID   protocol.ProjectID `json:"project_id"`
	ProjectName string             `json:"project_name"`
	Role        Role               `json:"role"`
	JoinedAt    time.Time          `json:"joined_at"`
	Owned       bool               `json:"owned"`
}

// MarshalJSON encodes JoinedAt in UTC.
func (m ExportMembership) MarshalJSON() ([]byte, error) {
	type plain ExportMembership
	p := plain(m)
	p.JoinedAt = p.JoinedAt.UTC()
	return json.Marshal(p)
}

// ExportInvitation is a pending invitation addressed to the user.
type ExportInvitation struct {
	ID          string             `json:"id"`
	ProjectID   protocol.ProjectID `json:"project_id"`
	ProjectName string             `json:"project_name"`
	Role        Role               `json:"role"`
	ExpiresAt   time.Time          `json:"expires_at"`
}

// MarshalJSON encodes ExpiresAt in UTC.
func (i ExportInvitation) MarshalJSON() ([]byte, error) {
	type plain ExportInvitation
	p := plain(i)
	p.ExpiresAt = p.ExpiresAt.UTC()
	return json.Marshal(p)
}

// ExportPasskey is one of the user's passkeys. Label is the user's own
// name for it; LastUsedAt is null until its first sign-in.
type ExportPasskey struct {
	ID             string     `json:"id"`
	Label          string     `json:"label"`
	Icon           string     `json:"icon"`
	CreatedAt      time.Time  `json:"created_at"`
	LastUsedAt     *time.Time `json:"last_used_at"`
	BackupEligible bool       `json:"backup_eligible"`
	BackupState    bool       `json:"backup_state"`
}

// MarshalJSON encodes the times in UTC.
func (k ExportPasskey) MarshalJSON() ([]byte, error) {
	type plain ExportPasskey
	p := plain(k)
	p.CreatedAt = p.CreatedAt.UTC()
	if p.LastUsedAt != nil {
		t := p.LastUsedAt.UTC()
		p.LastUsedAt = &t
	}
	return json.Marshal(p)
}

// ExportProject is one owned project with everything stored under it.
type ExportProject struct {
	ID        protocol.ProjectID `json:"id"`
	Name      string             `json:"name"`
	PlanTier  string             `json:"plan_tier"`
	CreatedAt time.Time          `json:"created_at"`
	// MemberCount counts every member, the user included.
	MemberCount int            `json:"member_count"`
	Agents      []ExportAgent  `json:"agents"`
	Sources     []ExportSource `json:"sources"`
	// Issues are every occurrence, open and resolved.
	Issues  []protocol.Issue `json:"issues"`
	Sinks   []ExportSink     `json:"sinks"`
	Metrics []ExportMetric   `json:"metrics"`
	// Metrics5m and Metrics1h are the stored 5-minute and 1-hour rollups
	// of the metrics (ADR 0012), in the same order.
	Metrics5m []ExportRollup `json:"metrics_5m"`
	Metrics1h []ExportRollup `json:"metrics_1h"`
	// MetricsTruncated: the project has metric samples the export left out
	// because the export reached its metrics cap; Metrics5mTruncated and
	// Metrics1hTruncated the same for the rollups. Samples and rollups
	// share the cap.
	MetricsTruncated   bool `json:"metrics_truncated"`
	Metrics5mTruncated bool `json:"metrics_5m_truncated"`
	Metrics1hTruncated bool `json:"metrics_1h_truncated"`
}

// MarshalJSON encodes the lists as [] when empty and times in UTC.
func (p ExportProject) MarshalJSON() ([]byte, error) {
	type plain ExportProject
	q := plain(p)
	q.CreatedAt = q.CreatedAt.UTC()
	q.Agents, q.Sources, q.Issues = nonNil(q.Agents), nonNil(q.Sources), nonNil(q.Issues)
	q.Sinks, q.Metrics = nonNil(q.Sinks), nonNil(q.Metrics)
	q.Metrics5m, q.Metrics1h = nonNil(q.Metrics5m), nonNil(q.Metrics1h)
	return json.Marshal(q)
}

// ExportAgent is an agent of the project. Its token is never exported, not
// even hashed.
type ExportAgent struct {
	ID   protocol.AgentID `json:"id"`
	Name string           `json:"name"`
	// Kind is "agent" or "relay" (a home relay that reports to the cloud).
	Kind         string     `json:"kind"`
	Status       string     `json:"status"`
	IntervalSec  *int32     `json:"interval_sec"`
	FirstSeenAt  *time.Time `json:"first_seen_at"`
	LastSeenAt   *time.Time `json:"last_seen_at"`
	Hostname     string     `json:"hostname"`
	AgentVersion string     `json:"agent_version"`
	OS           string     `json:"os"`
	Arch         string     `json:"arch"`
	// Capabilities is the JSON object the agent last reported.
	Capabilities json.RawMessage `json:"capabilities"`
	// Collectors is the collector summary a relay last reported; omitted
	// when there is none.
	Collectors []protocol.CollectorHealth `json:"collectors,omitempty"`
	CreatedAt  time.Time                  `json:"created_at"`
}

// MarshalJSON encodes times in UTC.
func (a ExportAgent) MarshalJSON() ([]byte, error) {
	type plain ExportAgent
	p := plain(a)
	p.FirstSeenAt, p.LastSeenAt, p.CreatedAt = utcPtr(p.FirstSeenAt), utcPtr(p.LastSeenAt), p.CreatedAt.UTC()
	return json.Marshal(p)
}

// ExportSource is a source of the project.
type ExportSource struct {
	ID          protocol.SourceID `json:"id"`
	AgentID     *protocol.AgentID `json:"agent_id"`
	Type        string            `json:"type"`
	Config      json.RawMessage   `json:"config"`
	IntervalSec *int32            `json:"interval_sec"`
	Enabled     bool              `json:"enabled"`
	AutoClaimed bool              `json:"auto_claimed"`
	CreatedAt   time.Time         `json:"created_at"`
}

// MarshalJSON encodes CreatedAt in UTC.
func (s ExportSource) MarshalJSON() ([]byte, error) {
	type plain ExportSource
	p := plain(s)
	p.CreatedAt = p.CreatedAt.UTC()
	return json.Marshal(p)
}

// ExportSink is a notification channel of the project. Its secret config
// is redacted as in the sinks API.
type ExportSink struct {
	ID        string   `json:"id"`
	Type      string   `json:"type"`
	Name      string   `json:"name"`
	RouteTags []string `json:"route_tags"`
	Enabled   bool     `json:"enabled"`
	// MinSeverity is the lowest issue severity the sink receives.
	MinSeverity protocol.Severity `json:"min_severity"`
	// QuietHours is the stored quiet-hours JSON, null when unset.
	QuietHours json.RawMessage `json:"quiet_hours"`
	// Exactly one kind block is set, the one of Type.
	Telegram  *ExportTelegram   `json:"telegram,omitempty"`
	Webhook   *WebhookSinkInfo  `json:"webhook,omitempty"`
	Email     *EmailSinkInfo    `json:"email,omitempty"`
	Ntfy      *NtfySinkInfo     `json:"ntfy,omitempty"`
	Gotify    *GotifySinkInfo   `json:"gotify,omitempty"`
	Pushover  *PushoverSinkInfo `json:"pushover,omitempty"`
	CreatedAt time.Time         `json:"created_at"`
}

// MarshalJSON encodes RouteTags as [] when empty, QuietHours as null when
// unset and CreatedAt in UTC.
func (s ExportSink) MarshalJSON() ([]byte, error) {
	type plain ExportSink
	p := plain(s)
	p.RouteTags, p.CreatedAt = nonNil(p.RouteTags), p.CreatedAt.UTC()
	if len(p.QuietHours) == 0 {
		p.QuietHours = json.RawMessage("null")
	}
	return json.Marshal(p)
}

// ExportTelegram is the shown part of a Telegram sink's config.
type ExportTelegram struct {
	ChatID int64 `json:"chat_id"`
	// BotToken is redacted: a mask plus at most the token's last 4
	// characters, "" if the stored config could not be decrypted.
	BotToken string `json:"bot_token"`
}

// ExportMetric is one metric sample.
type ExportMetric struct {
	SourceID   protocol.SourceID `json:"source_id"`
	MetricName string            `json:"metric_name"`
	Time       time.Time         `json:"time"`
	Value      float64           `json:"value"`
}

// MarshalJSON encodes Time in UTC.
func (m ExportMetric) MarshalJSON() ([]byte, error) {
	type plain ExportMetric
	p := plain(m)
	p.Time = p.Time.UTC()
	return json.Marshal(p)
}

// ExportRollup is one rollup bucket of a metric: the minimum, maximum,
// sum and count of its samples in [Bucket, Bucket + the tier's width).
// Sum / Count is the bucket's average.
type ExportRollup struct {
	SourceID   protocol.SourceID `json:"source_id"`
	MetricName string            `json:"metric_name"`
	Bucket     time.Time         `json:"bucket"`
	Min        float64           `json:"min"`
	Max        float64           `json:"max"`
	Sum        float64           `json:"sum"`
	Count      int               `json:"count"`
}

// MarshalJSON encodes Bucket in UTC.
func (r ExportRollup) MarshalJSON() ([]byte, error) {
	type plain ExportRollup
	p := plain(r)
	p.Bucket = p.Bucket.UTC()
	return json.Marshal(p)
}

// ExportTruncation is what the metrics cap left out of a project
// (ExportProject's *Truncated flags).
type ExportTruncation struct {
	Metrics, Metrics5m, Metrics1h bool
}

// ErrExportOrder: an ExportStream call came out of order (see
// ExportStream). It is a programming error, never the client's.
var ErrExportOrder = errors.New("api: export stream call out of order")

// exportSection is where an ExportStream is in the document.
type exportSection int

const (
	sectionStart    exportSection = iota // nothing written
	sectionProjects                      // inside "projects", between projects
	sectionProject                       // a project's head written, no list open
	sectionAgents
	sectionSources
	sectionIssues
	sectionSinks
	sectionMetrics
	sectionMetrics5m
	sectionMetrics1h
	sectionDone // the closing brace is written
)

// projectLists are a project's lists in document order, from sectionAgents.
var projectLists = [...]string{"agents", "sources", "issues", "sinks", "metrics", "metrics_5m", "metrics_1h"}

// ExportStream writes an AccountExport document piece by piece, so the
// whole export never sits in memory. The calls must come in document
// order:
//
//	Begin(head)
//	for each project:
//	    BeginProject(project)
//	    Agent* Source* Issue* Sink* Metric* Rollup5m* Rollup1h*
//	                                          (each kind in this order)
//	    EndProjectTruncation(truncation)   (or EndProject(metricsTruncated))
//	End()
//
// A kind with no element encodes as []. A call out of order fails with
// ErrExportOrder and writes nothing. Until End the output is not valid
// JSON, so a stream that stops early (an error mid-export) never reads as
// a complete document. ExportStream does not buffer; give it a buffered
// writer. Not safe for concurrent use.
type ExportStream struct {
	w       io.Writer
	section exportSection
	// first: no element written yet in the open list.
	first bool
	err   error
}

// NewExportStream returns a stream writing to w.
func NewExportStream(w io.Writer) *ExportStream { return &ExportStream{w: w} }

// Begin writes the document head: head's fields up to the opening of
// "projects". head.Projects must be empty (projects are streamed); the
// lists of head encode as [] when empty.
func (s *ExportStream) Begin(head AccountExport) error {
	if s.section != sectionStart || len(head.Projects) > 0 {
		return s.order("Begin")
	}
	b, err := json.Marshal(head)
	if err != nil {
		return s.fail(err)
	}
	// The head encodes as {...,"projects":[]}: keep it up to the "[".
	const tail = `]}`
	if len(b) < len(tail) || string(b[len(b)-len(tail):]) != tail {
		return s.fail(fmt.Errorf("api: export head does not end with the projects list: %s", b))
	}
	s.section, s.first = sectionProjects, true
	return s.write(b[:len(b)-len(tail)])
}

// BeginProject writes a project's head. p's lists must be empty and its
// truncation flags false: they are streamed (Agent...Rollup1h,
// EndProjectTruncation).
func (s *ExportStream) BeginProject(p ExportProject) error {
	if s.section != sectionProjects ||
		len(p.Agents)+len(p.Sources)+len(p.Issues)+len(p.Sinks)+len(p.Metrics)+len(p.Metrics5m)+len(p.Metrics1h) > 0 ||
		p.MetricsTruncated || p.Metrics5mTruncated || p.Metrics1hTruncated {
		return s.order("BeginProject")
	}
	b, err := json.Marshal(struct {
		ID          protocol.ProjectID `json:"id"`
		Name        string             `json:"name"`
		PlanTier    string             `json:"plan_tier"`
		CreatedAt   time.Time          `json:"created_at"`
		MemberCount int                `json:"member_count"`
	}{p.ID, p.Name, p.PlanTier, p.CreatedAt.UTC(), p.MemberCount})
	if err != nil {
		return s.fail(err)
	}
	if err := s.write(s.comma(), b[:len(b)-1]); err != nil { // without the "}"
		return err
	}
	s.section = sectionProject
	return nil
}

// Agent writes one agent of the current project.
func (s *ExportStream) Agent(a ExportAgent) error { return s.element(sectionAgents, a) }

// Source writes one source of the current project.
func (s *ExportStream) Source(src ExportSource) error { return s.element(sectionSources, src) }

// Issue writes one issue occurrence of the current project, with its
// times in UTC.
func (s *ExportStream) Issue(is protocol.Issue) error {
	is.FirstSeenAt, is.LastSeenAt, is.ResolvedAt = is.FirstSeenAt.UTC(), is.LastSeenAt.UTC(), utcPtr(is.ResolvedAt)
	return s.element(sectionIssues, is)
}

// Sink writes one sink of the current project.
func (s *ExportStream) Sink(snk ExportSink) error { return s.element(sectionSinks, snk) }

// Metric writes one metric sample of the current project.
func (s *ExportStream) Metric(m ExportMetric) error { return s.element(sectionMetrics, m) }

// Rollup5m writes one 5-minute rollup bucket of the current project.
func (s *ExportStream) Rollup5m(r ExportRollup) error { return s.element(sectionMetrics5m, r) }

// Rollup1h writes one 1-hour rollup bucket of the current project.
func (s *ExportStream) Rollup1h(r ExportRollup) error { return s.element(sectionMetrics1h, r) }

// EndProject closes the current project with its metrics_truncated flag
// (the rollup flags false). EndProjectTruncation sets all three.
func (s *ExportStream) EndProject(metricsTruncated bool) error {
	return s.EndProjectTruncation(ExportTruncation{Metrics: metricsTruncated})
}

// EndProjectTruncation closes the current project with its truncation
// flags.
func (s *ExportStream) EndProjectTruncation(t ExportTruncation) error {
	if s.section < sectionProject || s.section > sectionMetrics1h {
		return s.order("EndProject")
	}
	if err := s.openThrough(sectionMetrics1h); err != nil {
		return err
	}
	if err := s.write([]byte(fmt.Sprintf(`],"metrics_truncated":%t,"metrics_5m_truncated":%t,"metrics_1h_truncated":%t}`,
		t.Metrics, t.Metrics5m, t.Metrics1h))); err != nil {
		return err
	}
	s.section, s.first = sectionProjects, false
	return nil
}

// End closes the projects list and the document.
func (s *ExportStream) End() error {
	if s.section != sectionProjects {
		return s.order("End")
	}
	if err := s.write([]byte("]}\n")); err != nil {
		return err
	}
	s.section = sectionDone
	return nil
}

// element writes v into the list of section, closing earlier lists and
// opening the ones up to section first.
func (s *ExportStream) element(section exportSection, v any) error {
	if s.section < sectionProject || s.section > section {
		return s.order(projectLists[section-sectionAgents])
	}
	b, err := json.Marshal(v)
	if err != nil {
		return s.fail(err)
	}
	if err := s.openThrough(section); err != nil {
		return err
	}
	if err := s.write(s.comma(), b); err != nil {
		return err
	}
	s.first = false
	return nil
}

// openThrough closes the open list and opens every list up to and
// including section; the ones it skips stay empty.
func (s *ExportStream) openThrough(section exportSection) error {
	for s.section < section {
		var b []byte
		if s.section >= sectionAgents {
			b = append(b, ']')
		}
		s.section++
		b = append(b, `,"`+projectLists[s.section-sectionAgents]+`":[`...)
		if err := s.write(b); err != nil {
			return err
		}
		s.first = true
	}
	return nil
}

// comma is the separator before the next element of the open list.
func (s *ExportStream) comma() []byte {
	if s.first {
		return nil
	}
	return []byte{','}
}

func (s *ExportStream) write(parts ...[]byte) error {
	if s.err != nil {
		return s.err
	}
	for _, p := range parts {
		if _, err := s.w.Write(p); err != nil {
			return s.fail(err)
		}
	}
	return nil
}

// fail makes err sticky: after a failed write the document is broken, and
// every later call returns the first error.
func (s *ExportStream) fail(err error) error {
	if s.err == nil {
		s.err = err
	}
	return s.err
}

func (s *ExportStream) order(call string) error {
	if s.err != nil {
		return s.err
	}
	return fmt.Errorf("%w: %s", ErrExportOrder, call)
}
