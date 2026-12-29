package push

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
)

var testNow = time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)

func TestStatusClassification(t *testing.T) {
	for _, tc := range []struct {
		code                                      int
		kind                                      api.SinkErrorKind
		permanent, unavailable, gone, ratelimited bool
	}{
		{301, api.SinkRejected, true, false, false, false},
		{304, api.SinkRejected, true, false, false, false},
		{400, api.SinkRejected, true, false, false, false},
		{401, api.SinkAuthFailed, true, false, true, false},
		{403, api.SinkAuthFailed, true, false, true, false},
		{404, api.SinkNotFound, true, false, true, false},
		{405, api.SinkRejected, true, false, false, false},
		{408, api.SinkTimeout, false, true, false, false},
		{410, api.SinkNotFound, true, false, true, false},
		{413, api.SinkRejected, true, false, false, false},
		{422, api.SinkRejected, true, false, false, false},
		{425, api.SinkServerError, false, true, false, false},
		{429, api.SinkRateLimited, false, true, false, true},
		{500, api.SinkServerError, false, true, false, false},
		{502, api.SinkServerError, false, true, false, false},
		{503, api.SinkServerError, false, true, false, false},
	} {
		t.Run(fmt.Sprint(tc.code), func(t *testing.T) {
			var err error = fmt.Errorf("wrapped: %w", &HTTPError{Service: "svc", Op: "open", StatusCode: tc.code})
			if got := sink.ErrorKindOf(err); got != tc.kind {
				t.Errorf("kind = %q, want %q", got, tc.kind)
			}
			if sink.IsPermanent(err) != tc.permanent || sink.IsUnavailable(err) != tc.unavailable ||
				sink.IsTargetGone(err) != tc.gone || sink.IsRateLimited(err) != tc.ratelimited {
				t.Errorf("permanent=%v unavailable=%v gone=%v ratelimited=%v", sink.IsPermanent(err),
					sink.IsUnavailable(err), sink.IsTargetGone(err), sink.IsRateLimited(err))
			}
			if want := fmt.Sprintf("wrapped: svc: open: HTTP %d", tc.code); err.Error() != want {
				t.Errorf("text %q, want %q", err, want)
			}
		})
	}
}

// A set Kind wins over the status, and permanence, rate limiting and
// target-gone follow it (Slack answers 200 with ok:false).
func TestKindOverride(t *testing.T) {
	for _, tc := range []struct {
		kind                                      api.SinkErrorKind
		permanent, unavailable, gone, ratelimited bool
	}{
		{api.SinkAuthFailed, true, false, true, false},
		{api.SinkNotFound, true, false, true, false},
		{api.SinkRejected, true, false, false, false},
		{api.SinkInvalidConfig, true, false, false, false},
		{api.SinkBlockedAddress, true, false, false, false},
		{api.SinkTLSError, true, false, false, false},
		{api.SinkRateLimited, false, true, false, true},
		{api.SinkServerError, false, true, false, false},
		{api.SinkTimeout, false, true, false, false},
		{api.SinkUnreachable, false, true, false, false},
	} {
		for _, status := range []int{200, 400, 429, 503} {
			t.Run(fmt.Sprintf("%s/%d", tc.kind, status), func(t *testing.T) {
				err := error(&HTTPError{Service: "slack", Op: "open", StatusCode: status, Kind: tc.kind})
				if got := sink.ErrorKindOf(err); got != tc.kind {
					t.Errorf("kind = %q", got)
				}
				if sink.IsPermanent(err) != tc.permanent || sink.IsUnavailable(err) != tc.unavailable ||
					sink.IsTargetGone(err) != tc.gone || sink.IsRateLimited(err) != tc.ratelimited {
					t.Errorf("permanent=%v unavailable=%v gone=%v ratelimited=%v", sink.IsPermanent(err),
						sink.IsUnavailable(err), sink.IsTargetGone(err), sink.IsRateLimited(err))
				}
				if want := fmt.Sprintf("slack: open: HTTP %d: %s", status, tc.kind); err.Error() != want {
					t.Errorf("text %q, want %q", err, want)
				}
			})
		}
	}
}

// Every kind the sinks API knows is covered by permanentKind's answer.
func TestEveryKindHasAPermanence(t *testing.T) {
	temporary := map[api.SinkErrorKind]bool{api.SinkRateLimited: true, api.SinkServerError: true, api.SinkTimeout: true, api.SinkUnreachable: true, api.SinkOK: true}
	for _, k := range api.SinkErrorKinds {
		if permanentKind(k) == temporary[k] {
			t.Errorf("%s: permanent = %v", k, permanentKind(k))
		}
	}
}

// The hold can come from the body: the caller sets RetryAfter, and
// RetryDelay caps it.
func TestRetryAfterFromBody(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  time.Duration
		want time.Duration
	}{
		{"discord float seconds", Seconds(1.5), 1500 * time.Millisecond},
		{"matrix ms", 2500 * time.Millisecond, 2500 * time.Millisecond},
		{"capped", 3 * time.Hour, MaxRetryAfter},
		{"none", 0, 0},
		{"negative", -time.Second, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := error(&HTTPError{Service: "discord", Op: "open", StatusCode: 429, RetryAfter: tc.set})
			d, ok := sink.RetryAfter(err)
			if d != tc.want || ok != (tc.want > 0) {
				t.Fatalf("RetryAfter = %v, %v; want %v", d, ok, tc.want)
			}
		})
	}
}

func TestSeconds(t *testing.T) {
	for in, want := range map[float64]time.Duration{
		0.25: 250 * time.Millisecond, 2: 2 * time.Second, 0: 0, -1: 0,
		math.NaN(): 0, math.Inf(1): MaxRetryAfter, 1e12: MaxRetryAfter,
	} {
		if got := Seconds(in); got != want {
			t.Errorf("Seconds(%v) = %v, want %v", in, got, want)
		}
	}
}

func TestParseRetryAfter(t *testing.T) {
	for _, tc := range []struct {
		name, header string
		want         time.Duration
	}{
		{"seconds", "120", 2 * time.Minute},
		{"spaces", " 7 ", 7 * time.Second},
		{"http date", testNow.Add(90 * time.Second).Format(http.TimeFormat), 90 * time.Second},
		{"capped seconds", "999999999999", MaxRetryAfter},
		{"capped date", testNow.Add(48 * time.Hour).Format(http.TimeFormat), MaxRetryAfter},
		{"past date", testNow.Add(-time.Minute).Format(http.TimeFormat), 0},
		{"zero", "0", 0},
		{"negative", "-5", 0},
		{"garbage", "soon", 0},
		{"missing", "", 0},
	} {
		if got := ParseRetryAfter(tc.header, testNow); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

type permanentErr struct{}

func (permanentErr) Error() string     { return "blocked: 10.0.0.1 is not a public address" }
func (permanentErr) IsPermanent() bool { return true }

func TestTransportFailures(t *testing.T) {
	urlErr := &url.Error{Op: "Post", URL: "https://h.example/x?token=query-secret", Err: errors.New("connection refused")}
	for _, tc := range []struct {
		name                   string
		err                    error
		kind                   api.SinkErrorKind
		permanent, unavailable bool
	}{
		{"refused", urlErr, api.SinkUnreachable, false, true},
		{"blocked", fmt.Errorf("dial: %w", permanentErr{}), api.SinkRejected, true, false},
		{"deadline", context.DeadlineExceeded, api.SinkTimeout, false, true},
		{"cancelled", context.Canceled, api.SinkUnreachable, false, false},
		{"unexpected answer", ErrUnexpectedResponse, api.SinkServerError, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := error(&HTTPError{Service: "svc", Op: "open", Err: tc.err})
			if got := sink.ErrorKindOf(err); got != tc.kind {
				t.Errorf("kind = %q, want %q", got, tc.kind)
			}
			if sink.IsPermanent(err) != tc.permanent || sink.IsUnavailable(err) != tc.unavailable {
				t.Errorf("permanent=%v unavailable=%v", sink.IsPermanent(err), sink.IsUnavailable(err))
			}
			if strings.Contains(err.Error(), "query-secret") || strings.Contains(err.Error(), "h.example") {
				t.Errorf("text leaks the URL: %v", err)
			}
			if !errors.Is(err, tc.err) {
				t.Error("cause not wrapped")
			}
		})
	}
}

// A 2xx with a broken answer is server_error and temporary, even with a
// status attached.
func TestUnexpectedResponseWithStatus(t *testing.T) {
	err := error(&HTTPError{Service: "gotify", Op: "open", StatusCode: 200, Err: ErrUnexpectedResponse})
	if sink.ErrorKindOf(err) != api.SinkServerError || sink.IsPermanent(err) || !sink.IsUnavailable(err) {
		t.Fatalf("kind=%s permanent=%v", sink.ErrorKindOf(err), sink.IsPermanent(err))
	}
	if want := "gotify: open: HTTP 200: unexpected response"; err.Error() != want {
		t.Errorf("text %q", err)
	}
}
