// Package enginetest provides test doubles for the relay engine and HTTP
// tests: a scripted fake Telegram Bot API, a settable clock, manual loop
// tickers and a harness that wires a real SQLite store (in a temp dir) to an
// engine. Only tests import it.
package enginetest

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/config"
	"github.com/zeroaggro/zeroaggro/internal/relay/engine"
	"github.com/zeroaggro/zeroaggro/internal/relay/store"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// Test credentials and chats.
const (
	BotToken      = "123456:TEST-bot_token"
	AdminToken    = "admin-token-0123456789"
	HomepageToken = "homepage-token-0123456789"
	ProjectID     = protocol.ProjectID("home")
	DefaultChat   = int64(-100)
	OpsChat       = int64(-200)
)

// AgentToken returns the test token of agent id.
func AgentToken(id protocol.AgentID) string { return "agent-token-" + string(id) + "-0123456789" }

// T0 is the default start of the fake clock.
var T0 = time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)

// Clock is a settable clock, safe for concurrent use.
type Clock struct {
	mu sync.Mutex
	t  time.Time
}

// NewClock returns a clock at t.
func NewClock(t time.Time) *Clock { return &Clock{t: t} }

// Now returns the current fake time.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

// Advance moves the clock forward by d and returns the new time.
func (c *Clock) Advance(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
	return c.t
}

// Set sets the clock to t.
func (c *Clock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

// Tickers is an engine.TickerFunc whose ticks are sent by the test.
type Tickers struct {
	mu      sync.Mutex
	chans   map[string]chan time.Time
	stopped map[string]bool
}

// NewTickers returns manual tickers.
func NewTickers() *Tickers {
	return &Tickers{chans: map[string]chan time.Time{}, stopped: map[string]bool{}}
}

func (tk *Tickers) ch(loop string) chan time.Time {
	tk.mu.Lock()
	defer tk.mu.Unlock()
	c := tk.chans[loop]
	if c == nil {
		c = make(chan time.Time)
		tk.chans[loop] = c
	}
	return c
}

// Func is the engine.TickerFunc.
func (tk *Tickers) Func(loop string, _ time.Duration) (<-chan time.Time, func()) {
	return tk.ch(loop), func() {
		tk.mu.Lock()
		tk.stopped[loop] = true
		tk.mu.Unlock()
	}
}

// Tick delivers one tick to loop; it blocks until the loop receives it, so
// the loop has finished its previous pass.
func (tk *Tickers) Tick(t *testing.T, loop string) {
	t.Helper()
	select {
	case tk.ch(loop) <- time.Time{}:
	case <-time.After(10 * time.Second):
		t.Fatalf("loop %s did not take its tick", loop)
	}
}

// Stopped reports whether loop's ticker was stopped.
func (tk *Tickers) Stopped(loop string) bool {
	tk.mu.Lock()
	defer tk.mu.Unlock()
	return tk.stopped[loop]
}

// Call is one request the fake Bot API received.
type Call struct {
	Method    string
	ChatID    int64
	MessageID int64 // edit/delete: the target; sendMessage: the new ID
	Text      string
	Silent    bool // disable_notification
}

// Reply is a scripted Bot API response.
type Reply struct {
	Status int
	Body   string
	// HangUp closes the connection without any response: the client sees
	// a transport error (EOF), not a Bot API reply.
	HangUp bool
}

// HangUp is a reply that drops the connection mid-call.
func HangUp() Reply { return Reply{HangUp: true} }

// Flood is a 429 reply with retry_after seconds.
func Flood(retryAfter int) Reply {
	b, _ := json.Marshal(map[string]any{
		"ok": false, "error_code": 429, "description": "Too Many Requests: retry after " + strconv.Itoa(retryAfter),
		"parameters": map[string]any{"retry_after": retryAfter},
	})
	return Reply{Status: 429, Body: string(b)}
}

// ServerError is a 500 reply (temporary).
func ServerError() Reply {
	return Reply{Status: 500, Body: `{"ok":false,"error_code":500,"description":"Internal Server Error"}`}
}

// Telegram is a scripted fake Telegram Bot API. Unscripted calls succeed:
// sendMessage returns sequential message IDs from 100. It tracks which
// messages are live per chat.
type Telegram struct {
	t   testing.TB
	Srv *httptest.Server
	// ClientTimeout is the engine's Bot API client timeout in a Harness
	// built after it is set; zero means none.
	ClientTimeout time.Duration

	mu     sync.Mutex
	calls  []Call
	script map[string][]Reply
	nextID int64
	live   map[int64]map[int64]string // chat → message → text
	holds  map[string]*hold
}

type hold struct {
	entered chan Call
	gaveUp  chan Call
	release chan struct{}
	once    sync.Once
}

// Hold makes every later call of method announce itself on entered and then
// block until release is called (the call then proceeds as usual) or the
// client gives up (it then gets no reply and is not recorded in Calls).
// release is idempotent and also runs at test cleanup.
func (f *Telegram) Hold(method string) (entered <-chan Call, release func()) {
	h := &hold{entered: make(chan Call, 64), gaveUp: make(chan Call, 64), release: make(chan struct{})}
	f.mu.Lock()
	f.holds[method] = h
	f.mu.Unlock()
	release = func() { h.once.Do(func() { close(h.release) }) }
	f.t.Cleanup(release)
	return h.entered, release
}

// GaveUp announces each held call of method whose client gave up before
// release, once the fake has dropped it (it is then never recorded). Wait
// on it before release when a test needs the abandoned call to stay
// unposted. It is nil if method is not held.
func (f *Telegram) GaveUp(method string) <-chan Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	if h := f.holds[method]; h != nil {
		return h.gaveUp
	}
	return nil
}

// NewTelegram starts a fake Bot API, closed at test cleanup.
func NewTelegram(t testing.TB) *Telegram {
	f := &Telegram{t: t, script: map[string][]Reply{}, nextID: 100, live: map[int64]map[int64]string{}, holds: map[string]*hold{}}
	f.Srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Srv.Close)
	return f
}

// On queues replies for method, used in order before the default applies.
func (f *Telegram) On(method string, rs ...Reply) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.script[method] = append(f.script[method], rs...)
}

// Calls returns every call so far.
func (f *Telegram) Calls() []Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// CallsOf returns the calls of method.
func (f *Telegram) CallsOf(method string) []Call {
	var out []Call
	for _, c := range f.Calls() {
		if c.Method == method {
			out = append(out, c)
		}
	}
	return out
}

// Live returns the live message IDs of chat, sorted.
func (f *Telegram) Live(chat int64) []int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []int64
	for id := range f.live[chat] {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

// LiveText returns the text of a live message ("" if not live).
func (f *Telegram) LiveText(chat, id int64) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.live[chat][id]
}

type params struct {
	ChatID      int64  `json:"chat_id"`
	MessageID   int64  `json:"message_id"`
	Text        string `json:"text"`
	DisableNote bool   `json:"disable_notification"`
}

func (f *Telegram) serve(w http.ResponseWriter, r *http.Request) {
	prefix := "/bot" + BotToken + "/"
	if r.Method != http.MethodPost || !strings.HasPrefix(r.URL.Path, prefix) {
		f.t.Errorf("fake telegram: unexpected request %s %s", r.Method, r.URL.Path)
		http.Error(w, "bad request", http.StatusNotFound)
		return
	}
	method := strings.TrimPrefix(r.URL.Path, prefix)
	var p params
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		f.t.Errorf("fake telegram: %s: decode body: %v", method, err)
	}
	f.mu.Lock()
	h := f.holds[method]
	f.mu.Unlock()
	if h != nil {
		select {
		case h.entered <- Call{Method: method, ChatID: p.ChatID, MessageID: p.MessageID, Text: p.Text, Silent: p.DisableNote}:
		default:
			f.t.Errorf("fake telegram: too many held %s calls", method)
		}
		select {
		case <-h.release:
		case <-r.Context().Done():
			h.gaveUp <- Call{Method: method, ChatID: p.ChatID, MessageID: p.MessageID, Text: p.Text, Silent: p.DisableNote}
			return
		}
	}
	f.mu.Lock()
	c := Call{Method: method, ChatID: p.ChatID, MessageID: p.MessageID, Text: p.Text, Silent: p.DisableNote}
	var rep Reply
	scripted := false
	if q := f.script[method]; len(q) > 0 {
		rep, f.script[method], scripted = q[0], q[1:], true
	}
	if !scripted {
		switch method {
		case "sendMessage":
			c.MessageID = f.nextID
			f.nextID++
			if f.live[p.ChatID] == nil {
				f.live[p.ChatID] = map[int64]string{}
			}
			f.live[p.ChatID][c.MessageID] = p.Text
			rep = Reply{Body: `{"ok":true,"result":{"message_id":` + strconv.FormatInt(c.MessageID, 10) + `}}`}
		case "deleteMessage":
			if _, ok := f.live[p.ChatID][p.MessageID]; !ok {
				rep = Reply{Status: 400, Body: `{"ok":false,"error_code":400,"description":"Bad Request: message to delete not found"}`}
			} else {
				delete(f.live[p.ChatID], p.MessageID)
				rep = Reply{Body: `{"ok":true,"result":true}`}
			}
		case "editMessageText":
			if _, ok := f.live[p.ChatID][p.MessageID]; !ok {
				rep = Reply{Status: 400, Body: `{"ok":false,"error_code":400,"description":"Bad Request: message to edit not found"}`}
			} else {
				f.live[p.ChatID][p.MessageID] = p.Text
				rep = Reply{Body: `{"ok":true,"result":true}`}
			}
		default:
			rep = Reply{Body: `{"ok":true,"result":true}`}
		}
	}
	f.calls = append(f.calls, c)
	f.mu.Unlock()
	if rep.HangUp {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			f.t.Errorf("fake telegram: hijack: %v", err)
			return
		}
		_ = conn.Close()
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if rep.Status != 0 {
		w.WriteHeader(rep.Status)
	}
	_, _ = io.WriteString(w, rep.Body)
}

// Agent is a test agent of the config.
type Agent struct {
	ID           protocol.AgentID `json:"id"`
	Name         string           `json:"name,omitempty"`
	Token        string           `json:"token"`
	DMSRouteTags []string         `json:"dms_route_tags,omitempty"`
}

// Config is a test relay config, rendered to JSON and parsed with
// config.Parse.
type Config struct {
	ListenAddr      string             `json:"listen_addr,omitempty"`
	DBPath          string             `json:"db_path"`
	ProjectID       protocol.ProjectID `json:"project_id"`
	ProjectName     string             `json:"project_name,omitempty"`
	AdminToken      string             `json:"admin_token"`
	SecureCookies   bool               `json:"secure_cookies,omitempty"`
	TrustedProxies  []string           `json:"trusted_proxies,omitempty"`
	ClientIPHeader  string             `json:"client_ip_header,omitempty"`
	HomepageToken   string             `json:"homepage_token,omitempty"`
	Agents          []Agent            `json:"agents"`
	DisabledSources []string           `json:"disabled_sources,omitempty"`
	Telegram        *TelegramConfig    `json:"telegram,omitempty"`
	// Sinks are sinks[] entries, as JSON objects.
	Sinks []map[string]any `json:"sinks,omitempty"`
}

// TelegramConfig is the telegram block of Config.
type TelegramConfig struct {
	BotToken      string           `json:"bot_token"`
	APIBaseURL    string           `json:"api_base_url"`
	DefaultChatID int64            `json:"default_chat_id,omitempty"`
	Routes        map[string]int64 `json:"routes,omitempty"`
}

// DefaultConfig returns a config with agents "nas-01" (DMS routed to ops)
// and "pi-02", Telegram at tg (default chat DefaultChat, tag ops →
// OpsChat), and a DB in a temp dir.
func DefaultConfig(t testing.TB, tg *Telegram) Config {
	c := Config{
		DBPath:        filepath.Join(t.TempDir(), "relay.db"),
		ProjectID:     ProjectID,
		ProjectName:   "Home",
		AdminToken:    AdminToken,
		HomepageToken: HomepageToken,
		Agents: []Agent{
			{ID: "nas-01", Name: "NAS", Token: AgentToken("nas-01"), DMSRouteTags: []string{"ops"}},
			{ID: "pi-02", Token: AgentToken("pi-02")},
		},
	}
	if tg != nil {
		c.Telegram = &TelegramConfig{BotToken: BotToken, APIBaseURL: tg.Srv.URL, DefaultChatID: DefaultChat,
			Routes: map[string]int64{"ops": OpsChat}}
	}
	return c
}

// Parse renders and parses c.
func (c Config) Parse(t testing.TB) *config.Config {
	t.Helper()
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Parse(strings.NewReader(string(b)))
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	return cfg
}

// Harness is a real store and an engine on a fake clock and fake tickers.
type Harness struct {
	T       testing.TB
	Config  *config.Config
	Store   *store.Store
	Engine  *engine.Engine
	Clock   *Clock
	Tickers *Tickers
	TG      *Telegram
}

// Discard is a logger that drops everything.
var Discard = slog.New(slog.NewTextHandler(io.Discard, nil))

// NewHarness opens the store of c and builds an engine at clock's time.
// It does not call Start.
func NewHarness(t testing.TB, c Config, clock *Clock, tg *Telegram) *Harness {
	t.Helper()
	return NewHarnessWith(t, c, clock, tg, nil)
}

// NewHarnessWith is NewHarness with edit applied to the engine options
// (e.g. to set Collectors or Logger) before New.
func NewHarnessWith(t testing.TB, c Config, clock *Clock, tg *Telegram, edit func(*engine.Options)) *Harness {
	t.Helper()
	cfg := c.Parse(t)
	st, err := store.Open(context.Background(), cfg.DBPath, cfg.ProjectID, engine.StoreOptions(cfg))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	h := &Harness{T: t, Config: cfg, Store: st, Clock: clock, Tickers: NewTickers(), TG: tg}
	opts := engine.Options{Config: cfg, Store: st, Now: clock.Now, Ticker: h.Tickers.Func, Logger: Discard}
	if tg != nil {
		hc := *tg.Srv.Client()
		hc.Timeout = tg.ClientTimeout
		opts.TelegramHTTPClient = &hc
	}
	if edit != nil {
		edit(&opts)
	}
	h.Engine, err = engine.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// Agent returns the configured agent id.
func (h *Harness) Agent(id protocol.AgentID) config.Agent {
	h.T.Helper()
	a, ok := h.Config.Agent(id)
	if !ok {
		h.T.Fatalf("agent %s not configured", id)
	}
	return a
}

// Heartbeat is a valid heartbeat with interval sec.
func Heartbeat(host string, sec int) protocol.Heartbeat {
	return protocol.Heartbeat{AgentVersion: "0.1.0", Hostname: host, OS: "linux", Arch: "amd64", IntervalSec: sec}
}

// Batch builds a valid batch with a 60s heartbeat.
func Batch(now time.Time, snaps []protocol.Snapshot, metrics []protocol.MetricSample) protocol.Batch {
	return protocol.Batch{Version: protocol.Version, SentAt: now, Heartbeat: Heartbeat("nas", 60), Snapshots: snaps, Metrics: metrics}
}

// Snap builds a snapshot of src.
func Snap(src protocol.SourceID, obs ...protocol.Observation) protocol.Snapshot {
	if obs == nil {
		obs = []protocol.Observation{}
	}
	return protocol.Snapshot{SourceID: src, ObservedAt: T0, Issues: obs}
}

// Obs builds an observation.
func Obs(key string, sev protocol.Severity, title string, tags ...string) protocol.Observation {
	return protocol.Observation{StableKey: protocol.StableKey(key), Severity: sev, Title: title, RouteTags: tags}
}

// Ingest sends b as agent id at the clock's time and fails on error.
func (h *Harness) Ingest(id protocol.AgentID, b protocol.Batch) engine.IngestResult {
	h.T.Helper()
	res, err := h.Engine.Ingest(context.Background(), h.Agent(id), b, h.Clock.Now())
	if err != nil {
		h.T.Fatalf("ingest: %v", err)
	}
	return res
}

// Deliver runs one delivery pass and fails on error.
func (h *Harness) Deliver() {
	h.T.Helper()
	if err := h.Engine.DeliverPending(context.Background()); err != nil {
		h.T.Fatalf("deliver: %v", err)
	}
}

// WaitDelivered waits until the delivery loop has recorded n open issues'
// messages in the store with nothing left pending. Wait on this, not on the
// fake sink, before stopping the engine or moving the clock: the fake shows
// a message before the engine has its reply, and a call cancelled in
// between is released unrecorded and sent again (at-least-once).
func (h *Harness) WaitDelivered(what string, n int) {
	h.T.Helper()
	Eventually(h.T, what, func() bool {
		c, err := h.Store.RefreshCandidates(context.Background(), nil)
		return err == nil && len(c) == n
	})
}

// Eventually polls cond until it holds or 10s pass; only for truly
// asynchronous work (the engine's loops).
func Eventually(t testing.TB, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		<-time.After(2 * time.Millisecond)
	}
}
