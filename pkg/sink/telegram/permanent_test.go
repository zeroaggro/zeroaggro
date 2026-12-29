package telegram

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
)

func TestIsPermanent(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"bad request", &APIError{StatusCode: 400, ErrorCode: 400, Description: "Bad Request: chat not found"}, true},
		{"revoked token", &APIError{StatusCode: 401, ErrorCode: 401, Description: "Unauthorized"}, true},
		{"bot kicked", &APIError{StatusCode: 403, ErrorCode: 403, Description: "Forbidden: bot was kicked"}, true},
		{"wrapped refusal", fmt.Errorf("deliver: %w", &APIError{StatusCode: 403, ErrorCode: 403}), true},
		{"flood control", &APIError{StatusCode: 429, ErrorCode: 429, RetryAfter: time.Second}, false},
		{"server error", &APIError{StatusCode: 502, ErrorCode: 502}, false},
		{"not a Bot API reply", &APIError{StatusCode: 403}, false},
		{"timeout", context.DeadlineExceeded, false},
		{"cancelled", context.Canceled, false},
		{"net error", &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}, false},
		{"dns error", &net.DNSError{Err: "no such host", Name: "api.telegram.org", IsNotFound: true}, false},
		{"invalid message ID", fmt.Errorf("x: %w", sink.ErrInvalidMessageID), false},
		{"other", errors.New("boom"), false},
	} {
		if got := sink.IsPermanent(tc.err); got != tc.want {
			t.Errorf("%s: IsPermanent(%v) = %v, want %v", tc.name, tc.err, got, tc.want)
		}
	}
}

// Transport failures of the real client are temporary: a receiver must keep
// retrying through a network outage, not give up (regression: classifying
// with net.Error.Temporary made "connection refused" permanent).
func TestTransportFailuresAreNotPermanent(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedURL := "http://" + ln.Addr().String()
	ln.Close()

	hangUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			conn.Close()
		}
	}))
	t.Cleanup(hangUp.Close)

	for name, base := range map[string]string{"closed port": closedURL, "connection closed without reply": hangUp.URL} {
		c, err := NewClient(ClientConfig{BotToken: testToken, BaseURL: base, HTTPClient: &http.Client{Timeout: 5 * time.Second}})
		if err != nil {
			t.Fatal(err)
		}
		s, err := NewSink(c, Options{ChatID: testChatID})
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.Open(ctx, testIssue(protocol.SeverityCritical), true)
		if err == nil {
			t.Fatalf("%s: Open succeeded", name)
		}
		if sink.IsPermanent(err) {
			t.Errorf("%s: IsPermanent(%v) = true, want false", name, err)
		}
		if !sink.IsUnavailable(err) {
			t.Errorf("%s: IsUnavailable(%v) = false, want true", name, err)
		}
		if _, ok := sink.RetryAfter(err); ok {
			t.Errorf("%s: RetryAfter set for a transport error", name)
		}
	}
}

func TestIsUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"refusal", &APIError{StatusCode: 400, ErrorCode: 400, Description: "Bad Request: chat not found"}, false},
		{"flood control", &APIError{StatusCode: 429, ErrorCode: 429, RetryAfter: time.Second}, true},
		{"server error", fmt.Errorf("deliver: %w", &APIError{StatusCode: 502, ErrorCode: 502}), true},
		{"not a Bot API reply", &APIError{StatusCode: 403}, true},
		{"transport", &redactedError{msg: "telegram: sendMessage: EOF", err: io.EOF}, true},
		{"transport timeout", &redactedError{msg: "telegram: sendMessage: timeout", err: context.DeadlineExceeded}, true},
		{"cancelled by the caller", &redactedError{msg: "telegram: sendMessage: canceled", err: context.Canceled}, false},
		{"bare context error", context.DeadlineExceeded, false},
		{"invalid message ID", fmt.Errorf("x: %w", sink.ErrInvalidMessageID), false},
		{"local error", errors.New("telegram: sendMessage: encode request: boom"), false},
	} {
		if got := sink.IsUnavailable(tc.err); got != tc.want {
			t.Errorf("%s: IsUnavailable(%v) = %v, want %v", tc.name, tc.err, got, tc.want)
		}
	}
}

// A 200 reply whose result cannot be used leaves the call's outcome
// unknown: it is a Bot API failure (temporary, sink unavailable), not a
// local error.
func TestUnreadableResultIsUnavailable(t *testing.T) {
	for name, body := range map[string]string{
		"result not an object": `{"ok":true,"result":"x"}`,
		"no message_id":        `{"ok":true,"result":{}}`,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, body)
		}))
		c, err := NewClient(ClientConfig{BotToken: testToken, BaseURL: srv.URL, HTTPClient: srv.Client()})
		if err != nil {
			t.Fatal(err)
		}
		s, err := NewSink(c, Options{ChatID: testChatID})
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.Open(ctx, testIssue(protocol.SeverityCritical), true)
		srv.Close()
		if err == nil || sink.IsPermanent(err) || !sink.IsUnavailable(err) {
			t.Errorf("%s: Open err = %v (permanent %v, unavailable %v), want a temporary unavailable error", name, err, sink.IsPermanent(err), sink.IsUnavailable(err))
		}
	}
}

// Every method that takes a stored message ID rejects a malformed one with
// sink.ErrInvalidMessageID, without any API call.
func TestInvalidMessageIDIsSentinel(t *testing.T) {
	s, f := newTestSink(t)
	is := testIssue(protocol.SeverityWarn)
	const bad = sink.MessageID("not-a-number")
	_, errUpdate := s.Update(ctx, bad, is, false)
	_, errNotify := s.Update(ctx, bad, is, true)
	_, errRefresh := s.Refresh(ctx, bad, testNow.Add(-100*time.Hour), is)
	errResolve := s.Resolve(ctx, bad, is)
	for name, err := range map[string]error{"Update": errUpdate, "Update(notify)": errNotify, "Refresh": errRefresh, "Resolve": errResolve} {
		if !errors.Is(err, sink.ErrInvalidMessageID) {
			t.Errorf("%s: err = %v, want sink.ErrInvalidMessageID", name, err)
		}
		if sink.IsPermanent(err) {
			t.Errorf("%s: an invalid ID is not a Telegram refusal", name)
		}
	}
	wantMethods(t, f)
}
