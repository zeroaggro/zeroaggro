package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/sink"
	"github.com/zeroaggro/zeroaggro/pkg/sink/telegram"
)

// Issue #35 item 1: only sink and transport failures pause the sink; a
// local error is a bug, logged as one, and leaves the sink running.
func TestSinkFailureClassification(t *testing.T) {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name      string
		err       error
		want      sinkFailure
		wantPause time.Duration // 0: not paused
	}{
		{"refusal", &telegram.APIError{StatusCode: 400, ErrorCode: 400, Description: "Bad Request: chat not found"}, sinkRefused, 0},
		{"server error", &telegram.APIError{StatusCode: 502, ErrorCode: 502}, sinkDown, BackoffBase},
		{"flood control", fmt.Errorf("deliver: %w", &telegram.APIError{StatusCode: 429, ErrorCode: 429, RetryAfter: time.Minute}), sinkDown, time.Minute},
		{"not a Bot API reply", &telegram.APIError{StatusCode: 403}, sinkDown, BackoffBase},
		{"local context error", context.DeadlineExceeded, localFailure, 0},
		{"local encoding error", errors.New("telegram: sendMessage: encode request: json: unsupported value"), localFailure, 0},
		{"unknown event kind", fmt.Errorf("sink: unknown event kind %q", "bogus"), localFailure, 0},
		{"invalid message ID", fmt.Errorf("telegram: %w", sink.ErrInvalidMessageID), localFailure, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyFailure(tc.err); got != tc.want {
				t.Fatalf("classifyFailure(%v) = %v, want %v", tc.err, got, tc.want)
			}
			var logs bytes.Buffer
			e := &Engine{
				now:    func() time.Time { return now },
				log:    slog.New(slog.NewTextHandler(&logs, nil)),
				paused: map[string]time.Time{},
			}
			if got := e.onSinkError("telegram:1", "issue-1", tc.err, now); got != tc.want {
				t.Fatalf("onSinkError = %v, want %v", got, tc.want)
			}
			if until, paused := e.paused["telegram:1"]; tc.wantPause == 0 && paused {
				t.Fatalf("sink paused until %v for a %s", until, tc.name)
			} else if tc.wantPause > 0 && !until.Equal(now.Add(tc.wantPause)) {
				t.Fatalf("sink paused until %v, want %v", until, now.Add(tc.wantPause))
			}
			if bug := strings.Contains(logs.String(), "level=ERROR"); bug != (tc.want == localFailure) {
				t.Fatalf("logged as a bug: %v, want %v; logs: %s", bug, tc.want == localFailure, logs.String())
			}
		})
	}
}
