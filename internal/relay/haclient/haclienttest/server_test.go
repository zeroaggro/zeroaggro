package haclienttest_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/zeroaggro/zeroaggro/internal/relay/haclient/haclienttest"
)

// frame is one raw client message.
type frame struct {
	text   string
	binary bool
}

func txt(s string) frame { return frame{text: s} }

// dial connects to f's WebSocket API and reads auth_required.
func dial(t *testing.T, f *haclienttest.Server) (*websocket.Conn, context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	c, _, err := websocket.Dial(ctx, strings.Replace(f.URL(), "http://", "ws://", 1)+"/api/websocket", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.CloseNow() })
	if got := readType(t, ctx, c); got.Type != "auth_required" {
		t.Fatalf("first message %+v", got)
	}
	return c, ctx
}

type reply struct {
	ID      *int   `json:"id"`
	Type    string `json:"type"`
	Success *bool  `json:"success"`
	Error   *struct {
		Code string `json:"code"`
	} `json:"error"`
}

func (r reply) code() string {
	switch {
	case r.Type != "result":
		return r.Type
	case r.Success != nil && *r.Success:
		return "ok"
	case r.Error != nil:
		return r.Error.Code
	}
	return "?"
}

func readType(t *testing.T, ctx context.Context, c *websocket.Conn) reply {
	t.Helper()
	_, data, err := c.Read(ctx)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var r reply
	if err := json.Unmarshal(data, &r); err != nil {
		t.Fatalf("reply %s: %v", data, err)
	}
	return r
}

func write(t *testing.T, ctx context.Context, c *websocket.Conn, fr frame) {
	t.Helper()
	typ := websocket.MessageText
	if fr.binary {
		typ = websocket.MessageBinary
	}
	if err := c.Write(ctx, typ, []byte(fr.text)); err != nil {
		t.Fatalf("write: %v", err)
	}
}

const auth = `{"type":"auth","access_token":"` + haclienttest.Token + `"}`

// TestAuthViolations: anything but a well-formed auth as the first message
// is refused with auth_invalid and recorded.
func TestAuthViolations(t *testing.T) {
	for _, tc := range []struct {
		name  string
		first frame
		reply string
		want  string
	}{
		{"before auth", txt(`{"id":1,"type":"get_config"}`), "auth_invalid", "auth: message before auth"},
		{"not json", txt(`hello`), "auth_invalid", "auth: not a JSON object"},
		{"extra key", txt(`{"type":"auth","access_token":"x","id":1}`), "auth_invalid", `auth: unknown key "id"`},
		{"no token", txt(`{"type":"auth"}`), "auth_invalid", "auth: access_token missing"},
		{"token not a string", txt(`{"type":"auth","access_token":7}`), "auth_invalid", "auth: access_token missing"},
		{"binary", frame{text: auth, binary: true}, "auth_ok", "auth: binary frame"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := haclienttest.New(t, false)
			f.AllowViolations()
			c, ctx := dial(t, f)
			write(t, ctx, c, tc.first)
			if got := readType(t, ctx, c); got.Type != tc.reply {
				t.Fatalf("reply %+v, want %s", got, tc.reply)
			}
			wantViolations(t, f, tc.want)
		})
	}
}

// TestCommandViolations: after auth, each message gets the answer Home
// Assistant gives, and each protocol violation is recorded.
func TestCommandViolations(t *testing.T) {
	for _, tc := range []struct {
		name    string
		frames  []frame
		replies []string // reply code per frame: ok, or the error code
		want    []string // violations (substrings), in order
	}{
		{"valid", []frame{
			txt(`{"id":1,"type":"get_config"}`),
			txt(`{"id":2,"type":"call_service","domain":"notify","service":"x","service_data":{"a":1},"target":{"entity_id":"x.y"},"return_response":false}`),
			txt(`{"id":3,"type":"call_service","domain":"notify","service":"x"}`),
		}, []string{"ok", "ok", "ok"}, nil},
		{"binary", []frame{{text: `{"id":1,"type":"get_config"}`, binary: true}}, []string{"ok"}, []string{"command: binary frame"}},
		{"not json", []frame{txt(`[1]`)}, []string{"invalid_format"}, []string{"command: not a JSON object"}},
		{"missing id", []frame{txt(`{"type":"get_config"}`)}, []string{"invalid_format"}, []string{"id or type missing"}},
		{"string id", []frame{txt(`{"id":"1","type":"get_config"}`)}, []string{"invalid_format"}, []string{"id or type missing"}},
		{"missing type", []frame{txt(`{"id":1}`)}, []string{"invalid_format"}, []string{"id or type missing"}},
		{"first id not 1", []frame{txt(`{"id":2,"type":"get_config"}`)}, []string{"ok"}, []string{"command 2: id skips (last 0)"}},
		{"duplicate id", []frame{txt(`{"id":1,"type":"get_config"}`), txt(`{"id":1,"type":"get_config"}`)},
			[]string{"ok", "id_reuse"}, []string{"command 1: id not increasing (last 1)"}},
		{"decreasing id", []frame{txt(`{"id":1,"type":"get_config"}`), txt(`{"id":2,"type":"get_config"}`), txt(`{"id":1,"type":"get_config"}`)},
			[]string{"ok", "ok", "id_reuse"}, []string{"command 1: id not increasing (last 2)"}},
		{"unknown type", []frame{txt(`{"id":1,"type":"no/such_command"}`)}, []string{"unknown_command"}, []string{`command 1: unknown command type "no/such_command"`}},
		{"auth after auth", []frame{txt(`{"id":1,"type":"auth","access_token":"x"}`)}, []string{"invalid_format"}, []string{"command 1: auth after auth"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runCommands(t, tc.frames, tc.replies, tc.want...)
		})
	}
}

// TestCallServiceSchema: call_service messages that Home Assistant's
// schema refuses get invalid_format and are recorded.
func TestCallServiceSchema(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
	}{
		{"unknown key", `"domain":"notify","service":"x","data":{}`, `has unknown key "data"`},
		{"missing domain", `"service":"x"`, "domain missing"},
		{"empty domain", `"domain":"","service":"x"`, "domain missing"},
		{"domain not a string", `"domain":1,"service":"x"`, "domain missing"},
		{"missing service", `"domain":"notify"`, "service missing"},
		{"empty service", `"domain":"notify","service":""`, "service missing"},
		{"service_data null", `"domain":"notify","service":"x","service_data":null`, "service_data is not a JSON object"},
		{"service_data array", `"domain":"notify","service":"x","service_data":[1]`, "service_data is not a JSON object"},
		{"service_data string", `"domain":"notify","service":"x","service_data":"x"`, "service_data is not a JSON object"},
		{"target array", `"domain":"notify","service":"x","target":[]`, "target is not a JSON object"},
		{"return_response string", `"domain":"notify","service":"x","return_response":"yes"`, "return_response is not a boolean"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runCommands(t, []frame{txt(`{"id":1,"type":"call_service",` + tc.body + `}`)},
				[]string{"invalid_format"}, "command 1: call_service "+tc.want)
		})
	}
}

// runCommands authenticates, sends frames, checks each reply code and the
// recorded violations.
func runCommands(t *testing.T, frames []frame, replies []string, want ...string) {
	t.Helper()
	f := haclienttest.New(t, false)
	f.AllowViolations()
	c, ctx := dial(t, f)
	write(t, ctx, c, txt(auth))
	if got := readType(t, ctx, c); got.Type != "auth_ok" {
		t.Fatalf("auth reply %+v", got)
	}
	for i, fr := range frames {
		write(t, ctx, c, fr)
		if got := readType(t, ctx, c).code(); got != replies[i] {
			t.Fatalf("frame %d (%s): reply %s, want %s", i, fr.text, got, replies[i])
		}
	}
	if got := len(f.Commands()); got != len(frames) {
		t.Fatalf("recorded %d commands, want %d", got, len(frames))
	}
	wantViolations(t, f, want...)
}

func wantViolations(t *testing.T, f *haclienttest.Server, want ...string) {
	t.Helper()
	got := f.Violations()
	if len(got) != len(want) {
		t.Fatalf("violations = %q, want %q", got, want)
	}
	for i := range want {
		if !strings.Contains(got[i], want[i]) {
			t.Fatalf("violation %d = %q, want %q", i, got[i], want[i])
		}
	}
}

// recorder is a testing.TB whose Errorf and Cleanup are captured, so a
// test can run the server's cleanup hook and see it fail.
type recorder struct {
	testing.TB
	mu       sync.Mutex
	errs     []string
	cleanups []func()
}

func (r *recorder) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errs = append(r.errs, fmt.Sprintf(format, args...))
}

func (r *recorder) Cleanup(fn func()) { r.cleanups = append(r.cleanups, fn) }

func (r *recorder) runCleanups() {
	for i := len(r.cleanups) - 1; i >= 0; i-- {
		r.cleanups[i]()
	}
}

// TestViolationFailsTheTest: a violation fails the test at its end even
// when the test never asks for the commands, and AllowViolations opts
// out.
func TestViolationFailsTheTest(t *testing.T) {
	for _, allow := range []bool{false, true} {
		t.Run(fmt.Sprintf("allow=%v", allow), func(t *testing.T) {
			r := &recorder{TB: t}
			f := haclienttest.New(r, false)
			if allow {
				f.AllowViolations()
			}
			c, ctx := dial(t, f)
			write(t, ctx, c, txt(auth))
			readType(t, ctx, c)
			write(t, ctx, c, txt(`{"id":5,"type":"get_config"}`))
			readType(t, ctx, c)
			_ = c.CloseNow() // the handler may still be running
			r.runCleanups()
			r.mu.Lock()
			defer r.mu.Unlock()
			switch {
			case allow && len(r.errs) != 0:
				t.Fatalf("errors despite AllowViolations: %q", r.errs)
			case !allow && (len(r.errs) != 1 || !strings.Contains(r.errs[0], "command 5: id skips (last 0)")):
				t.Fatalf("errors = %q, want one about the id", r.errs)
			}
		})
	}
}
