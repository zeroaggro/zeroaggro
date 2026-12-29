package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/hostupdate"
)

func TestExitCodes(t *testing.T) {
	for o, want := range map[hostupdate.Outcome]int{
		hostupdate.OutcomeOK:         0,
		hostupdate.OutcomeFailed:     1,
		hostupdate.OutcomeRolledBack: 3,
		hostupdate.OutcomeBusy:       75,
		"":                           1,
		"something new":              1,
	} {
		if got := exitCode(o); got != want {
			t.Errorf("exitCode(%q) = %d, want %d", o, got, want)
		}
	}
}

func TestRunUsage(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run(t.Context(), []string{"-version"}, &out, &errOut); code != 0 || !strings.HasPrefix(out.String(), "zeroaggro-updater ") {
		t.Fatalf("-version: %d %q %q", code, out.String(), errOut.String())
	}
	for _, args := range [][]string{{"-nope"}, {"extra"}, {"-interval", "1m"}, {"-interval", "2h"}, {"-interval", "1h", "-clear-backoff"}} {
		if code := run(t.Context(), args, &out, &errOut); code != exitUsage {
			t.Errorf("%v: exit %d, want %d", args, code, exitUsage)
		}
	}
}

func TestRunRefusesABadConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "updater.yaml")
	if err := os.WriteFile(path, []byte("component: cloud\nsurprise: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := run(t.Context(), []string{"-config", path}, &out, &errOut); code != exitUsage {
		t.Fatalf("exit %d, want %d: %s", code, exitUsage, errOut.String())
	}
	want := "surprise"
	if runtime.GOOS == "windows" {
		want = "only on the Linux"
	}
	if !strings.Contains(errOut.String(), want) {
		t.Errorf("log %q does not mention %q", errOut.String(), want)
	}
}

// The sidecar loop runs again after the interval plus a jitter, returns the
// last run's code once stopped, and ends on a bad config only at the start.
func TestLoop(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	codes := []int{exitFailed, exitUsage, exitRolledBack, exitOK}
	var ran []int
	var waits []time.Duration
	runOnce := func() int {
		c := codes[len(ran)]
		ran = append(ran, c)
		return c
	}
	sleep := func(ctx context.Context, d time.Duration) error {
		waits = append(waits, d)
		if len(waits) == len(codes) {
			cancel()
			return ctx.Err()
		}
		return nil
	}
	if code := loop(ctx, log, time.Hour, runOnce, sleep); code != exitOK {
		t.Fatalf("exit %d, want the last run's %d", code, exitOK)
	}
	if !slices.Equal(ran, codes) {
		t.Fatalf("runs %v", ran)
	}
	for _, w := range waits {
		if w < time.Hour || w > time.Hour+maxJitter {
			t.Fatalf("waits %v", waits)
		}
	}
	// A stop during a run: no sleep, the run's code.
	ctx2, cancel2 := context.WithCancel(t.Context())
	if code := loop(ctx2, log, minInterval, func() int { cancel2(); return exitRolledBack }, sleep); code != exitRolledBack {
		t.Fatalf("stopped during a run: exit %d", code)
	}
	// A bad config at the first run ends it.
	if code := loop(t.Context(), log, minInterval, func() int { return exitUsage }, func(context.Context, time.Duration) error {
		t.Fatal("slept after a bad first config")
		return nil
	}); code != exitUsage {
		t.Fatalf("bad first config: exit %d", code)
	}
	for range 1000 {
		if j := jitter(minInterval); j < 0 || j > minInterval/4 {
			t.Fatalf("jitter(%v) = %v", minInterval, j)
		}
		if j := jitter(maxInterval); j < 0 || j > maxJitter {
			t.Fatalf("jitter(%v) = %v", maxInterval, j)
		}
	}
}

func TestContainerIDFromMountinfo(t *testing.T) {
	id := strings.Repeat("ab", 32)
	raw := "1301 1300 0:330 / / rw,relatime master:9 - overlay overlay rw\n" +
		"1310 1301 254:1 /docker/containers/" + id + "/resolv.conf /etc/resolv.conf rw,relatime - ext4 /dev/vda1 rw\n" +
		"1311 1301 254:1 /docker/containers/" + id + "/hostname /etc/hostname rw,relatime - ext4 /dev/vda1 rw\n"
	if got := containerIDFromMountinfo([]byte(raw)); got != id {
		t.Fatalf("ID %q, want %q", got, id)
	}
	if got := containerIDFromMountinfo([]byte("25 1 8:1 / / rw - ext4 /dev/sda1 rw\n")); got != "" {
		t.Fatalf("ID %q on a host", got)
	}
}

// The shipped example must stay a valid config.
func TestExampleConfigParses(t *testing.T) {
	raw, err := os.ReadFile("updater.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := hostupdate.ParseConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Component != "cloud" || cfg.Compose.OverrideFile == "" {
		t.Errorf("example config %+v", cfg)
	}
}
