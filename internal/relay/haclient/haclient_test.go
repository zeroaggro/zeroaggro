package haclient_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/collector/collectortest"
	"github.com/zeroaggro/zeroaggro/internal/relay/haclient"
	"github.com/zeroaggro/zeroaggro/internal/relay/haclient/haclienttest"
)

const token = haclienttest.Token

// serverTexts are texts the fake sends that must never reach an error.
var serverTexts = []string{token, "Invalid access token", "Failed:", "upstream says"}

func compile(t *testing.T, c haclient.Config, tok string) *haclient.Settings {
	t.Helper()
	s, err := c.Compile(collectortest.Secret(tok))
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	return s
}

// do runs fn on a connection to srv with a 5 s budget.
func do(t *testing.T, c haclient.Config, tok string, fn func(*haclient.Conn) error) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return haclient.New(compile(t, c, tok)).Do(ctx, func(conn *haclient.Conn) error {
		if fn == nil {
			return nil
		}
		return fn(conn)
	})
}

// wantErr checks err's kind and that it leaks no server text.
func wantErr(t *testing.T, err error, kind haclient.Kind, text string) *haclient.Error {
	t.Helper()
	var he *haclient.Error
	if !errors.As(err, &he) {
		t.Fatalf("err = %v (%T), want *haclient.Error", err, err)
	}
	if he.Kind != kind {
		t.Fatalf("kind = %s, want %s (err: %v)", he.Kind, kind, err)
	}
	if !strings.Contains(err.Error(), text) {
		t.Fatalf("err = %q, want %q", err, text)
	}
	for _, out := range []string{err.Error(), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err)} {
		for _, bad := range serverTexts {
			if strings.Contains(out, bad) {
				t.Fatalf("error leaks %q: %s", bad, out)
			}
		}
	}
	return he
}

func TestCompileURL(t *testing.T) {
	for _, tc := range []struct {
		url, origin, ws string
		insecure        bool
	}{
		{"https://ha.home.arpa:8123", "https://ha.home.arpa:8123", "https://ha.home.arpa:8123/api/websocket", false},
		{"https://HA.Home.Arpa/", "https://ha.home.arpa", "https://ha.home.arpa/api/websocket", false},
		{"https://proxy.example/ha/", "https://proxy.example", "https://proxy.example/ha/api/websocket", false},
		{"https://proxy.example/ha/api/websocket", "https://proxy.example", "https://proxy.example/ha/api/websocket", false},
		{"http://192.168.1.10:8123", "http://192.168.1.10:8123", "http://192.168.1.10:8123/api/websocket", true},
		{"https://[fd00::10]:8123", "https://[fd00::10]:8123", "https://[fd00::10]:8123/api/websocket", false},
	} {
		s := compile(t, haclient.Config{URL: tc.url, AllowInsecureHTTP: tc.insecure}, token)
		if s.Origin() != tc.origin || s.WebSocketURL() != tc.ws {
			t.Fatalf("%s: origin %s ws %s", tc.url, s.Origin(), s.WebSocketURL())
		}
	}
}

func TestCompileErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  haclient.Config
		tok  string
		want string
	}{
		{"no url", haclient.Config{}, token, "url: is required"},
		{"ftp", haclient.Config{URL: "ftp://ha.local"}, token, "url: scheme must be https"},
		{"relative", haclient.Config{URL: "ha.local:8123"}, token, "url: "},
		{"space", haclient.Config{URL: "https://ha.local/a b"}, token, "url: must be an absolute http(s) URL"},
		{"userinfo", haclient.Config{URL: "https://user:" + token + "@ha.local"}, token, "url: must not contain user info"},
		{"query", haclient.Config{URL: "https://ha.local/?x=1"}, token, "url: must not have a query or fragment"},
		{"fragment", haclient.Config{URL: "https://ha.local/#x"}, token, "url: must not have a query or fragment"},
		{"port", haclient.Config{URL: "https://ha.local:99999"}, token, "url:"},
		{"port zero", haclient.Config{URL: "https://ha.local:0"}, token, "url: port must be in [1, 65535]"},
		{"dotdot", haclient.Config{URL: "https://ha.local/a/../b"}, token, "url: path must not contain"},
		{"http no opt-in", haclient.Config{URL: "http://ha.local"}, token, "url: http sends the token in cleartext"},
		{"http ca_file", haclient.Config{URL: "http://ha.local", AllowInsecureHTTP: true, CAFile: "x"}, token, "ca_file: is only valid with an https url"},
		{"http server_name", haclient.Config{URL: "http://ha.local", AllowInsecureHTTP: true, ServerName: "x"}, token, "server_name: is only valid"},
		{"bad server_name", haclient.Config{URL: "https://ha.local", ServerName: "a b"}, token, "server_name: must be a host name"},
		{"missing ca", haclient.Config{URL: "https://ha.local", CAFile: "does-not-exist.pem"}, token, "ca_file: "},
		{"no token", haclient.Config{URL: "https://ha.local"}, "", "token: token_file or token_env is required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tc.cfg.Compile(collectortest.Secret(tc.tok))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), token) {
				t.Fatalf("token leaked: %v", err)
			}
		})
	}
	if _, err := (haclient.Config{URL: "https://ha.local"}).Compile(nil); err == nil || !strings.Contains(err.Error(), "token:") {
		t.Fatalf("nil token: %v", err)
	}
}

func TestInlineTokenFields(t *testing.T) {
	if !slices.Equal(haclient.InlineTokenFields, []string{"token", "access_token"}) {
		t.Fatalf("InlineTokenFields = %v", haclient.InlineTokenFields)
	}
}

// TestRedaction: Settings and Client print only the origin, with every
// verb, as values, pointers, nested and through slog.
func TestRedaction(t *testing.T) {
	s := compile(t, haclient.Config{URL: "https://ha.local:8123"}, token)
	c := haclient.New(s)
	type holder struct {
		S  *haclient.Settings
		V  haclient.Settings
		C  *haclient.Client
		Ss []*haclient.Settings
	}
	h := holder{S: s, V: *s, C: c, Ss: []*haclient.Settings{s}}
	hexTok := fmt.Sprintf("%x", token)
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d"} {
		for _, v := range []any{s, *s, c, h, &h} {
			out := fmt.Sprintf(verb, v)
			if strings.Contains(out, token) || strings.Contains(strings.ToLower(out), hexTok) {
				t.Fatalf("%s prints the token: %s", verb, out)
			}
		}
	}
	if got := fmt.Sprint(s); got != "haclient.Settings{https://ha.local:8123}" {
		t.Fatalf("String = %q", got)
	}
	if got := fmt.Sprint(c); got != "haclient.Client{https://ha.local:8123}" {
		t.Fatalf("Client = %q", got)
	}
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", "settings", s, "value", *s)
	if strings.Contains(buf.String(), token) || !strings.Contains(buf.String(), "haclient.Settings{https://ha.local:8123}") {
		t.Fatalf("slog: %s", buf.String())
	}
}

func TestAuth(t *testing.T) {
	t.Run("ok over pinned TLS", func(t *testing.T) {
		f := haclienttest.New(t, true)
		if err := do(t, f.Config(), token, nil); err != nil {
			t.Fatal(err)
		}
		if got := f.Commands(); len(got) != 0 {
			t.Fatalf("commands = %v", got)
		}
	})
	t.Run("ok over http", func(t *testing.T) {
		f := haclienttest.New(t, false)
		if err := do(t, f.Config(), token, nil); err != nil {
			t.Fatal(err)
		}
	})
	for _, echo := range []bool{false, true} {
		t.Run(fmt.Sprintf("invalid echo=%v", echo), func(t *testing.T) {
			f := haclienttest.New(t, true)
			f.Update(func(b *haclienttest.Behavior) { b.EchoToken = echo })
			// The client sends token+"x"; the fake echoes what it got.
			called := false
			err := do(t, f.Config(), token+"x", func(*haclient.Conn) error { called = true; return nil })
			he := wantErr(t, err, haclient.KindAuth, "authenticate: Home Assistant refused the access token (auth_invalid)")
			if he.Stage != "authenticate" || called {
				t.Fatalf("stage %q, fn called %v", he.Stage, called)
			}
		})
	}
	t.Run("odd reply", func(t *testing.T) {
		f := haclienttest.New(t, true)
		f.Update(func(b *haclienttest.Behavior) { b.AuthReply = `{"type":"Weird ` + token + `"}` })
		wantErr(t, do(t, f.Config(), token, nil), haclient.KindProtocol, "expected auth_ok, got message type invalid")
	})
}

func TestUpgradeStatus(t *testing.T) {
	for _, tc := range []struct {
		status int
		kind   haclient.Kind
		want   string
	}{
		{401, haclient.KindAuth, "upgrade refused (HTTP 401)"},
		{403, haclient.KindAuth, "upgrade refused (HTTP 403)"},
		{429, haclient.KindRateLimited, "(HTTP 429)"},
		{500, haclient.KindServerError, "server error (HTTP 500)"},
		{503, haclient.KindServerError, "server error (HTTP 503)"},
		{302, haclient.KindProtocol, "redirect (HTTP 302) not followed"},
		{404, haclient.KindNotFound, "no WebSocket API here (HTTP 404)"},
		{400, haclient.KindProtocol, "no WebSocket API here (HTTP 400)"},
	} {
		t.Run(fmt.Sprint(tc.status), func(t *testing.T) {
			f := haclienttest.New(t, true)
			f.Update(func(b *haclienttest.Behavior) { b.UpgradeStatus = tc.status })
			he := wantErr(t, do(t, f.Config(), token, nil), tc.kind, tc.want)
			if he.Status != tc.status || he.Stage != "connect" {
				t.Fatalf("status %d stage %q", he.Status, he.Stage)
			}
		})
	}
}

func TestRedirectNotFollowed(t *testing.T) {
	hits := 0
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	defer target.Close()
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/api/websocket", http.StatusFound)
	}))
	defer redir.Close()
	wantErr(t, do(t, haclient.Config{URL: redir.URL, AllowInsecureHTTP: true}, token, nil), haclient.KindProtocol, "redirect (HTTP 302)")
	if hits != 0 {
		t.Fatalf("redirect followed (%d hits)", hits)
	}
}

func TestTLSFailures(t *testing.T) {
	f := haclienttest.New(t, true)
	plain := haclienttest.New(t, false)
	for _, tc := range []struct {
		name string
		cfg  haclient.Config
	}{
		{"unknown CA", haclient.Config{URL: f.URL()}},
		{"wrong server_name", haclient.Config{URL: f.URL(), CAFile: f.CA.File, ServerName: "ha.example.org"}},
		{"https to plain http", haclient.Config{URL: strings.Replace(plain.URL(), "http://", "https://", 1)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantErr(t, do(t, tc.cfg, token, nil), haclient.KindTLS, "connect to https://")
		})
	}
	if got := f.Commands(); len(got) != 0 {
		t.Fatalf("commands sent despite TLS failure: %v", got)
	}
}

func TestUnreachableAndTimeout(t *testing.T) {
	t.Run("closed port", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		ln.Close()
		wantErr(t, do(t, haclient.Config{URL: "http://" + addr, AllowInsecureHTTP: true}, token, nil), haclient.KindUnreachable, "connect to http://")
	})
	t.Run("stalled after upgrade: deadline", func(t *testing.T) {
		f := haclienttest.New(t, true)
		f.Update(func(b *haclienttest.Behavior) { b.Stall = true })
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		start := time.Now()
		err := haclient.New(compile(t, f.Config(), token)).Do(ctx, func(*haclient.Conn) error { return nil })
		he := wantErr(t, err, haclient.KindTimeout, "authenticate: context deadline exceeded")
		if !errors.Is(err, context.DeadlineExceeded) || he.Stage != "authenticate" {
			t.Fatalf("err = %v", err)
		}
		if d := time.Since(start); d > 3*time.Second {
			t.Fatalf("took %s", d)
		}
	})
	t.Run("cancelled", func(t *testing.T) {
		f := haclienttest.New(t, true)
		f.Update(func(b *haclienttest.Behavior) { b.Stall = true })
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(200*time.Millisecond, cancel)
		err := haclient.New(compile(t, f.Config(), token)).Do(ctx, func(*haclient.Conn) error { return nil })
		wantErr(t, err, haclient.KindUnreachable, "context canceled")
	})
	t.Run("server drops the connection", func(t *testing.T) {
		f := haclienttest.New(t, true)
		f.Update(func(b *haclienttest.Behavior) { b.Drop = "get_states" })
		err := do(t, f.Config(), token, func(c *haclient.Conn) error {
			var out []any
			return c.Command(context.Background(), "get_states", &out)
		})
		wantErr(t, err, haclient.KindUnreachable, "get_states: connection closed by the server")
	})
}

func TestCommand(t *testing.T) {
	f := haclienttest.New(t, true)
	// "unknown/thing" is sent on purpose to get unknown_command.
	f.AllowViolations()
	f.Update(func(b *haclienttest.Behavior) {
		b.Results["get_states"] = []any{map[string]any{"entity_id": "light.a", "state": "on"}}
		b.Errors["repairs/list_issues"] = "unauthorized"
		b.Reply["config/area_registry/list"] = `{"id":%d,"type":"result","success":true,"result":null}`
		b.Reply["config/label_registry/list"] = `{"id":%d,"type":"result","success":true,"result":[1]}`
		b.Reply["config/floor_registry/list"] = `{"id":%d,"type":"result","success":false,"error":{"code":"Bad Code ` + token + `"}}`
	})
	var errs []error
	err := do(t, f.Config(), token, func(c *haclient.Conn) error {
		ctx := context.Background()
		var states []struct {
			EntityID haclient.LooseString `json:"entity_id"`
			State    haclient.LooseString `json:"state"`
		}
		if err := c.Command(ctx, "get_states", &states); err != nil {
			return err
		}
		if len(states) != 1 || states[0].EntityID != "light.a" || states[0].State != "on" {
			t.Errorf("states = %+v", states)
		}
		var out []struct{}
		for _, typ := range []string{"repairs/list_issues", "unknown/thing", "config/area_registry/list", "config/label_registry/list", "config/floor_registry/list"} {
			errs = append(errs, c.Command(ctx, typ, &out))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	he := wantErr(t, errs[0], haclient.KindAuth, "repairs/list_issues: the access token may not run this command (unauthorized)")
	if he.Code != "unauthorized" || he.Stage != "repairs/list_issues" {
		t.Fatalf("code %q stage %q", he.Code, he.Stage)
	}
	wantErr(t, errs[1], haclient.KindProtocol, "unknown/thing: Home Assistant answered error unknown_command")
	wantErr(t, errs[2], haclient.KindProtocol, "config/area_registry/list: reply has no result")
	wantErr(t, errs[3], haclient.KindProtocol, "result is not in the expected format")
	if he := wantErr(t, errs[4], haclient.KindProtocol, "answered error invalid"); he.Code != "invalid" {
		t.Fatalf("code = %q", he.Code)
	}
	want := []string{"get_states", "repairs/list_issues", "unknown/thing", "config/area_registry/list", "config/label_registry/list", "config/floor_registry/list"}
	if got := f.Types(); !slices.Equal(got, want) {
		t.Fatalf("commands = %v", got)
	}
	if got := f.Violations(); !slices.Equal(got, []string{`command 3: unknown command type "unknown/thing"`}) {
		t.Fatalf("violations = %q", got)
	}
}

func TestBadReplies(t *testing.T) {
	for _, tc := range []struct {
		name, reply, want string
	}{
		{"wrong id", `{"id":7,"type":"result","success":true,"result":{}}`, "unexpected reply (message type result)"},
		{"event", `{"id":%d,"type":"event","event":{}}`, "unexpected reply (message type event)"},
		{"no success", `{"id":%d,"type":"result","result":{}}`, "unexpected reply (message type result)"},
		{"bad json", `{"id":%d,`, "not a JSON object"},
		{"empty", ``, "not a JSON object"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := haclienttest.New(t, true)
			f.Update(func(b *haclienttest.Behavior) { b.Reply["get_config"] = tc.reply })
			err := do(t, f.Config(), token, func(c *haclient.Conn) error { return c.CheckRunning(context.Background()) })
			wantErr(t, err, haclient.KindProtocol, tc.want)
		})
	}
}

func TestReadLimit(t *testing.T) {
	f := haclienttest.New(t, true)
	// More than the library's 32 KiB default, less than MaxMessageBytes.
	big := strings.Repeat("x", 200<<10)
	f.Update(func(b *haclienttest.Behavior) {
		b.Results["get_states"] = []any{map[string]any{"entity_id": big}}
		b.Reply["repairs/list_issues"] = `{"id":%d,"type":"result","success":true,"result":{"pad":"` +
			strings.Repeat("x", haclient.MaxMessageBytes) + `"}}`
	})
	err := do(t, f.Config(), token, func(c *haclient.Conn) error {
		var states []struct {
			EntityID string `json:"entity_id"`
		}
		if err := c.Command(context.Background(), "get_states", &states); err != nil {
			t.Fatalf("200 KiB result: %v", err)
		}
		var out struct{}
		return c.Command(context.Background(), "repairs/list_issues", &out)
	})
	wantErr(t, err, haclient.KindProtocol, fmt.Sprintf("repairs/list_issues: message larger than %d bytes", haclient.MaxMessageBytes))
}

type notification struct {
	NotificationID string `json:"notification_id"`
	Title          string `json:"title"`
	Message        string `json:"message"`
}

func TestCallService(t *testing.T) {
	f := haclienttest.New(t, true)
	f.Update(func(b *haclienttest.Behavior) {
		b.ServiceErrors["notify.mobile_app_missing"] = "service_not_found"
		b.ServiceErrors["notify.mobile_app_admin"] = "unauthorized"
		b.ServiceErrors["notify.mobile_app_down"] = "home_assistant_error"
		b.ServiceErrors["notify.mobile_app_bad"] = "invalid_format"
		b.ServiceErrors["notify.mobile_app_validation"] = "service_validation_error"
		b.ServiceErrors["notify.mobile_app_nf"] = "not_found"
		b.ServiceErrors["notify.mobile_app_odd"] = "Odd " + token
	})
	msg := notification{NotificationID: "zeroaggro_test", Title: "Disk full", Message: "db1: 95 %"}
	type result struct {
		service string
		err     error
	}
	var results []result
	err := do(t, f.Config(), token, func(c *haclient.Conn) error {
		ctx := context.Background()
		if err := c.CallService(ctx, "persistent_notification", "create", msg); err != nil {
			return err
		}
		if err := c.CallService(ctx, "persistent_notification", "dismiss", nil); err != nil {
			return err
		}
		for _, svc := range []string{"mobile_app_missing", "mobile_app_admin", "mobile_app_down", "mobile_app_bad",
			"mobile_app_validation", "mobile_app_nf", "mobile_app_odd"} {
			results = append(results, result{svc, c.CallService(ctx, "notify", svc, msg)})
		}
		// Invalid names are refused before anything is sent.
		results = append(results, result{"bad domain", c.CallService(ctx, "Notify", "x", nil)})
		results = append(results, result{"bad service", c.CallService(ctx, "notify", "a.b", nil)})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for i, tc := range []struct {
		kind haclient.Kind
		code string
		want string
	}{
		{haclient.KindNotFound, "service_not_found", "call_service: Home Assistant answered error service_not_found"},
		{haclient.KindAuth, "unauthorized", "call_service: the access token may not run this command (unauthorized)"},
		{haclient.KindServerError, "home_assistant_error", "answered error home_assistant_error"},
		{haclient.KindRejected, "invalid_format", "answered error invalid_format"},
		{haclient.KindRejected, "service_validation_error", "answered error service_validation_error"},
		{haclient.KindNotFound, "not_found", "answered error not_found"},
		{haclient.KindProtocol, "invalid", "answered error invalid"},
		{haclient.KindRejected, "", "call_service: invalid service name"},
		{haclient.KindRejected, "", "call_service: invalid service name"},
	} {
		he := wantErr(t, results[i].err, tc.kind, tc.want)
		if he.Code != tc.code || he.Stage != "call_service" || he.Status != 0 {
			t.Fatalf("%s: code %q stage %q status %d", results[i].service, he.Code, he.Stage, he.Status)
		}
		// Only the requests refused before sending are local.
		if wantLocal := tc.code == ""; he.Local != wantLocal {
			t.Fatalf("%s: Local = %v, want %v", results[i].service, he.Local, wantLocal)
		}
	}

	calls := f.ServiceCalls()
	if len(calls) != 9 {
		t.Fatalf("calls = %d, want 9", len(calls))
	}
	c0 := calls[0]
	var data notification
	if c0.Domain != "persistent_notification" || c0.Service != "create" || json.Unmarshal(c0.ServiceData, &data) != nil || data != msg {
		t.Fatalf("create = %+v (%s)", c0, c0.ServiceData)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(calls[1].Raw, &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["service_data"]; ok || calls[1].Service != "dismiss" {
		t.Fatalf("nil data sent service_data: %s", calls[1].Raw)
	}
	if calls[2].Domain != "notify" || calls[2].Service != "mobile_app_missing" || calls[2].ID != 3 {
		t.Fatalf("call 3 = %+v", calls[2])
	}
}

func TestCallServiceUnencodable(t *testing.T) {
	f := haclienttest.New(t, false)
	err := do(t, f.Config(), token, func(c *haclient.Conn) error {
		return c.CallService(context.Background(), "persistent_notification", "create", map[string]any{"x": func() {}})
	})
	if he := wantErr(t, err, haclient.KindProtocol, "call_service: encode service data"); !he.Local {
		t.Fatal("an unencodable request is not marked Local")
	}
	if got := f.Commands(); len(got) != 0 {
		t.Fatalf("sent %v", got)
	}
}

// TestCallServiceDataNotObject: service data that would not marshal to a
// JSON object is refused locally, before anything is sent.
func TestCallServiceDataNotObject(t *testing.T) {
	f := haclienttest.New(t, false)
	var nilMsg *notification
	var nilMap map[string]any
	for name, data := range map[string]any{
		"typed nil pointer": nilMsg,
		"nil map":           nilMap,
		"slice":             []notification{{Message: "x"}},
		"array":             [1]string{"x"},
		"string":            "x",
		"number":            7,
	} {
		err := do(t, f.Config(), token, func(c *haclient.Conn) error {
			return c.CallService(context.Background(), "persistent_notification", "create", data)
		})
		he := wantErr(t, err, haclient.KindRejected, "call_service: service data must be a JSON object")
		if !he.Local || he.Stage != "call_service" || he.Code != "" {
			t.Fatalf("%s: local %v stage %q code %q", name, he.Local, he.Stage, he.Code)
		}
	}
	if got := f.Commands(); len(got) != 0 {
		t.Fatalf("sent %v", got)
	}
}

// TestCallServiceNameLength: names up to 255 characters are sent.
func TestCallServiceNameLength(t *testing.T) {
	f := haclienttest.New(t, false)
	long := "mobile_app_" + strings.Repeat("a", 255-len("mobile_app_"))
	err := do(t, f.Config(), token, func(c *haclient.Conn) error {
		if err := c.CallService(context.Background(), "notify", long, nil); err != nil {
			return err
		}
		if err := c.CallService(context.Background(), long, "create", nil); err != nil {
			return err
		}
		he := wantErr(t, c.CallService(context.Background(), "notify", long+"a", nil), haclient.KindRejected, "call_service: invalid service name")
		if !he.Local {
			t.Fatal("a 256-character name is not refused locally")
		}
		he = wantErr(t, c.CallService(context.Background(), long+"a", "create", nil), haclient.KindRejected, "call_service: invalid service name")
		if !he.Local {
			t.Fatal("a 256-character domain is not refused locally")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	calls := f.ServiceCalls()
	if len(calls) != 2 || calls[0].Service != long || calls[1].Domain != long {
		t.Fatalf("calls = %+v", calls)
	}
}

// TestCloseBounded: a server that never answers the close frame does not
// hold a successful Do for the library's 10 s; the handshake wait is
// bounded to about 2 s.
func TestCloseBounded(t *testing.T) {
	f := haclienttest.New(t, false)
	f.Update(func(b *haclienttest.Behavior) { b.IgnoreClose = true })
	start := time.Now()
	err := haclient.New(compile(t, f.Config(), token)).Do(context.Background(), func(*haclient.Conn) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 3500*time.Millisecond {
		t.Fatalf("Do took %s, want about 2 s", d)
	}
}

func TestCheckRunning(t *testing.T) {
	for _, tc := range []struct {
		config any
		err    string
	}{
		{map[string]any{"state": "STARTING"}, "home assistant is not running yet (state starting)"},
		{map[string]any{"state": "NOT_RUNNING"}, "(state not_running)"},
		{map[string]any{"state": "Weird " + token}, "(state invalid)"},
		{map[string]any{"state": "RUNNING"}, ""},
		{map[string]any{"version": "0.99"}, ""}, // no state: an older Home Assistant
		{map[string]any{"state": nil}, ""},
		{map[string]any{"state": 7}, ""},
		{map[string]any{"state": "RUNNING", "recovery_mode": true}, "home assistant runs in recovery mode"},
		{map[string]any{"state": "RUNNING", "safe_mode": true}, "home assistant runs in safe mode"},
		{map[string]any{"state": "RUNNING", "recovery_mode": false, "safe_mode": false}, ""},
	} {
		f := haclienttest.New(t, true)
		f.Update(func(b *haclienttest.Behavior) { b.Results["get_config"] = tc.config })
		err := do(t, f.Config(), token, func(c *haclient.Conn) error { return c.CheckRunning(context.Background()) })
		if tc.err == "" {
			if err != nil {
				t.Fatalf("%v: %v", tc.config, err)
			}
		} else if he := wantErr(t, err, haclient.KindUnreachable, tc.err); he.Stage != "get_config" {
			t.Fatalf("stage = %q", he.Stage)
		}
		if got := f.Types(); !slices.Equal(got, []string{"get_config"}) {
			t.Fatalf("commands = %v", got)
		}
	}
}

func TestDoReturnsFnError(t *testing.T) {
	f := haclienttest.New(t, true)
	sentinel := errors.New("caller failed")
	if err := do(t, f.Config(), token, func(*haclient.Conn) error { return sentinel }); err != sentinel {
		t.Fatalf("err = %v", err)
	}
	// Each Do opens its own connection with ids from 1.
	for range 2 {
		if err := do(t, f.Config(), token, func(c *haclient.Conn) error { return c.CheckRunning(context.Background()) }); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.Commands(); len(got) != 2 || got[0].ID != 1 || got[1].ID != 1 {
		t.Fatalf("commands = %+v", got)
	}
}

// TestNoLeak drives every failure path where the fake sends text (error
// messages, close reasons, response bodies, odd codes and states, all
// carrying the token) and checks that none of it reaches the error.
func TestNoLeak(t *testing.T) {
	setups := map[string]func(b *haclienttest.Behavior){
		"auth echo":       func(b *haclienttest.Behavior) { b.EchoToken = true; b.Token = "other" },
		"upgrade 401":     func(b *haclienttest.Behavior) { b.UpgradeStatus = 401 },
		"upgrade 429":     func(b *haclienttest.Behavior) { b.UpgradeStatus = 429 },
		"upgrade 503":     func(b *haclienttest.Behavior) { b.UpgradeStatus = 503 },
		"command error":   func(b *haclienttest.Behavior) { b.Errors["get_config"] = "home_assistant_error" },
		"odd code":        func(b *haclienttest.Behavior) { b.Errors["get_config"] = "Odd " + token },
		"odd type":        func(b *haclienttest.Behavior) { b.Reply["get_config"] = `{"id":%d,"type":"` + token + `"}` },
		"odd state":       func(b *haclienttest.Behavior) { b.Results["get_config"] = map[string]any{"state": token} },
		"service error":   func(b *haclienttest.Behavior) { b.ServiceErrors["notify.x"] = "home_assistant_error" },
		"odd auth reply":  func(b *haclienttest.Behavior) { b.AuthReply = `{"type":"auth_` + token + `"}` },
		"handler message": nil,
	}
	for name, setup := range setups {
		t.Run(name, func(t *testing.T) {
			f := haclienttest.New(t, false)
			if setup == nil {
				setup = func(b *haclienttest.Behavior) {
					b.Handlers["call_service"] = func(haclienttest.Command) haclienttest.Response {
						return haclienttest.Response{Raw: `{"id":%d,"type":"result","success":false,"error":{"code":"x","message":"` + token + `"}}`}
					}
				}
			}
			f.Update(setup)
			err := do(t, f.Config(), token, func(c *haclient.Conn) error {
				if err := c.CheckRunning(context.Background()); err != nil {
					return err
				}
				return c.CallService(context.Background(), "notify", "x", notification{Message: token})
			})
			if err == nil {
				t.Fatal("err = nil")
			}
			var he *haclient.Error
			if !errors.As(err, &he) {
				t.Fatalf("err = %T", err)
			}
			wantErr(t, err, he.Kind, "")
		})
	}
}
