package webhook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/reconciler"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
)

var ctx = context.Background()

const testSecret = "whsec_AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8"

var testNow = time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)

// request is one request the test receiver got.
type request struct {
	Header http.Header
	Body   []byte
}

// receiver is an httptest server that records requests and answers with
// the next queued response (default 204).
type receiver struct {
	*httptest.Server
	mu    sync.Mutex
	reqs  []request
	reply func(w http.ResponseWriter)
}

func newReceiver(t *testing.T) *receiver {
	t.Helper()
	r := &receiver{}
	r.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.reqs = append(r.reqs, request{Header: req.Header.Clone(), Body: b})
		reply := r.reply
		r.mu.Unlock()
		if req.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if reply != nil {
			reply(w)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(r.Close)
	return r
}

func (r *receiver) answer(f func(w http.ResponseWriter)) {
	r.mu.Lock()
	r.reply = f
	r.mu.Unlock()
}

func (r *receiver) requests() []request {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]request(nil), r.reqs...)
}

func newTestSink(t *testing.T, r *receiver) *Sink {
	t.Helper()
	s, err := New(Config{URL: r.URL + "/hook?token=query-secret", Secret: testSecret}, Options{
		Client: r.Client(),
		SinkID: "webhook:TESTSINK",
		Now:    func() time.Time { return testNow },
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func testIssue() protocol.Issue {
	return protocol.Issue{
		ID:          "proj:src:disk-full",
		ProjectID:   "proj",
		SourceID:    "src",
		StableKey:   "disk-full",
		Severity:    protocol.SeverityCritical,
		Title:       "Disk / is 97% full",
		Detail:      "3 GB left",
		URL:         "https://example.com/hosts/1",
		RouteTags:   []string{"ops"},
		Status:      protocol.StatusOpen,
		FirstSeenAt: time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC),
		LastSeenAt:  time.Date(2026, 12, 13, 9, 55, 0, 0, time.UTC),
	}
}

func resolvedIssue() protocol.Issue {
	is := testIssue()
	at := time.Date(2026, 12, 13, 9, 59, 0, 0, time.UTC)
	is.Status, is.ResolvedAt = protocol.StatusResolved, &at
	return is
}

var deliveryIDRE = regexp.MustCompile(`^[0-9a-f]{32}$`)

// checkRequest verifies headers and signature and returns the body with
// delivery_id replaced by "<id>" and event_id by "<event>".
func checkRequest(t *testing.T, r request, ev Event) string {
	t.Helper()
	for k, want := range map[string]string{
		"Content-Type": "application/json; charset=utf-8",
		"User-Agent":   UserAgent,
		EventHeader:    string(ev),
	} {
		if got := r.Header.Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	id := r.Header.Get(DeliveryHeader)
	if !deliveryIDRE.MatchString(id) {
		t.Errorf("delivery ID %q", id)
	}
	if err := Verify(testSecret, r.Header.Get(SignatureHeader), r.Body, testNow, 0); err != nil {
		t.Errorf("Verify: %v", err)
	}
	if want := fmt.Sprintf("t=%d,", testNow.Unix()); !strings.HasPrefix(r.Header.Get(SignatureHeader), want) {
		t.Errorf("signature %q, want prefix %q", r.Header.Get(SignatureHeader), want)
	}
	var p Payload
	if err := json.Unmarshal(r.Body, &p); err != nil {
		t.Fatal(err)
	}
	if p.DeliveryID != id {
		t.Errorf("delivery_id %q != header %q", p.DeliveryID, id)
	}
	want, err := EventIDFor(p.SinkID, p.Event, p.Notify, p.Issue)
	if err != nil || p.EventID != want || !deliveryIDRE.MatchString(p.EventID) {
		t.Errorf("event_id %q, want %q (%v)", p.EventID, want, err)
	}
	out := strings.Replace(string(r.Body), id, "<id>", 1)
	return strings.Replace(out, `"event_id":"`+p.EventID+`"`, `"event_id":"<event>"`, 1)
}

const issueJSON = `{"id":"proj:src:disk-full","project_id":"proj","source_id":"src","stable_key":"disk-full","severity":"critical","title":"Disk / is 97% full","detail":"3 GB left","url":"https://example.com/hosts/1","route_tags":["ops"],"status":"open","first_seen_at":"2026-12-13T09:00:00Z","last_seen_at":"2026-12-13T09:55:00Z","resolved_at":null}`

func golden(ev Event, notify bool, issue string) string {
	return `{"schema_version":1,"event":"` + string(ev) + `","event_id":"<event>","delivery_id":"<id>","sent_at":"2026-12-13T10:00:00Z","notify":` +
		fmt.Sprint(notify) + `,"sink_id":"webhook:TESTSINK","issue":` + issue + `}`
}

func TestLifecycleGolden(t *testing.T) {
	r := newReceiver(t)
	s := newTestSink(t, r)
	is := testIssue()
	id, err := s.Open(ctx, is, true)
	if err != nil {
		t.Fatal(err)
	}
	if id != MessageIDFor(is) {
		t.Fatalf("Open id = %q", id)
	}
	if got, err := s.Update(ctx, id, is, false); err != nil || got != id {
		t.Fatalf("Update = %q, %v", got, err)
	}
	if got, err := s.Update(ctx, id, is, true); err != nil || got != id {
		t.Fatalf("Update notify = %q, %v", got, err)
	}
	if err := s.Resolve(ctx, id, resolvedIssue()); err != nil {
		t.Fatal(err)
	}
	if err := s.SendTest(ctx); err != nil {
		t.Fatal(err)
	}
	resolved := strings.Replace(issueJSON, `"status":"open"`, `"status":"resolved"`, 1)
	resolved = strings.Replace(resolved, `"resolved_at":null`, `"resolved_at":"2026-12-13T09:59:00Z"`, 1)
	testJSON := `{"id":"zeroaggro:test:sink-test","project_id":"zeroaggro","source_id":"test","stable_key":"sink-test","severity":"info","title":"ZeroAggro test event","detail":"This is a test delivery. It does not describe a real issue.","url":"","route_tags":[],"status":"open","first_seen_at":"2026-12-13T10:00:00Z","last_seen_at":"2026-12-13T10:00:00Z","resolved_at":null}`
	want := []struct {
		ev   Event
		body string
	}{
		{EventOpened, golden(EventOpened, true, issueJSON)},
		{EventUpdated, golden(EventUpdated, false, issueJSON)},
		{EventEscalated, golden(EventEscalated, true, issueJSON)},
		{EventResolved, golden(EventResolved, false, resolved)},
		{EventTest, golden(EventTest, false, testJSON)},
	}
	reqs := r.requests()
	if len(reqs) != len(want) {
		t.Fatalf("%d requests, want %d", len(reqs), len(want))
	}
	ids := map[string]bool{}
	for i, w := range want {
		if got := checkRequest(t, reqs[i], w.ev); got != w.body {
			t.Errorf("%s body\n got %s\nwant %s", w.ev, got, w.body)
		}
		ids[reqs[i].Header.Get(DeliveryHeader)] = true
	}
	if len(ids) != len(want) {
		t.Errorf("delivery IDs not unique: %v", ids)
	}
}

func TestWithdrawalAndRefreshSendNothing(t *testing.T) {
	r := newReceiver(t)
	s := newTestSink(t, r)
	id := MessageIDFor(testIssue())
	if err := s.Resolve(ctx, id, testIssue()); err != nil {
		t.Fatalf("withdrawal: %v", err)
	}
	if got, err := s.Refresh(ctx, id, testNow.Add(-72*time.Hour), testIssue()); err != nil || got != id {
		t.Fatalf("Refresh = %q, %v", got, err)
	}
	if n := len(r.requests()); n != 0 {
		t.Fatalf("%d requests, want 0", n)
	}
}

func TestDeliverContract(t *testing.T) {
	r := newReceiver(t)
	s := newTestSink(t, r)
	is := testIssue()
	id, err := sink.Deliver(ctx, s, reconciler.Event{Kind: reconciler.EventOpen, Issue: is, Notify: true}, "")
	if err != nil || id != MessageIDFor(is) {
		t.Fatalf("Open = %q, %v", id, err)
	}
	// A corrupt stored ID: Update falls back to Open.
	id, err = sink.Deliver(ctx, s, reconciler.Event{Kind: reconciler.EventUpdate, Issue: is}, "12345")
	if err != nil || id != MessageIDFor(is) {
		t.Fatalf("Update with invalid prev = %q, %v", id, err)
	}
	// Withdrawal: Resolve of the open issue clears the mapping silently.
	id, err = sink.Deliver(ctx, s, reconciler.Event{Kind: reconciler.EventResolve, Issue: is}, id)
	if err != nil || id != "" {
		t.Fatalf("withdrawal = %q, %v", id, err)
	}
	var events []string
	for _, q := range r.requests() {
		events = append(events, q.Header.Get(EventHeader))
	}
	if got := strings.Join(events, ","); got != "issue.opened,issue.opened" {
		t.Fatalf("events = %s", got)
	}
}

func TestMessageIDPerOccurrence(t *testing.T) {
	a := testIssue()
	b := a
	b.FirstSeenAt = b.FirstSeenAt.Add(time.Second)
	c := a
	c.ID = "proj:src:other"
	if MessageIDFor(a) == MessageIDFor(b) || MessageIDFor(a) == MessageIDFor(c) {
		t.Fatal("message IDs collide")
	}
	if MessageIDFor(a) != MessageIDFor(a) {
		t.Fatal("not deterministic")
	}
	if err := checkMessageID(MessageIDFor(a)); err != nil {
		t.Fatal(err)
	}
}

func TestInvalidMessageID(t *testing.T) {
	r := newReceiver(t)
	s := newTestSink(t, r)
	valid := string(MessageIDFor(testIssue()))
	for _, msg := range []sink.MessageID{
		"", "4242", "wh:", "wh:xyz", sink.MessageID(strings.ToUpper(valid)),
		sink.MessageID(valid + "0"), sink.MessageID(valid[:len(valid)-1]), "<za-1@x>",
	} {
		if _, err := s.Update(ctx, msg, testIssue(), true); !errors.Is(err, sink.ErrInvalidMessageID) {
			t.Errorf("Update(%q) = %v", msg, err)
		}
		if err := s.Resolve(ctx, msg, resolvedIssue()); !errors.Is(err, sink.ErrInvalidMessageID) {
			t.Errorf("Resolve(%q) = %v", msg, err)
		}
		if _, err := s.Refresh(ctx, msg, testNow, testIssue()); !errors.Is(err, sink.ErrInvalidMessageID) {
			t.Errorf("Refresh(%q) = %v", msg, err)
		}
	}
	if n := len(r.requests()); n != 0 {
		t.Fatalf("%d requests, want 0", n)
	}
}

func TestRedirectNotFollowed(t *testing.T) {
	var hits atomic.Int32
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
	}))
	defer target.Close()
	r := newReceiver(t)
	r.answer(func(w http.ResponseWriter) {
		w.Header().Set("Location", target.URL+"/stolen?x=location-secret")
		w.WriteHeader(http.StatusTemporaryRedirect)
	})
	// The injected client would follow redirects; the sink must not.
	s := newTestSink(t, r)
	_, err := s.Open(ctx, testIssue(), false)
	if err == nil || !sink.IsPermanent(err) || sink.IsUnavailable(err) {
		t.Fatalf("err = %v, want permanent", err)
	}
	if strings.Contains(err.Error(), "location-secret") || strings.Contains(err.Error(), "stolen") {
		t.Fatalf("error leaks Location: %v", err)
	}
	if hits.Load() != 0 {
		t.Fatal("redirect target got a request")
	}
}

func TestStatusClassification(t *testing.T) {
	for _, tc := range []struct {
		code                         int
		permanent, unavailable, gone bool
	}{
		{200, false, false, false},
		{202, false, false, false},
		{301, true, false, false},
		{304, true, false, false},
		{400, true, false, false},
		{401, true, false, true},
		{403, true, false, true},
		{404, true, false, true},
		{408, false, true, false},
		{410, true, false, true},
		{413, true, false, false},
		{422, true, false, false},
		{425, false, true, false},
		{429, false, true, false},
		{500, false, true, false},
		{502, false, true, false},
		{503, false, true, false},
	} {
		t.Run(fmt.Sprint(tc.code), func(t *testing.T) {
			r := newReceiver(t)
			r.answer(func(w http.ResponseWriter) {
				w.WriteHeader(tc.code)
				_, _ = io.WriteString(w, "body-secret "+strings.Repeat("x", 10000))
			})
			s := newTestSink(t, r)
			_, err := s.Open(ctx, testIssue(), false)
			if tc.code < 300 {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var e *Error
			if !errors.As(err, &e) || e.StatusCode != tc.code {
				t.Fatalf("err = %v", err)
			}
			if sink.IsPermanent(err) != tc.permanent || sink.IsUnavailable(err) != tc.unavailable || sink.IsTargetGone(err) != tc.gone {
				t.Errorf("permanent=%v unavailable=%v gone=%v", sink.IsPermanent(err), sink.IsUnavailable(err), sink.IsTargetGone(err))
			}
			if sink.IsRateLimited(err) != (tc.code == 429) {
				t.Errorf("rate limited = %v", sink.IsRateLimited(err))
			}
			checkNoLeak(t, err, r.URL)
		})
	}
}

func checkNoLeak(t *testing.T, err error, base string) {
	t.Helper()
	for _, bad := range []string{"query-secret", "token=", "/hook", testSecret, "body-secret", base} {
		if strings.Contains(err.Error(), bad) {
			t.Errorf("error %q contains %q", err, bad)
		}
	}
}

func TestRetryAfter(t *testing.T) {
	for _, tc := range []struct {
		name, header string
		want         time.Duration
	}{
		{"seconds", "120", 2 * time.Minute},
		{"http date", testNow.Add(90 * time.Second).Format(http.TimeFormat), 90 * time.Second},
		{"capped seconds", "999999999999", MaxRetryAfter},
		{"capped date", testNow.Add(48 * time.Hour).Format(http.TimeFormat), MaxRetryAfter},
		{"past date", testNow.Add(-time.Minute).Format(http.TimeFormat), 0},
		{"zero", "0", 0},
		{"negative", "-5", 0},
		{"garbage", "soon", 0},
		{"missing", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newReceiver(t)
			r.answer(func(w http.ResponseWriter) {
				if tc.header != "" {
					w.Header().Set("Retry-After", tc.header)
				}
				w.WriteHeader(http.StatusTooManyRequests)
			})
			s := newTestSink(t, r)
			_, err := s.Open(ctx, testIssue(), false)
			if !sink.IsRateLimited(err) || !sink.IsUnavailable(err) {
				t.Fatalf("err = %v", err)
			}
			d, ok := sink.RetryAfter(err)
			if d != tc.want || ok != (tc.want > 0) {
				t.Fatalf("RetryAfter = %v, %v; want %v", d, ok, tc.want)
			}
		})
	}
}

// permanentErr mimics netguard's BlockedError.
type permanentErr struct{}

func (permanentErr) Error() string     { return "blocked: 10.0.0.1 is not a public address" }
func (permanentErr) IsPermanent() bool { return true }

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newSinkWithTransport(t *testing.T, rt http.RoundTripper) *Sink {
	t.Helper()
	s, err := New(Config{URL: "https://hooks.example.com/hook?token=query-secret", Secret: testSecret}, Options{
		Client: &http.Client{Transport: rt},
		SinkID: "webhook:TESTSINK",
		Now:    func() time.Time { return testNow },
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestTransportErrors(t *testing.T) {
	t.Run("client error that is permanent stays permanent", func(t *testing.T) {
		s := newSinkWithTransport(t, roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, fmt.Errorf("dial: %w", permanentErr{})
		}))
		_, err := s.Open(ctx, testIssue(), false)
		if !sink.IsPermanent(err) || sink.IsUnavailable(err) {
			t.Fatalf("err = %v", err)
		}
		var pe permanentErr
		if !errors.As(err, &pe) {
			t.Fatal("cause not wrapped")
		}
		checkNoLeak(t, err, "hooks.example.com/hook")
	})
	t.Run("connection refused is unavailable", func(t *testing.T) {
		s := newSinkWithTransport(t, roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("connection refused")
		}))
		_, err := s.Open(ctx, testIssue(), false)
		if sink.IsPermanent(err) || !sink.IsUnavailable(err) {
			t.Fatalf("err = %v", err)
		}
		checkNoLeak(t, err, "hooks.example.com/hook")
	})
	t.Run("timeout is unavailable", func(t *testing.T) {
		block := make(chan struct{})
		srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-block }))
		defer srv.Close()
		defer close(block) // before srv.Close, which waits for the handler
		s, err := New(Config{URL: srv.URL, Secret: testSecret}, Options{
			Client: srv.Client(), SinkID: "webhook:T", Timeout: 50 * time.Millisecond,
		})
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.Open(ctx, testIssue(), false)
		if !errors.Is(err, context.DeadlineExceeded) || sink.IsPermanent(err) || !sink.IsUnavailable(err) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("untrusted certificate is permanent", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		defer srv.Close()
		s, err := New(Config{URL: srv.URL, Secret: testSecret}, Options{Client: &http.Client{}, SinkID: "webhook:T"})
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.Open(ctx, testIssue(), false)
		if !sink.IsPermanent(err) || sink.IsUnavailable(err) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("cancellation is neither", func(t *testing.T) {
		s := newSinkWithTransport(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return nil, r.Context().Err()
		}))
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		_, err := s.Open(cctx, testIssue(), false)
		if err == nil || sink.IsPermanent(err) || sink.IsUnavailable(err) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestNewValidates(t *testing.T) {
	client := &http.Client{}
	if _, err := New(Config{URL: "https://x.example", Secret: testSecret}, Options{SinkID: "s"}); err == nil {
		t.Error("nil client accepted")
	}
	if _, err := New(Config{URL: "https://x.example", Secret: testSecret}, Options{Client: client}); err == nil {
		t.Error("empty sink ID accepted")
	}
	if _, err := New(Config{URL: "http://x.example", Secret: testSecret}, Options{Client: client, SinkID: "s"}); err == nil {
		t.Error("plain http accepted")
	}
	if _, err := New(Config{URL: "https://x.example", Secret: "nope"}, Options{Client: client, SinkID: "s"}); err == nil {
		t.Error("bad secret accepted")
	}
	// The injected client keeps its own CheckRedirect.
	called := false
	client.CheckRedirect = func(*http.Request, []*http.Request) error { called = true; return nil }
	s, err := New(Config{URL: "https://x.example", Secret: testSecret}, Options{Client: client, SinkID: "s"})
	if err != nil {
		t.Fatal(err)
	}
	if s.client == client || s.client.CheckRedirect(nil, nil) != http.ErrUseLastResponse {
		t.Error("sink client is not a redirect-refusing copy")
	}
	_ = client.CheckRedirect(nil, nil)
	if !called {
		t.Error("caller's client was modified")
	}
}

// A retry of the same event (same issue state) carries the same event_id
// and a new delivery_id; a later update, the other event of the pair, or
// another sink gets a different event_id.
func TestEventIDStableAcrossRetries(t *testing.T) {
	r := newReceiver(t)
	s := newTestSink(t, r)
	is := testIssue()
	id := MessageIDFor(is)
	for range 2 {
		if _, err := s.Update(ctx, id, is, false); err != nil {
			t.Fatal(err)
		}
	}
	later := is
	later.LastSeenAt = later.LastSeenAt.Add(time.Minute)
	if _, err := s.Update(ctx, id, later, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(ctx, id, is, true); err != nil {
		t.Fatal(err)
	}
	var ps []Payload
	for _, req := range r.requests() {
		var p Payload
		if err := json.Unmarshal(req.Body, &p); err != nil {
			t.Fatal(err)
		}
		ps = append(ps, p)
	}
	if len(ps) != 4 {
		t.Fatalf("%d requests", len(ps))
	}
	if ps[0].EventID != ps[1].EventID || ps[0].DeliveryID == ps[1].DeliveryID {
		t.Errorf("retry: event_id %q/%q, delivery_id %q/%q", ps[0].EventID, ps[1].EventID, ps[0].DeliveryID, ps[1].DeliveryID)
	}
	if ps[2].EventID == ps[0].EventID || ps[3].EventID == ps[0].EventID || ps[3].EventID == ps[2].EventID {
		t.Errorf("distinct events share an event_id: %q %q %q", ps[0].EventID, ps[2].EventID, ps[3].EventID)
	}
	other, err := EventIDFor("webhook:OTHER", EventUpdated, false, is)
	if err != nil || other == ps[0].EventID {
		t.Errorf("another sink shares the event_id: %q (%v)", other, err)
	}
}
