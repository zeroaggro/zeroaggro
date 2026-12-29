package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/config"
	"github.com/zeroaggro/zeroaggro/internal/selfupdate"
	"github.com/zeroaggro/zeroaggro/internal/winsvc"
)

// startService runs the relay as the service control manager does; stop is
// a stop request.
func startService(r *bareRelay, args ...string) (stop func(), done <-chan int) {
	ctx, cancel := context.WithCancel(context.Background())
	r.t.Cleanup(cancel)
	old := slog.Default()
	r.t.Cleanup(func() { slog.SetDefault(old) })
	code := make(chan int, 1)
	go func() {
		code <- serviceProgram(args).Run(ctx, r.logs, slog.New(slog.NewTextHandler(r.logs, nil)))
	}()
	return cancel, code
}

func waitExit(r *bareRelay, done <-chan int) int {
	r.t.Helper()
	select {
	case code := <-done:
		return code
	case <-time.After(30 * time.Second):
		r.t.Fatalf("the relay did not stop:\n%s", r.logs)
		return -1
	}
}

// A stop request lets the request in flight finish, then closes the
// database, and only then does the program end, with exit code 0.
func TestServiceStopDrains(t *testing.T) {
	r := newBareRelay(t)
	const token = "agent-token-0123456789"
	r.config(map[string]any{"agents": []any{map[string]any{"id": "nas", "name": "NAS", "token": token}}})
	stop, done := startService(r, "-config", r.cfgPath)
	r.eventually("the relay to be ready", r.ready)

	conn, err := net.Dial("tcp", r.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// "100 Continue" proves that the handler is reading the body.
	fmt.Fprintf(conn, "POST /api/v1/heartbeat HTTP/1.1\r\nHost: relay\r\nAuthorization: Bearer %s\r\n"+
		"Content-Type: application/json\r\nContent-Length: 2\r\nExpect: 100-continue\r\n\r\n", token)
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	br := bufio.NewReader(conn)
	if line, err := br.ReadString('\n'); err != nil || !strings.Contains(line, "100 Continue") {
		t.Fatalf("answer %q, %v", line, err)
	}
	if _, err := br.ReadString('\n'); err != nil {
		t.Fatal(err)
	}

	stop()
	r.eventually("the drain", func() bool { return strings.Contains(r.logs.String(), "shutting down") })
	select {
	case code := <-done:
		t.Fatalf("the relay ended with %d while a request was in flight", code)
	case <-time.After(300 * time.Millisecond):
	}
	if _, err := io.WriteString(conn, "{}"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatalf("the request in flight got no answer: %v", err)
	}
	resp.Body.Close()
	if code := waitExit(r, done); code != 0 {
		t.Fatalf("exit code %d\n%s", code, r.logs)
	}
	// Closed cleanly: checkpointed, and free to rename on every platform.
	for _, s := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(r.db + s); !os.IsNotExist(err) {
			t.Errorf("relay.db%s is left: %v", s, err)
		}
	}
	if err := os.Rename(r.db, r.db+".moved"); err != nil {
		t.Error(err)
	}
}

// The exit codes the service control manager's recovery actions act on.
func TestServiceExitCodes(t *testing.T) {
	t.Run("restart after an update", func(t *testing.T) {
		r := newBareRelay(t)
		f := &fakeUpdater{healthy: make(chan struct{})}
		setVar(t, &startUpdater, func(context.Context, *slog.Logger, *config.Config, string) (updater, error) { return f, nil })
		_, done := startService(r, "-config", r.cfgPath)
		if code := waitExit(r, done); code != selfupdate.ExitRestart {
			t.Fatalf("exit code %d\n%s", code, r.logs)
		}
	})
	t.Run("no config", func(t *testing.T) {
		r := newBareRelay(t)
		_, done := startService(r, "-config", filepath.Join(t.TempDir(), "missing.json"))
		if code := waitExit(r, done); code != 1 || !strings.Contains(r.logs.String(), "level=ERROR") {
			t.Fatalf("exit code %d\n%s", code, r.logs)
		}
	})
	t.Run("bad flag", func(t *testing.T) {
		r := newBareRelay(t)
		_, done := startService(r, "-nope")
		if code := waitExit(r, done); code != 2 || !strings.Contains(r.logs.String(), "-nope") {
			t.Fatalf("exit code %d\n%s", code, r.logs)
		}
	})
}

// countingWriter counts the writes: each is one event of the event log.
type countingWriter struct {
	strings.Builder
	n int
}

func (w *countingWriter) Write(p []byte) (int, error) {
	w.n++
	return w.Builder.Write(p)
}

func TestRelayMainArguments(t *testing.T) {
	served := ""
	serve := func(configPath string, _ *slog.Logger) error { served = configPath; return nil }
	old := slog.Default()
	t.Cleanup(func() { slog.SetDefault(old) })
	for _, tc := range []struct {
		args           []string
		code           int
		stdout, stderr string
		served         string
	}{
		{[]string{"-config", "x.json"}, 0, "", "", "x.json"},
		{[]string{"-version"}, 0, "zeroaggro-relay ", "", ""},
		{[]string{"-h"}, 0, "", "-config", ""},
		{[]string{"-nope"}, 2, "", "-nope", ""},
		{[]string{"servcie", "stop"}, 2, "", "unexpected arguments", ""},
	} {
		served = ""
		var out strings.Builder
		errOut := &countingWriter{}
		code := relayMain(tc.args, &out, errOut, slog.New(slog.DiscardHandler), serve)
		if code != tc.code || served != tc.served || !strings.Contains(out.String(), tc.stdout) || !strings.Contains(errOut.String(), tc.stderr) {
			t.Errorf("%q: code %d, served %q, stdout %q, stderr %q", tc.args, code, served, out.String(), errOut.String())
		}
		if errOut.n > 1 {
			t.Errorf("%q: %d writes to stderr, want one event", tc.args, errOut.n)
		}
	}
}

// fakeManager records the calls to a serviceManager.
type fakeManager struct {
	calls  []string
	config winsvc.Config
	err    error
}

func (m *fakeManager) call(op, name string) error {
	m.calls = append(m.calls, op+" "+name)
	return m.err
}
func (m *fakeManager) Install(_ context.Context, c winsvc.Config) error {
	m.config = c
	return m.call("install", c.Name)
}
func (m *fakeManager) Uninstall(_ context.Context, name string) error {
	return m.call("uninstall", name)
}
func (m *fakeManager) Start(_ context.Context, name string) error { return m.call("start", name) }
func (m *fakeManager) Stop(_ context.Context, name string) error  { return m.call("stop", name) }

func TestServiceCommand(t *testing.T) {
	cfg := writeConfig(t, nil)
	relative := writeTemp(t, "relay.json", `{"db_path": "relay.db"}`)
	for _, tc := range []struct {
		name   string
		args   []string
		err    error
		code   int
		call   string
		output string
	}{
		{"install", []string{"install", "-config", cfg}, nil, 0, "install zeroaggro-relay", "start it with: zeroaggro-relay service start\n"},
		{"install by name", []string{"install", "-config", cfg, "-name", "relay2"}, nil, 0, "install relay2", "service start -name relay2\n"},
		{"uninstall", []string{"uninstall"}, nil, 0, "uninstall zeroaggro-relay", "uninstalled"},
		{"start", []string{"start"}, nil, 0, "start zeroaggro-relay", "is running"},
		{"stop by name", []string{"stop", "-name", "relay2"}, nil, 0, "stop relay2", "relay2 is stopped and disabled, also after a reboot; run it again with: zeroaggro-relay service start -name relay2\n"},
		{"failure", []string{"start"}, errors.New("access denied"), 1, "start zeroaggro-relay", "service start failed: access denied"},
		{"no operation", nil, nil, 2, "", "usage"},
		{"unknown operation", []string{"restart"}, nil, 2, "", "usage"},
		{"bad flag", []string{"stop", "-config", cfg}, nil, 2, "", "usage"},
		{"extra argument", []string{"stop", "relay2"}, nil, 2, "", "usage"},
		{"bad name", []string{"stop", "-name", `a\b`}, nil, 2, "", "invalid service name"},
		{"no config", []string{"install", "-config", cfg + ".missing"}, nil, 2, "", "cannot use this config"},
		{"relative db_path", []string{"install", "-config", relative}, nil, 2, "", "db_path"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &fakeManager{err: tc.err}
			var out strings.Builder
			code := runServiceCommand(t.Context(), tc.args, m, &out, &out)
			if got := strings.Join(m.calls, ","); code != tc.code || got != tc.call || !strings.Contains(out.String(), tc.output) {
				t.Errorf("code %d, calls %q, output %q", code, got, out.String())
			}
		})
	}
}

// The installed service finds its config from any directory, and Windows
// waits for it longer than the relay may take to stop.
func TestInstallServiceConfig(t *testing.T) {
	cfg := writeConfig(t, nil)
	t.Chdir(filepath.Dir(cfg))
	m := &fakeManager{}
	var out, errOut strings.Builder
	if code := runServiceCommand(t.Context(), []string{"install"}, m, &out, &errOut); code != 0 || errOut.Len() != 0 {
		t.Fatalf("code %d, stderr %q", code, errOut.String())
	}
	if len(m.config.Args) != 2 || m.config.Args[0] != "-config" || !filepath.IsAbs(m.config.Args[1]) || filepath.Base(m.config.Args[1]) != "relay.json" {
		t.Errorf("args = %q", m.config.Args)
	}
	if m.config.DisplayName != "ZeroAggro relay" || m.config.Description == "" {
		t.Errorf("config = %+v", m.config)
	}
	if !(shutdownTimeout < winsvc.StopWaitHint && winsvc.StopWaitHint < m.config.PreShutdownTimeout) {
		t.Errorf("drain %v, wait hint %v, preshutdown timeout %v: want them in rising order",
			shutdownTimeout, winsvc.StopWaitHint, m.config.PreShutdownTimeout)
	}
	if p := serviceProgram(nil); !p.PreShutdown || p.Name != defaultServiceName {
		t.Errorf("program = %+v", p)
	}
}

// A secret that only the service's environment has does not keep it from
// being installed, but the operator is told; the value never shows.
func TestInstallServiceWarnsAboutTheConfig(t *testing.T) {
	cfg := writeConfig(t, []any{map[string]any{
		"id": "nas", "type": "webhook",
		"webhook": map[string]any{"url": "https://nas.example/hook", "secret_env": "ZEROAGGRO_TEST_UNSET_SECRET"},
	}})
	m := &fakeManager{}
	var out, errOut strings.Builder
	if code := runServiceCommand(t.Context(), []string{"install", "-config", cfg}, m, &out, &errOut); code != 0 || len(m.calls) != 1 {
		t.Fatalf("code %d, calls %q, stderr %q", code, m.calls, errOut.String())
	}
	if !strings.Contains(errOut.String(), "WARN") || !strings.Contains(errOut.String(), "ZEROAGGRO_TEST_UNSET_SECRET") {
		t.Errorf("stderr = %q", errOut.String())
	}
}

func TestServiceCommandIsASubcommand(t *testing.T) {
	for _, args := range [][]string{nil, {"-config", "service"}, {"backup"}} {
		if _, ok := serviceCommand(args, io.Discard, io.Discard); ok {
			t.Errorf("%q ran the service command", args)
		}
	}
	var errOut strings.Builder
	if code, ok := serviceCommand([]string{"service"}, io.Discard, &errOut); !ok || code != 2 || !strings.Contains(errOut.String(), "usage") {
		t.Errorf("service: %d, %v, %q", code, ok, errOut.String())
	}
}
