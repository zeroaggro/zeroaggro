package main

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/config"
	"github.com/zeroaggro/zeroaggro/internal/relay/engine"
	"github.com/zeroaggro/zeroaggro/internal/relay/store"
	"github.com/zeroaggro/zeroaggro/pkg/buildinfo"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// The heartbeat as run wires it: the relay's own store, engine and updater
// decide whether one is sent and what it says.
func TestCloudBeatWiring(t *testing.T) {
	setVar(t, &buildinfo.Version, "v1.4.0")
	status := protocol.UpdateStatus{Mode: protocol.UpdateModeNotify, Channel: protocol.UpdateChannelStable,
		State: "update_available", AvailableVersion: "v1.5.0"}
	collectors := []protocol.CollectorHealth{
		{Kind: protocol.CollectorKindHomeAssistant, Total: 1}, {Kind: protocol.CollectorKindIMAP, Total: 1}}

	for _, tc := range []struct {
		name string
		upd  updater
		// broken breaks the relay before its first heartbeat.
		broken func(t *testing.T, cfg *config.Config, st *store.Store)
		// silent is part of the logged reason for sending none; empty
		// expects a heartbeat with update.
		silent string
		update *protocol.UpdateStatus
	}{
		{name: "self-updating", upd: &statusUpdater{st: status}, update: &status},
		{name: "no updater"},
		{name: "database does not answer", silent: "database is closed",
			broken: func(t *testing.T, _ *config.Config, st *store.Store) {
				if err := st.Close(); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "directory takes no file", silent: "write-probe",
			broken: func(_ *testing.T, cfg *config.Config, _ *store.Store) {
				cfg.DBPath = filepath.Join(filepath.Dir(cfg.DBPath), "gone", "relay.db")
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sent := make(chan protocol.Heartbeat, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, err := protocol.DecodeBatch(r.Body)
				if err != nil {
					t.Errorf("heartbeat: %v", err)
				}
				select {
				case sent <- b.Heartbeat:
				default:
				}
				w.WriteHeader(http.StatusAccepted)
			}))
			defer srv.Close()
			logged := make(chan string, 1)
			log := slog.New(slog.NewTextHandler(writerFunc(func(p []byte) (int, error) {
				select {
				case logged <- string(p):
				default:
				}
				return len(p), nil
			}), &slog.HandlerOptions{Level: slog.LevelWarn}))

			cfg := loadExample(t)
			cfg.DBPath = filepath.Join(t.TempDir(), "relay.db")
			cfg.Cloud = &config.Cloud{URL: srv.URL, Token: config.NewSecret("za_ag_cloud-token-0123456789"), Interval: time.Minute, Hostname: "attic"}
			st, err := store.Open(t.Context(), cfg.DBPath, cfg.ProjectID, store.Options{})
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			quiet := slog.New(slog.DiscardHandler)
			eng, err := engine.New(engine.Options{Config: cfg, Store: st, Logger: quiet, Collectors: collectorSpecs(cfg, quiet)})
			if err != nil {
				t.Fatal(err)
			}
			if tc.broken != nil {
				tc.broken(t, cfg, st)
			}
			beat, err := newCloudBeat(cfg, st.Ready, tc.upd, eng, log)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() { defer close(done); beat.Run(ctx) }()
			defer func() { cancel(); <-done }()

			// The first beat either arrives or is logged as not sent.
			select {
			case hb := <-sent:
				if tc.silent != "" {
					t.Fatalf("a broken relay sent a heartbeat: %+v", hb)
				}
				if hb.AgentVersion != "v1.4.0" || hb.Hostname != "attic" {
					t.Errorf("heartbeat = %+v", hb)
				}
				if !reflect.DeepEqual(hb.Update, tc.update) {
					t.Errorf("update status = %+v, want %+v", hb.Update, tc.update)
				}
				if !reflect.DeepEqual(hb.Collectors, collectors) {
					t.Errorf("collectors = %+v, want %+v", hb.Collectors, collectors)
				}
			case line := <-logged:
				if tc.silent == "" || !strings.Contains(line, "the relay is not ready") || !strings.Contains(line, tc.silent) {
					t.Fatalf("no heartbeat: %s", line)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("neither a heartbeat nor a reason for sending none")
			}
		})
	}
}

// Without a cloud block the relay has no heartbeat to the cloud.
func TestNoCloudBeatWithoutCloud(t *testing.T) {
	beat, err := newCloudBeat(&config.Config{}, nil, nil, nil, slog.New(slog.DiscardHandler))
	if beat != nil || err != nil {
		t.Fatalf("newCloudBeat = %v, %v; want nil, nil", beat, err)
	}
}
