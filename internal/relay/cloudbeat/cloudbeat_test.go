package cloudbeat_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/cloudbeat"
	"github.com/zeroaggro/zeroaggro/internal/relay/config"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

const token = "za_ag_cloud-token-0123456789"

func options(url string, log io.Writer) cloudbeat.Options {
	return cloudbeat.Options{
		Cloud:   config.Cloud{URL: url, Token: config.NewSecret(token), Interval: time.Minute, Hostname: "attic"},
		Version: "v1.4.0",
		Ready:   func(context.Context) error { return nil },
		Logger:  slog.New(slog.NewTextHandler(log, nil)),
	}
}

// The request on the wire: endpoint, token, product and the complete set of
// fields, so a new field cannot reach the cloud unnoticed.
func TestHeartbeatOnTheWire(t *testing.T) {
	type request struct {
		path, auth, agent string
		body              []byte
	}
	got := make(chan request, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		select {
		case got <- request{r.Method + " " + r.URL.Path, r.Header.Get("Authorization"), r.UserAgent(), body}:
		default:
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()
	o := options(srv.URL, io.Discard)
	o.Update = func() protocol.UpdateStatus {
		return protocol.UpdateStatus{Mode: protocol.UpdateModeAuto, Channel: protocol.UpdateChannelStable, State: "up_to_date"}
	}
	o.Collectors = func() []protocol.CollectorHealth {
		return []protocol.CollectorHealth{{Kind: protocol.CollectorKindIMAP, Total: 2, OK: 1, Failing: 1}}
	}
	s, err := cloudbeat.New(o)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); s.Run(ctx) }()
	var r request
	select {
	case r = <-got:
	case <-time.After(10 * time.Second):
		t.Fatal("no heartbeat at the start")
	}
	cancel()
	<-done

	if r.path != "POST /api/v1/heartbeat" || r.auth != "Bearer "+token || r.agent != "zeroaggro-relay/v1.4.0" {
		t.Fatalf("request %q, auth ok %v, user agent %q", r.path, r.auth == "Bearer "+token, r.agent)
	}
	b, err := protocol.DecodeBatch(bytes.NewReader(r.body))
	if err != nil {
		t.Fatalf("%v: %s", err, r.body)
	}
	if len(b.Snapshots) != 0 || len(b.Metrics) != 0 {
		t.Fatalf("the relay sent data: %s", r.body)
	}
	hb := b.Heartbeat
	if hb.AgentVersion != "v1.4.0" || hb.Hostname != "attic" || hb.OS == "" || hb.Arch == "" || hb.IntervalSec != 60 ||
		hb.Update == nil || hb.Update.State != "up_to_date" || !reflect.DeepEqual(hb.Collectors, o.Collectors()) {
		t.Fatalf("heartbeat %+v", hb)
	}
	var raw struct {
		Heartbeat map[string]json.RawMessage `json:"heartbeat"`
	}
	if err := json.Unmarshal(r.body, &raw); err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{"agent_version": true, "hostname": true, "os": true, "arch": true, "interval_sec": true, "update": true, "collectors": true}
	for k := range raw.Heartbeat {
		if !allowed[k] {
			t.Errorf("unexpected heartbeat field %q", k)
		}
	}
	if want := `[{"kind":"imap","total":2,"ok":1,"failing":1}]`; string(raw.Heartbeat["collectors"]) != want {
		t.Errorf("collectors %s, want %s", raw.Heartbeat["collectors"], want)
	}
}

// recorder is an ingest.Transport that answers with err.
type recorder struct {
	mu   sync.Mutex
	sent []time.Time
	err  error
}

func (r *recorder) set(err error) { r.mu.Lock(); r.err = err; r.mu.Unlock() }

func (r *recorder) count() int { r.mu.Lock(); defer r.mu.Unlock(); return len(r.sent) }

func (r *recorder) Post(ctx context.Context, url, tok string, body []byte) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, time.Now())
	return r.err
}

// One heartbeat at once, one per interval, none while the relay is not
// ready, and one log line per state change.
func TestCadenceAndReadiness(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var logs bytes.Buffer
		rec := &recorder{}
		o := options("https://cloud.example.org", &logs)
		o.Transport = rec
		var full atomic.Bool
		o.Ready = func(context.Context) error {
			if full.Load() {
				return errors.New("disk is full")
			}
			return nil
		}
		s, err := cloudbeat.New(o)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); s.Run(ctx) }()

		synctest.Wait()
		if n := rec.count(); n != 1 {
			t.Fatalf("%d heartbeats at the start, want 1", n)
		}
		time.Sleep(3*time.Minute + time.Second)
		if n := rec.count(); n != 4 {
			t.Fatalf("%d heartbeats after 3 intervals, want 4", n)
		}
		full.Store(true)
		time.Sleep(3 * time.Minute)
		if n := rec.count(); n != 4 {
			t.Fatalf("a relay that is not ready sent %d heartbeats", n-4)
		}
		full.Store(false)
		time.Sleep(time.Minute)
		if n := rec.count(); n != 5 {
			t.Fatalf("%d heartbeats once ready again, want 5", n)
		}
		cancel()
		<-done
		if w, i := strings.Count(logs.String(), "level=WARN"), strings.Count(logs.String(), "level=INFO"); w != 1 || i != 1 {
			t.Fatalf("%d warnings and %d infos, want one each:\n%s", w, i, logs.String())
		}
	})
}

// A cloud that is down or refuses the token never stops the loop, and the
// log never shows the token.
func TestFailuresKeepTheLoopAlive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var logs bytes.Buffer
		rec := &recorder{err: errors.New("connection refused")}
		o := options("https://cloud.example.org", &logs)
		o.Transport = rec
		s, err := cloudbeat.New(o)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); s.Run(ctx) }()
		time.Sleep(5*time.Minute + 30*time.Second)
		failed := rec.count()
		if failed < 6 {
			t.Fatalf("%d attempts in 5 intervals", failed)
		}
		rec.set(nil)
		time.Sleep(time.Minute)
		if rec.count() != failed+1 {
			t.Fatalf("%d attempts after the cloud came back, want 1", rec.count()-failed)
		}
		cancel()
		<-done
		if !strings.Contains(logs.String(), "gets this relay's heartbeat again") || strings.Contains(logs.String(), token) {
			t.Fatalf("log:\n%s", logs.String())
		}
	})
}

func TestProbeWrite(t *testing.T) {
	dir := t.TempDir()
	if err := cloudbeat.ProbeWrite(dir); err != nil {
		t.Fatal(err)
	}
	if es, err := os.ReadDir(dir); err != nil || len(es) != 0 {
		t.Fatalf("left behind: %v, %v", es, err)
	}
	if err := cloudbeat.ProbeWrite(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("a directory that takes no file passed")
	}
}
