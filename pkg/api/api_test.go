package api_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal %T: %v", v, err)
	}
	return string(b)
}

func TestEmptySlicesEncodeAsArrays(t *testing.T) {
	cases := []struct {
		v    any
		want []string
	}{
		{api.ProjectsResponse{}, []string{`"projects":[]`}},
		{api.IssuesResponse{}, []string{`"issues":[]`}},
		{api.NodesResponse{}, []string{`"nodes":[]`}},
		{api.SourcesResponse{}, []string{`"sources":[]`}},
		{api.MetricsResponse{}, []string{`"series":[]`}},
		{api.MetricSeries{}, []string{`"values":[]`}},
		{api.Node{}, []string{`"sources":[]`, `"latest":[]`, `"interval_sec":null`, `"last_seen_at":null`, `"next_due_at":null`, `"worst_severity":null`}},
		{api.Homepage{}, []string{`"top":[]`}},
		{api.NodesResponse{Nodes: []api.Node{{}}}, []string{`"sources":[]`, `"latest":[]`}},
	}
	for _, c := range cases {
		got := mustJSON(t, c.v)
		if strings.Contains(got, "null]") || strings.Contains(got, ":null,\"latest\"") {
			t.Errorf("%T: unexpected null slice in %s", c.v, got)
		}
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%T: %s does not contain %s", c.v, got, w)
			}
		}
	}
}

func TestMetricSeriesNullBuckets(t *testing.T) {
	v := 1.5
	got := mustJSON(t, api.MetricSeries{SourceID: "s", MetricName: "cpu_percent", Unit: "percent", Values: []*float64{nil, &v, nil}})
	want := `{"source_id":"s","metric_name":"cpu_percent","unit":"percent","values":[null,1.5,null]}`
	if got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestErrorEnvelope(t *testing.T) {
	got := mustJSON(t, api.NewError(api.CodeInvalidQuery, "bad", "limit"))
	if want := `{"error":{"code":"invalid_query","message":"bad","field":"limit"}}`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
	got = mustJSON(t, api.NewError(api.CodeNotFound, "no", ""))
	if want := `{"error":{"code":"not_found","message":"no"}}`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestErrorCodeHTTPStatus(t *testing.T) {
	cases := map[api.ErrorCode]int{
		api.CodeUnauthorized:         401,
		api.CodeForbidden:            403,
		api.CodeForbiddenSource:      403,
		api.CodeSourceCapExceeded:    403,
		api.CodeReservedSource:       403,
		api.CodeEmailUnverified:      403,
		api.CodePlanLimitExceeded:    403,
		api.CodeInvalidBatch:         400,
		api.CodeUnsupportedVersion:   400,
		api.CodeUpgradeRequired:      426,
		api.CodeInvalidQuery:         400,
		api.CodeBatchTooLarge:        413,
		api.CodeNotFound:             404,
		api.CodeMethodNotAllowed:     405,
		api.CodeInvalidRequest:       400,
		api.CodeConflict:             409,
		api.CodeUnsupportedMediaType: 415,
		api.CodeRateLimited:          429,
		api.CodeInternalError:        500,
		api.CodeUnavailable:          503,
		"something_else":             http.StatusInternalServerError,
	}
	for code, want := range cases {
		if got := code.HTTPStatus(); got != want {
			t.Errorf("%s.HTTPStatus() = %d, want %d", code, got, want)
		}
	}
}

func TestMetricUnit(t *testing.T) {
	cases := map[string]string{
		"cpu_usage_percent":   "percent",
		"mem_used_bytes":      "bytes",
		"uptime_seconds":      "seconds",
		"restarts_count":      "count",
		"load1":               "",
		"percent":             "",
		"cpu_percent_average": "",
		"disk.root_bytes":     "bytes",
	}
	for name, want := range cases {
		if got := api.MetricUnit(name); got != want {
			t.Errorf("MetricUnit(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestParseRange(t *testing.T) {
	for in, want := range map[string]api.Range{
		"": api.Range1h, "1h": api.Range1h, "6h": api.Range6h, "24h": api.Range24h,
		"7d": api.Range7d, "30d": api.Range30d, "90d": api.Range90d, "365d": api.Range365d,
	} {
		got, err := api.ParseRange(in, api.Ranges())
		if err != nil || got != want {
			t.Errorf("ParseRange(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"2h", "1H", " 1h", "7D", "1y"} {
		_, err := api.ParseRange(in, api.Ranges())
		var qe *api.QueryError
		if !errors.As(err, &qe) || qe.Param != "range" {
			t.Errorf("ParseRange(%q) err = %v, want QueryError on range", in, err)
		}
	}
	// A server that answers only some ranges refuses the others by name.
	_, err := api.ParseRange("7d", api.BaseRanges())
	var qe *api.QueryError
	if !errors.As(err, &qe) || qe.Param != "range" || qe.Reason != `must be one of "1h", "6h", "24h"` {
		t.Errorf("ParseRange(7d) of the base ranges: err = %v, want a QueryError naming them", err)
	}
}

func TestRangeWindow(t *testing.T) {
	now := time.Date(2026, 12, 11, 14, 0, 47, 123456000, time.FixedZone("CET", 3600))
	const day = 24 * time.Hour
	cases := []struct {
		r        api.Range
		step     time.Duration
		n        int
		duration time.Duration
	}{
		{api.Range1h, 30 * time.Second, 120, time.Hour},
		{api.Range6h, 180 * time.Second, 120, 6 * time.Hour},
		{api.Range24h, 720 * time.Second, 120, day},
		{api.Range7d, time.Hour, 168, 7 * day},
		{api.Range30d, 6 * time.Hour, 120, 30 * day},
		{api.Range90d, day, 90, 90 * day},
		{api.Range365d, day, 365, 365 * day},
	}
	if len(cases) != len(api.Ranges()) {
		t.Fatalf("%d cases for the ranges %v", len(cases), api.Ranges())
	}
	for i, c := range cases {
		if api.Ranges()[i] != c.r {
			t.Errorf("Ranges()[%d] = %s, want %s (shortest first)", i, api.Ranges()[i], c.r)
		}
		start, step, n := c.r.Window(now)
		if step != c.step || n != c.n || c.r.Step() != c.step || c.r.Duration() != c.duration {
			t.Fatalf("%s: step %v n %d duration %v", c.r, step, n, c.r.Duration())
		}
		if start.Location() != time.UTC {
			t.Errorf("%s: start not UTC", c.r)
		}
		if start.Unix()%int64(step/time.Second) != 0 {
			t.Errorf("%s: start %v not aligned to step", c.r, start)
		}
		last := start.Add(time.Duration(n-1) * step)
		if now.Before(last) || !now.Before(last.Add(step)) {
			t.Errorf("%s: last bucket [%v, %v) does not contain now %v", c.r, last, last.Add(step), now)
		}
	}
	// Exactly on a boundary: now starts the last bucket.
	on := time.Date(2026, 12, 11, 14, 0, 30, 0, time.UTC)
	start, step, n := api.Range1h.Window(on)
	if got := start.Add(time.Duration(n-1) * step); !got.Equal(on) {
		t.Errorf("boundary: last bucket starts at %v, want %v", got, on)
	}
	// Before the Unix epoch the floor still rounds down.
	pre := time.Unix(-31, 0)
	start, step, n = api.Range1h.Window(pre)
	if got := start.Add(time.Duration(n-1) * step); !got.Equal(time.Unix(-60, 0)) {
		t.Errorf("pre-epoch: last bucket starts at %v, want -60s", got.Unix())
	}
}

func TestRangeStepPanicsOnInvalid(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("Step on an invalid range did not panic")
		}
	}()
	api.Range("2h").Step()
}

func TestParseIssueQuery(t *testing.T) {
	q, err := api.ParseIssueQuery("", "")
	if err != nil || q.Status != "" || q.ResolvedLimit != 100 {
		t.Fatalf("defaults: %+v %v", q, err)
	}
	q, err = api.ParseIssueQuery("resolved", "500")
	if err != nil || q.Status != protocol.StatusResolved || q.ResolvedLimit != 500 {
		t.Fatalf("resolved/500: %+v %v", q, err)
	}
	q, err = api.ParseIssueQuery("open", "0")
	if err != nil || q.Status != protocol.StatusOpen || q.ResolvedLimit != 0 {
		t.Fatalf("open/0: %+v %v", q, err)
	}
	bad := []struct{ status, limit, param string }{
		{"closed", "", "status"},
		{"OPEN", "", "status"},
		{"", "501", "limit"},
		{"", "-1", "limit"},
		{"", "ten", "limit"},
		{"", "1.5", "limit"},
	}
	for _, b := range bad {
		_, err := api.ParseIssueQuery(b.status, b.limit)
		var qe *api.QueryError
		if !errors.As(err, &qe) || qe.Param != b.param {
			t.Errorf("ParseIssueQuery(%q, %q) err = %v, want QueryError on %s", b.status, b.limit, err, b.param)
		}
		if qe != nil && qe.Response().Error.Code != api.CodeInvalidQuery {
			t.Errorf("QueryError.Response code = %q", qe.Response().Error.Code)
		}
	}
}

func TestParseHomepageLimit(t *testing.T) {
	for in, want := range map[string]int{"": 5, "0": 0, "20": 20, "7": 7} {
		got, err := api.ParseHomepageLimit(in)
		if err != nil || got != want {
			t.Errorf("ParseHomepageLimit(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"21", "-1", "x"} {
		if _, err := api.ParseHomepageLimit(in); err == nil {
			t.Errorf("ParseHomepageLimit(%q): want error", in)
		}
	}
}

func TestNodeStatusAndDMS(t *testing.T) {
	now := time.Date(2026, 12, 11, 14, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) *time.Time { t := now.Add(-d); return &t }
	cases := []struct {
		last   *time.Time
		status api.NodeStatus
		dms    bool
	}{
		{nil, api.NodeNeverSeen, false},
		{ago(0), api.NodeOK, false},
		{ago(90 * time.Second), api.NodeOK, false}, // exactly 1.5x
		{ago(90*time.Second + time.Microsecond), api.NodeLate, false},
		{ago(180*time.Second - time.Microsecond), api.NodeLate, false},
		{ago(180 * time.Second), api.NodeMissing, true}, // exactly 3x
		{ago(time.Hour), api.NodeMissing, true},
		{ago(-time.Minute), api.NodeOK, false}, // heartbeat "from the future"
	}
	for i, c := range cases {
		if got := api.NodeStatusAt(c.last, 60, now); got != c.status {
			t.Errorf("case %d: NodeStatusAt = %q, want %q", i, got, c.status)
		}
		if got := api.DMSDue(c.last, 60, now); got != c.dms {
			t.Errorf("case %d: DMSDue = %v, want %v", i, got, c.dms)
		}
	}
	if protocol.DeadMansSwitchMissedHeartbeats != 3 {
		t.Fatal("the DMS threshold must be 3 heartbeats")
	}
	// interval < 1 is treated as 1 second.
	if got := api.NodeStatusAt(ago(2*time.Second), 0, now); got != api.NodeLate {
		t.Errorf("interval 0: %q, want late", got)
	}
}

func TestNextDueAt(t *testing.T) {
	if api.NextDueAt(nil, 60) != nil {
		t.Fatal("nil lastSeen must yield nil")
	}
	last := time.Date(2026, 12, 11, 15, 0, 0, 0, time.FixedZone("CET", 3600))
	got := api.NextDueAt(&last, 60)
	if got == nil || !got.Equal(last.Add(time.Minute)) || got.Location() != time.UTC {
		t.Fatalf("NextDueAt = %v", got)
	}
}

func issue(id string, sev protocol.Severity, first time.Time, resolved *time.Time) protocol.Issue {
	is := protocol.Issue{ID: id, Severity: sev, Title: "t " + id, SourceID: "src", Status: protocol.StatusOpen, FirstSeenAt: first, LastSeenAt: first}
	if resolved != nil {
		is.Status = protocol.StatusResolved
		is.ResolvedAt = resolved
	}
	return is
}

func TestSortIssues(t *testing.T) {
	t0 := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	ptr := func(m int) *time.Time { v := at(m); return &v }
	issues := []protocol.Issue{
		issue("r-old", protocol.SeverityCritical, at(0), ptr(5)),
		issue("o-info", protocol.SeverityInfo, at(0), nil),
		issue("o-crit-late", protocol.SeverityCritical, at(3), nil),
		issue("r-new-b", protocol.SeverityInfo, at(1), ptr(9)),
		issue("o-crit-b", protocol.SeverityCritical, at(1), nil),
		issue("o-crit-a", protocol.SeverityCritical, at(1), nil),
		issue("r-new-a", protocol.SeverityWarn, at(2), ptr(9)),
		issue("r-new-a", protocol.SeverityWarn, at(4), ptr(9)),
		issue("o-warn", protocol.SeverityWarn, at(0), nil),
	}
	api.SortIssues(issues)
	var got []string
	for _, is := range issues {
		got = append(got, is.ID+"@"+is.FirstSeenAt.Format("04"))
	}
	want := []string{"o-crit-a@01", "o-crit-b@01", "o-crit-late@03", "o-warn@00", "o-info@00", "r-new-a@04", "r-new-a@02", "r-new-b@01", "r-old@00"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("order\n got %v\nwant %v", got, want)
	}
}

func TestBuildHomepage(t *testing.T) {
	now := time.Date(2026, 12, 11, 15, 0, 0, 0, time.FixedZone("CET", 3600))
	h := api.BuildHomepage(nil, 5, now)
	if h.Status != api.HomepageZeroAggro || h.Open != 0 || h.Top == nil || !h.GeneratedAt.Equal(now) || h.GeneratedAt.Location() != time.UTC {
		t.Fatalf("empty homepage: %+v", h)
	}
	t0 := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	resolved := t0
	open := []protocol.Issue{
		issue("a", protocol.SeverityInfo, t0, nil),
		issue("b", protocol.SeverityCritical, t0.Add(time.Minute), nil),
		issue("c", protocol.SeverityWarn, t0, nil),
		issue("d", protocol.SeverityCritical, t0, nil),
		issue("x", protocol.SeverityCritical, t0, &resolved), // ignored
	}
	h = api.BuildHomepage(open, 2, now)
	if h.Status != api.HomepageAggro || h.Open != 4 || h.Critical != 2 || h.Warn != 1 || h.Info != 1 {
		t.Fatalf("counts: %+v", h)
	}
	if len(h.Top) != 2 || h.Top[0].ID != "d" || h.Top[1].ID != "b" {
		t.Fatalf("top: %+v", h.Top)
	}
	if open[0].ID != "a" {
		t.Fatal("BuildHomepage modified its input")
	}
	if len(api.BuildHomepage(open, 0, now).Top) != 0 || len(api.BuildHomepage(open, 50, now).Top) != 4 || len(api.BuildHomepage(open, -1, now).Top) != 0 {
		t.Fatal("limit clamping")
	}
	js := mustJSON(t, api.BuildHomepage(nil, 5, time.Date(2026, 12, 11, 14, 0, 0, 0, time.UTC)))
	if want := `{"status":"zero_aggro","open":0,"critical":0,"warn":0,"info":0,"top":[],"generated_at":"2026-12-11T14:00:00Z"}`; js != want {
		t.Fatalf("json %s, want %s", js, want)
	}
}

// Every API time field encodes in UTC, whatever zone the caller used.
func TestTimesEncodeInUTC(t *testing.T) {
	cet := time.FixedZone("CET", 3600)
	at := time.Date(2026, 12, 11, 15, 0, 0, 500000000, cet) // 14:00:00.5Z
	const want = `"2026-12-11T14:00:00.5Z"`
	iv := 60
	cases := map[string]any{
		"ingest ack":     api.IngestAck{Accepted: true, ServerTime: at},
		"latest metric":  api.LatestMetric{Time: at},
		"node":           api.Node{FirstSeenAt: &at, LastSeenAt: &at, NextDueAt: &at, IntervalSec: &iv},
		"metrics":        api.MetricsResponse{StartAt: at},
		"source":         api.Source{CreatedAt: at},
		"homepage":       api.Homepage{GeneratedAt: at},
		"homepage issue": api.HomepageIssue{FirstSeenAt: at},
	}
	for name, v := range cases {
		got := mustJSON(t, v)
		if strings.Contains(got, "+01:00") || !strings.Contains(got, want) {
			t.Errorf("%s: %s", name, got)
		}
	}
	if got := mustJSON(t, api.IngestAck{Accepted: true, ServerTime: at}); got != `{"accepted":true,"server_time":`+want+`}` {
		t.Errorf("ingest ack: %s", got)
	}
	if at.Location() != cet {
		t.Fatal("marshalling changed the caller's time")
	}
}

// The startup grace is max(protocol.DeadMansSwitchMissedHeartbeats
// intervals, recovery probe + one interval), with intervals below 1s counted
// as 1s and a probe <= 0 ignored.
func TestDMSStartupGrace(t *testing.T) {
	for _, c := range []struct {
		sec, probe int
		want       time.Duration
	}{
		// No probe reported: 3 intervals.
		{60, 0, 180 * time.Second}, {5, 0, 15 * time.Second}, {1, 0, 3 * time.Second},
		{0, 0, 3 * time.Second}, {-4, 0, 3 * time.Second}, {60, -10, 180 * time.Second},
		// probe + interval below 3 intervals: 3 intervals.
		{60, 60, 180 * time.Second}, {60, 119, 180 * time.Second},
		// probe + interval equal to 3 intervals.
		{60, 120, 180 * time.Second},
		// probe + interval above 3 intervals (#49).
		{10, 60, 70 * time.Second}, {10, 300, 310 * time.Second}, {60, 121, 181 * time.Second},
		{protocol.MaxIntervalSec, protocol.MaxIntervalSec, 3 * protocol.MaxIntervalSec * time.Second},
		{1, protocol.MaxIntervalSec, (protocol.MaxIntervalSec + 1) * time.Second},
		// interval < 1 counts as 1s in both terms.
		{0, 10, 11 * time.Second}, {-4, 1, 3 * time.Second},
	} {
		if got := api.DMSStartupGrace(c.sec, c.probe); got != c.want {
			t.Errorf("DMSStartupGrace(%d, %d) = %v, want %v", c.sec, c.probe, got, c.want)
		}
	}
	if protocol.DeadMansSwitchMissedHeartbeats != 3 {
		t.Fatal("the cases above assume 3 missed heartbeats")
	}
}
