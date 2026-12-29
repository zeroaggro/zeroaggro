package telegram

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/sink"
)

// TestSinkClassification pins how every Telegram error the receivers tell
// apart maps onto the shared sink helpers. The columns are the rules the
// receivers used before the helpers existed: IsPermanent (cloud worker,
// relay "refused"), IsUnavailable (relay "down"), the cleanup's 429 rule
// (StatusCode or ErrorCode 429), RetryAfter, and the cleanup's chat-refused
// rule (a non-temporary 401, 403, or a 400 naming a gone chat).
func TestSinkClassification(t *testing.T) {
	transport := &redactedError{msg: "telegram: sendMessage: EOF", err: io.EOF}
	for _, tc := range []struct {
		name                         string
		err                          error
		permanent, unavailable, rate bool
		hold                         time.Duration // 0: none
		gone                         bool
	}{
		{name: "nil"},
		{name: "chat not found", err: &APIError{StatusCode: 400, ErrorCode: 400, Description: "Bad Request: chat not found"}, permanent: true, gone: true},
		{name: "group upgraded", err: &APIError{StatusCode: 400, ErrorCode: 400, Description: "Bad Request: group chat was upgraded to a supergroup chat"}, permanent: true, gone: true},
		{name: "chat_id empty", err: &APIError{StatusCode: 400, ErrorCode: 400, Description: "Bad Request: chat_id is empty"}, permanent: true, gone: true},
		{name: "message refusal", err: &APIError{StatusCode: 400, ErrorCode: 400, Description: "Bad Request: message can't be deleted"}, permanent: true},
		{name: "revoked token", err: &APIError{StatusCode: 401, ErrorCode: 401, Description: "Unauthorized"}, permanent: true, gone: true},
		{name: "bot kicked", err: &APIError{StatusCode: 403, ErrorCode: 403, Description: "Forbidden: bot was kicked"}, permanent: true, gone: true},
		{name: "refusal, status only from error_code", err: &APIError{StatusCode: 200, ErrorCode: 403}, permanent: true, gone: true},
		{name: "wrapped refusal", err: fmt.Errorf("deliver: %w", &APIError{StatusCode: 403, ErrorCode: 403}), permanent: true, gone: true},
		{name: "not a Bot API reply (403 page)", err: &APIError{StatusCode: 403}, unavailable: true},
		{name: "flood with retry_after", err: fmt.Errorf("x: %w", &APIError{StatusCode: 429, ErrorCode: 429, RetryAfter: time.Minute}), unavailable: true, rate: true, hold: time.Minute},
		{name: "flood without retry_after", err: &APIError{StatusCode: 429, ErrorCode: 429}, unavailable: true, rate: true},
		{name: "proxy 429", err: &APIError{StatusCode: 429}, unavailable: true, rate: true},
		{name: "server error", err: &APIError{StatusCode: 502, ErrorCode: 502}, unavailable: true},
		{name: "unreadable result", err: &APIError{Method: "sendMessage", StatusCode: 200, Description: "unreadable result"}, unavailable: true},
		{name: "transport", err: transport, unavailable: true},
		{name: "wrapped transport", err: fmt.Errorf("x: %w", transport), unavailable: true},
		{name: "transport timeout", err: &redactedError{msg: "timeout", err: context.DeadlineExceeded}, unavailable: true},
		{name: "cancelled by the caller", err: &redactedError{msg: "canceled", err: context.Canceled}},
		{name: "bare cancel", err: context.Canceled},
		{name: "bare deadline", err: context.DeadlineExceeded},
		{name: "net error", err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}},
		{name: "invalid message ID", err: fmt.Errorf("x: %w", sink.ErrInvalidMessageID)},
		{name: "local error", err: errors.New("telegram: sendMessage: encode request: boom")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := sink.IsPermanent(tc.err); got != tc.permanent {
				t.Errorf("IsPermanent = %v, want %v", got, tc.permanent)
			}
			if got := sink.IsUnavailable(tc.err); got != tc.unavailable {
				t.Errorf("IsUnavailable = %v, want %v", got, tc.unavailable)
			}
			if got := sink.IsRateLimited(tc.err); got != tc.rate {
				t.Errorf("IsRateLimited = %v, want %v", got, tc.rate)
			}
			if d, ok := sink.RetryAfter(tc.err); ok != (tc.hold > 0) || d != tc.hold {
				t.Errorf("RetryAfter = %v, %v; want %v", d, ok, tc.hold)
			}
			if got := sink.IsTargetGone(tc.err); got != tc.gone {
				t.Errorf("IsTargetGone = %v, want %v", got, tc.gone)
			}
		})
	}
}
