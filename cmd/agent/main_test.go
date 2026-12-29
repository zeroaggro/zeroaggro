package main

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/zeroaggro/zeroaggro/internal/agent/config"
	"github.com/zeroaggro/zeroaggro/pkg/buildinfo"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

func TestVersionFlag(t *testing.T) {
	var out bytes.Buffer
	if code := run([]string{"-version"}, &out, &bytes.Buffer{}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if got, want := strings.TrimSpace(out.String()), buildinfo.Line("zeroaggro-agent"); got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
}

func TestInvalidConfigExits1(t *testing.T) {
	var errOut bytes.Buffer
	if code := run([]string{"-config", filepath.Join(t.TempDir(), "missing.yaml")}, &bytes.Buffer{}, &errOut); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(errOut.String(), "invalid configuration") {
		t.Errorf("stderr = %s", errOut.String())
	}
}

// -check-config validates the file and exits without any network I/O: the
// receiver URLs point at a server that fails the test if it is contacted.
func TestCheckConfig(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("-check-config contacted the receiver: %s %s", r.Method, r.URL.Path)
	}))
	defer srv.Close()
	dir := t.TempDir()
	write := func(name, yaml string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(yaml), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	good := write("good.yaml", "primary_url: "+srv.URL+"\nprimary_token: tok\nhostname: unit-host\n"+
		"update:\n  mode: notify\n  window: Mon-Fri 02:00-04:00 Europe/Berlin\n")
	bad := write("bad.yaml", "primary_url: "+srv.URL+"\nprimary_token: tok\nupdate:\n  window: 02:00-04:00 Mars/Olympus\n")

	for _, tc := range []struct {
		name       string
		args       []string
		code       int
		out, inErr string
	}{
		{"valid", []string{"-check-config", "-config", good}, 0, "config ok\n", ""},
		{"example file", []string{"-config", "agent.example.yaml", "-check-config"}, 0, "config ok\n", "plain http"},
		{"invalid", []string{"-check-config", "-config", bad}, 1, "", "update.window: unknown time zone"},
		{"missing", []string{"-check-config", "-config", filepath.Join(dir, "missing.yaml")}, 1, "", "invalid configuration"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			if code := run(tc.args, &out, &errOut); code != tc.code {
				t.Fatalf("exit %d, want %d: %s", code, tc.code, errOut.String())
			}
			if out.String() != tc.out {
				t.Errorf("stdout = %q, want %q", out.String(), tc.out)
			}
			if !strings.Contains(errOut.String(), tc.inErr) {
				t.Errorf("stderr = %q, want it to contain %q", errOut.String(), tc.inErr)
			}
		})
	}
}

func TestOnceWithoutCollectorsSendsOnlyAHeartbeat(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := protocol.DecodeBatch(r.Body)
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		if err != nil || r.Header.Get("Authorization") != "Bearer tok" || b.Heartbeat.Hostname != "unit-host" || b.Heartbeat.IntervalSec != 45 ||
			b.Heartbeat.RecoveryProbeSec != 0 { // no fallback: no probe to report
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()
	cfg := filepath.Join(t.TempDir(), "agent.yaml")
	yaml := "primary_url: " + srv.URL + "\nprimary_token: tok\nhostname: unit-host\nheartbeat_interval: 45s\n" +
		"cpu: {enabled: false}\nmemory: {enabled: false}\ndisk: {enabled: false}\n"
	if err := os.WriteFile(cfg, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	var errOut bytes.Buffer
	if code := run([]string{"-config", cfg, "-once"}, &bytes.Buffer{}, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	mu.Lock()
	defer mu.Unlock()
	// Every collector disabled: exactly one heartbeat and no ingest batch.
	if len(paths) != 1 || paths[0] != "/api/v1/heartbeat" {
		t.Errorf("requests = %v", paths)
	}
}

func TestOnceSendsCollectorSnapshots(t *testing.T) {
	var mu sync.Mutex
	var batches []protocol.Batch
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := protocol.DecodeBatch(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		if r.URL.Path == "/api/v1/ingest" {
			batches = append(batches, b)
		}
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "f"), make([]byte, 42), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(t.TempDir(), "agent.yaml")
	yaml := "primary_url: " + srv.URL + "\nprimary_token: tok\nhostname: unit-host\n" +
		"cpu: {enabled: false}\nmemory: {enabled: false}\ndisk: {enabled: false}\n" +
		"folders:\n  - name: data\n    path: '" + dir + "'\n    warn_bytes: 10\n"
	if err := os.WriteFile(cfg, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	var errOut bytes.Buffer
	if code := run([]string{"-config", cfg, "-once"}, &bytes.Buffer{}, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(batches) != 1 || len(batches[0].Snapshots) != 1 || len(batches[0].Metrics) != 1 {
		t.Fatalf("batches = %+v", batches)
	}
	s, m := batches[0].Snapshots[0], batches[0].Metrics[0]
	if s.SourceID != "unit-host/folder/data" || len(s.Issues) != 1 || s.Issues[0].Severity != protocol.SeverityWarn ||
		m.MetricName != "folder_data_size_bytes" || m.Value != 42 {
		t.Errorf("snapshot = %+v, metric = %+v", s, m)
	}
}

// TestCleartextURLWarning: run warns when an ingest URL sends the token over
// plain http to a non-loopback host, and only then. The primary is a
// loopback test server, so only the fallback URL varies.
func TestCleartextURLWarning(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()
	const warning = "uses plain http to a non-loopback host"
	for _, tc := range []struct {
		fallback string
		warn     bool
	}{
		{"http://relay.lan:8080", true},
		{"HTTP://192.0.2.10:8080", true},
		{"https://relay.lan:8443", false},
		{"http://127.0.0.1:1", false},
		{"http://localhost:1", false},
		{"http://[::1]:1", false},
	} {
		t.Run(tc.fallback, func(t *testing.T) {
			cfg := filepath.Join(t.TempDir(), "agent.yaml")
			// A 1s heartbeat caps the heartbeat mirror to the (unreachable)
			// fallback at 500ms, so -once returns quickly.
			yaml := "primary_url: " + srv.URL + "\nprimary_token: tok\nfallback_url: " + tc.fallback +
				"\nfallback_token: tok-f\nhostname: unit-host\nheartbeat_interval: 1s\n" +
				"cpu: {enabled: false}\nmemory: {enabled: false}\ndisk: {enabled: false}\n"
			if err := os.WriteFile(cfg, []byte(yaml), 0o600); err != nil {
				t.Fatal(err)
			}
			var errOut bytes.Buffer
			if code := run([]string{"-config", cfg, "-once"}, &bytes.Buffer{}, &errOut); code != 0 {
				t.Fatalf("exit %d: %s", code, errOut.String())
			}
			logs := errOut.String()
			if got := strings.Contains(logs, "fallback_url "+warning); got != tc.warn {
				t.Errorf("fallback warning logged = %v, want %v; stderr:\n%s", got, tc.warn, logs)
			}
			if strings.Contains(logs, "primary_url "+warning) {
				t.Errorf("loopback primary warned; stderr:\n%s", logs)
			}
		})
	}
}

// TestWarnCleartext: each cleartext endpoint gets its own warning, primary
// included (the run test above only varies the fallback).
func TestWarnCleartext(t *testing.T) {
	for _, tc := range []struct {
		primary, fallback string
		want              []string
	}{
		{"http://cloud.lan:8081", "https://relay.lan:8443", []string{"primary_url"}},
		{"http://cloud.lan:8081", "http://relay.lan:8080", []string{"primary_url", "fallback_url"}},
		{"https://in.example.com", "http://127.0.0.1:8080", nil},
	} {
		var out bytes.Buffer
		cfg := &config.Config{Primary: config.Endpoint{URL: tc.primary}, Fallback: config.Endpoint{URL: tc.fallback}}
		warnCleartext(slog.New(slog.NewTextHandler(&out, nil)), cfg)
		logs := out.String()
		for _, name := range []string{"primary_url", "fallback_url"} {
			got := strings.Contains(logs, name+" uses plain http to a non-loopback host")
			if want := slices.Contains(tc.want, name); got != want {
				t.Errorf("%s/%s: %s warning = %v, want %v; logs:\n%s", tc.primary, tc.fallback, name, got, want, logs)
			}
		}
	}
}
