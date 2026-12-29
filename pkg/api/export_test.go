package api_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// The export schema: field names, [] for empty lists, null for unset
// nullable fields, UTC times.
func TestAccountExportJSON(t *testing.T) {
	cet := time.FixedZone("CET", 3600)
	at := time.Date(2026, 12, 12, 13, 0, 0, 0, cet)
	got := mustJSON(t, api.AccountExport{
		ExportVersion: api.ExportVersion,
		ExportedAt:    at,
		User:          api.ExportUser{ID: "usr_1", Email: "a@example.com", EmailVerified: true, CreatedAt: at},
		Projects:      []api.ExportProject{{ID: "prj_1", Name: "P", PlanTier: "free", CreatedAt: at, MemberCount: 2}},
	})
	for _, want := range []string{
		`"export_version":1`, `"exported_at":"2026-12-12T12:00:00Z"`,
		`"user":{"id":"usr_1","email":"a@example.com","email_verified":true,"created_at":"2026-12-12T12:00:00Z"}`,
		`"memberships":[]`, `"invitations":[]`,
		`"projects":[{"id":"prj_1","name":"P","plan_tier":"free","created_at":"2026-12-12T12:00:00Z","member_count":2,` +
			`"agents":[],"sources":[],"issues":[],"sinks":[],"metrics":[],"metrics_5m":[],"metrics_1h":[],` +
			`"metrics_truncated":false,"metrics_5m_truncated":false,"metrics_1h_truncated":false}]`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in %s", want, got)
		}
	}

	cases := []struct {
		v    any
		want []string
	}{
		{api.ExportMembership{ProjectID: "prj_1", ProjectName: "P", Role: api.RoleEditor, JoinedAt: at, Owned: true},
			[]string{`{"project_id":"prj_1","project_name":"P","role":"editor","joined_at":"2026-12-12T12:00:00Z","owned":true}`}},
		{api.ExportInvitation{ID: "inv_1", ProjectID: "prj_1", ProjectName: "P", Role: api.RoleViewer, ExpiresAt: at},
			[]string{`{"id":"inv_1","project_id":"prj_1","project_name":"P","role":"viewer","expires_at":"2026-12-12T12:00:00Z"}`}},
		{api.ExportAgent{ID: "agt_1", Name: "n", Status: "pending", CreatedAt: at},
			[]string{`"interval_sec":null`, `"first_seen_at":null`, `"last_seen_at":null`, `"capabilities":null`, `"created_at":"2026-12-12T12:00:00Z"`}},
		{api.ExportSource{ID: "s", Type: "cpu", Config: json.RawMessage(`{}`), CreatedAt: at},
			[]string{`"agent_id":null`, `"config":{}`, `"interval_sec":null`, `"enabled":false`, `"auto_claimed":false`}},
		{api.ExportSink{ID: "telegram:-1", Type: "telegram", CreatedAt: at, Telegram: &api.ExportTelegram{ChatID: -1, BotToken: "••••abcd"}},
			[]string{`"route_tags":[]`, `"quiet_hours":null`, `"telegram":{"chat_id":-1,"bot_token":"••••abcd"}`}},
		{api.ExportMetric{SourceID: "s", MetricName: "cpu", Time: at, Value: 1.5},
			[]string{`{"source_id":"s","metric_name":"cpu","time":"2026-12-12T12:00:00Z","value":1.5}`}},
		{api.ExportRollup{SourceID: "s", MetricName: "cpu", Bucket: at, Min: 1, Max: 2.5, Sum: 7, Count: 4},
			[]string{`{"source_id":"s","metric_name":"cpu","bucket":"2026-12-12T12:00:00Z","min":1,"max":2.5,"sum":7,"count":4}`}},
	}
	for _, c := range cases {
		got := mustJSON(t, c.v)
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%T: missing %s in %s", c.v, w, got)
			}
		}
	}
}

func exportFixture() api.AccountExport {
	at := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	resolved := at.Add(time.Hour)
	agent := protocol.AgentID("agt_1")
	return api.AccountExport{
		ExportVersion: api.ExportVersion,
		ExportedAt:    at,
		User:          api.ExportUser{ID: "usr_1", Email: "a@example.com", EmailVerified: true, CreatedAt: at},
		Memberships: []api.ExportMembership{
			{ProjectID: "prj_1", ProjectName: "Mine", Role: api.RoleOwner, JoinedAt: at, Owned: true},
			{ProjectID: "prj_2", ProjectName: "Theirs", Role: api.RoleViewer, JoinedAt: at},
		},
		Invitations: []api.ExportInvitation{{ID: "inv_1", ProjectID: "prj_3", ProjectName: "X", Role: api.RoleEditor, ExpiresAt: at}},
		Projects: []api.ExportProject{
			{
				ID: "prj_1", Name: "Mine", PlanTier: "free", CreatedAt: at, MemberCount: 2,
				Agents:  []api.ExportAgent{{ID: agent, Name: "a", Status: "online", Capabilities: json.RawMessage(`{"x":1}`), CreatedAt: at}},
				Sources: []api.ExportSource{{ID: "s1", AgentID: &agent, Type: "cpu", Config: json.RawMessage(`{}`), Enabled: true, CreatedAt: at}},
				Issues: []protocol.Issue{
					{ID: "prj_1:s1:k", ProjectID: "prj_1", SourceID: "s1", StableKey: "k", Severity: protocol.SeverityWarn, Title: "t",
						RouteTags: []string{}, Status: protocol.StatusResolved, FirstSeenAt: at, LastSeenAt: at, ResolvedAt: &resolved},
				},
				Metrics: []api.ExportMetric{
					{SourceID: "s1", MetricName: "cpu", Time: at, Value: 1},
					{SourceID: "s1", MetricName: "cpu", Time: resolved, Value: 2},
				},
				Metrics5m: []api.ExportRollup{{SourceID: "s1", MetricName: "cpu", Bucket: at, Min: 1, Max: 1, Sum: 1, Count: 1}},
				Metrics1h: []api.ExportRollup{
					{SourceID: "s1", MetricName: "cpu", Bucket: at, Min: 1, Max: 2, Sum: 3, Count: 2},
					{SourceID: "s1", MetricName: "mem", Bucket: at, Min: 0.5, Max: 0.5, Sum: 0.5, Count: 1},
				},
				MetricsTruncated:   true,
				Metrics1hTruncated: true,
			},
			{ID: "prj_5", Name: "Rollups only", PlanTier: "trial", CreatedAt: at, MemberCount: 1,
				Metrics1h:          []api.ExportRollup{{SourceID: "s1", MetricName: "cpu", Bucket: at, Min: 1, Max: 2, Sum: 3, Count: 2}},
				Metrics5mTruncated: true},
			{ID: "prj_4", Name: "Empty", PlanTier: "free", CreatedAt: at, MemberCount: 1,
				Sinks: []api.ExportSink{{ID: "telegram:-1", Type: "telegram", Name: "Ops", RouteTags: []string{"ops"}, Enabled: true, MinSeverity: protocol.SeverityWarn,
					Telegram: &api.ExportTelegram{ChatID: -1, BotToken: "••••"}, CreatedAt: at}}},
		},
	}
}

// streamExport writes e through an ExportStream.
func streamExport(t *testing.T, e api.AccountExport) []byte {
	t.Helper()
	var buf bytes.Buffer
	s := api.NewExportStream(&buf)
	head := e
	head.Projects = nil
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.Begin(head))
	for _, p := range e.Projects {
		hp := api.ExportProject{ID: p.ID, Name: p.Name, PlanTier: p.PlanTier, CreatedAt: p.CreatedAt, MemberCount: p.MemberCount}
		must(s.BeginProject(hp))
		for _, a := range p.Agents {
			must(s.Agent(a))
		}
		for _, x := range p.Sources {
			must(s.Source(x))
		}
		for _, x := range p.Issues {
			must(s.Issue(x))
		}
		for _, x := range p.Sinks {
			must(s.Sink(x))
		}
		for _, x := range p.Metrics {
			must(s.Metric(x))
		}
		for _, x := range p.Metrics5m {
			must(s.Rollup5m(x))
		}
		for _, x := range p.Metrics1h {
			must(s.Rollup1h(x))
		}
		must(s.EndProjectTruncation(api.ExportTruncation{Metrics: p.MetricsTruncated, Metrics5m: p.Metrics5mTruncated, Metrics1h: p.Metrics1hTruncated}))
	}
	must(s.End())
	return buf.Bytes()
}

// The stream writes exactly what json.Marshal of the whole document
// writes, so the hand-written framing cannot drift from the DTOs.
func TestExportStreamMatchesMarshal(t *testing.T) {
	for _, e := range []api.AccountExport{
		exportFixture(),
		{ExportVersion: api.ExportVersion, User: api.ExportUser{ID: "usr_1"}}, // no projects
	} {
		got := streamExport(t, e)
		want, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(bytes.TrimSpace(got), want) {
			t.Fatalf("stream\n%s\nmarshal\n%s", got, want)
		}
		var back api.AccountExport
		if err := json.Unmarshal(got, &back); err != nil {
			t.Fatal(err)
		}
		if mustJSON(t, back) != string(want) {
			t.Fatalf("round trip\n%s\nwant\n%s", mustJSON(t, back), want)
		}
	}
}

// EndProject(bool) keeps its meaning: the metrics_truncated flag, the
// rollup flags false.
func TestExportStreamEndProjectBool(t *testing.T) {
	var buf bytes.Buffer
	s := api.NewExportStream(&buf)
	for _, err := range []error{
		s.Begin(api.AccountExport{ExportVersion: api.ExportVersion}),
		s.BeginProject(api.ExportProject{}),
		s.EndProject(true),
		s.End(),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	var back api.AccountExport
	if err := json.Unmarshal(buf.Bytes(), &back); err != nil {
		t.Fatal(err)
	}
	if p := back.Projects[0]; !p.MetricsTruncated || p.Metrics5mTruncated || p.Metrics1hTruncated {
		t.Fatalf("flags %t %t %t, want true false false", p.MetricsTruncated, p.Metrics5mTruncated, p.Metrics1hTruncated)
	}
}

func TestExportStreamOrder(t *testing.T) {
	at := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	cases := map[string]func(s *api.ExportStream) error{
		"project before begin": func(s *api.ExportStream) error { return s.BeginProject(api.ExportProject{}) },
		"end before begin":     func(s *api.ExportStream) error { return s.End() },
		"agent outside project": func(s *api.ExportStream) error {
			_ = s.Begin(api.AccountExport{})
			return s.Agent(api.ExportAgent{})
		},
		"agent after source": func(s *api.ExportStream) error {
			_ = s.Begin(api.AccountExport{})
			_ = s.BeginProject(api.ExportProject{})
			_ = s.Source(api.ExportSource{Config: json.RawMessage(`{}`)})
			return s.Agent(api.ExportAgent{})
		},
		"end inside project": func(s *api.ExportStream) error {
			_ = s.Begin(api.AccountExport{})
			_ = s.BeginProject(api.ExportProject{})
			return s.End()
		},
		"twice begun": func(s *api.ExportStream) error {
			_ = s.Begin(api.AccountExport{})
			return s.Begin(api.AccountExport{})
		},
		"head with projects": func(s *api.ExportStream) error {
			return s.Begin(api.AccountExport{Projects: []api.ExportProject{{}}})
		},
		"project with metrics": func(s *api.ExportStream) error {
			_ = s.Begin(api.AccountExport{})
			return s.BeginProject(api.ExportProject{Metrics: []api.ExportMetric{{Time: at}}})
		},
		"project with rollups": func(s *api.ExportStream) error {
			_ = s.Begin(api.AccountExport{})
			return s.BeginProject(api.ExportProject{Metrics1h: []api.ExportRollup{{Bucket: at}}})
		},
		"project truncated up front": func(s *api.ExportStream) error {
			_ = s.Begin(api.AccountExport{})
			return s.BeginProject(api.ExportProject{Metrics5mTruncated: true})
		},
		"5m after 1h": func(s *api.ExportStream) error {
			_ = s.Begin(api.AccountExport{})
			_ = s.BeginProject(api.ExportProject{})
			_ = s.Rollup1h(api.ExportRollup{})
			return s.Rollup5m(api.ExportRollup{})
		},
		"sample after 5m": func(s *api.ExportStream) error {
			_ = s.Begin(api.AccountExport{})
			_ = s.BeginProject(api.ExportProject{})
			_ = s.Rollup5m(api.ExportRollup{})
			return s.Metric(api.ExportMetric{})
		},
		"rollup outside project": func(s *api.ExportStream) error {
			_ = s.Begin(api.AccountExport{})
			return s.Rollup1h(api.ExportRollup{})
		},
		"metric after end": func(s *api.ExportStream) error {
			_ = s.Begin(api.AccountExport{})
			_ = s.End()
			return s.Metric(api.ExportMetric{})
		},
	}
	for name, run := range cases {
		if err := run(api.NewExportStream(&bytes.Buffer{})); !errors.Is(err, api.ErrExportOrder) {
			t.Errorf("%s: err %v, want ErrExportOrder", name, err)
		}
	}
}

// A stream that stops before End is not a valid document.
func TestExportStreamUnfinishedIsInvalid(t *testing.T) {
	full := streamExport(t, exportFixture())
	var buf bytes.Buffer
	s := api.NewExportStream(&buf)
	e := exportFixture()
	head := e
	head.Projects = nil
	if err := s.Begin(head); err != nil {
		t.Fatal(err)
	}
	if err := s.BeginProject(api.ExportProject{ID: "prj_1"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Metric(e.Projects[0].Metrics[0]); err != nil {
		t.Fatal(err)
	}
	if json.Valid(buf.Bytes()) {
		t.Fatalf("unfinished stream is valid JSON: %s", buf.Bytes())
	}
	if !json.Valid(full) {
		t.Fatalf("finished stream is invalid: %s", full)
	}
}

type failWriter struct{ err error }

func (w failWriter) Write([]byte) (int, error) { return 0, w.err }

// A failed write is sticky: every later call returns it.
func TestExportStreamWriteErrorSticks(t *testing.T) {
	boom := errors.New("boom")
	s := api.NewExportStream(failWriter{boom})
	if err := s.Begin(api.AccountExport{}); !errors.Is(err, boom) {
		t.Fatalf("Begin: %v", err)
	}
	if err := s.End(); !errors.Is(err, boom) {
		t.Fatalf("End after failure: %v", err)
	}
}
