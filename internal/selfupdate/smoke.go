package selfupdate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// smokeTimeout bounds each run of the staged binary (a var for tests).
var smokeTimeout = 10 * time.Second

// errSmokeTimeout marks a smoke test that did not finish in time. That may
// be a slow or busy machine (or a virus scanner holding a fresh .exe), so
// the version is tried again at the next check and blamed only after
// maxSmokeTimeouts; any other smoke test failure is deterministic and
// blames it at once.
var errSmokeTimeout = errors.New("smoke test timed out")

// maxSmokeTimeouts is how many timed-out smoke tests of one version (in
// one process) blame it as failed.
const maxSmokeTimeouts = 3

// maxSmokeOutput caps what is kept of the staged binary's output.
const maxSmokeOutput = 4 << 10

// execFunc runs a binary and returns its stdout; a non-zero exit is an
// error carrying (a bounded part of) stderr. It is the seam between the
// smoke test and real processes.
type execFunc func(ctx context.Context, path string, args ...string) ([]byte, error)

// runProcess is the production execFunc.
func runProcess(ctx context.Context, path string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, path, args...)
	var stdout, stderr capBuffer
	stdout.max, stderr.max = maxSmokeOutput, maxSmokeOutput
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = 2 * time.Second
	err := cmd.Run()
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			err = fmt.Errorf("%w: %s", err, msg)
		}
	}
	return stdout.Bytes(), err
}

// capBuffer keeps the first max bytes written and discards the rest.
type capBuffer struct {
	bytes.Buffer
	max int
}

func (b *capBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.Len(); room > 0 {
		b.Buffer.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

// smokeTest runs the staged binary before it may replace the live one:
// "<staged> -version" must print "zeroaggro-<component> <version> " and
// "<staged> -update-selftest [-config <cfg>]" must exit 0 (it loads the
// config and reads the update state; RunSelfTest).
func smokeTest(ctx context.Context, run execFunc, component, staged, version, configPath string) error {
	vctx, cancel := context.WithTimeout(ctx, smokeTimeout)
	out, err := run(vctx, staged, "-version")
	timedOut := errors.Is(vctx.Err(), context.DeadlineExceeded)
	cancel()
	if err != nil {
		if timedOut {
			return fmt.Errorf("%w: -version did not finish within %s", errSmokeTimeout, smokeTimeout)
		}
		return fmt.Errorf("-version: %w", err)
	}
	line, _, _ := strings.Cut(string(out), "\n")
	if want := "zeroaggro-" + component + " " + version + " "; !strings.HasPrefix(line, want) {
		return fmt.Errorf("-version printed %q, want prefix %q", truncate(line, 120), want)
	}
	args := []string{"-update-selftest"}
	if configPath != "" {
		args = append(args, "-config", configPath)
	}
	sctx, cancel := context.WithTimeout(ctx, smokeTimeout)
	defer cancel()
	if _, err := run(sctx, staged, args...); err != nil {
		if errors.Is(sctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("%w: -update-selftest did not finish within %s", errSmokeTimeout, smokeTimeout)
		}
		return fmt.Errorf("-update-selftest: %w", err)
	}
	return nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
