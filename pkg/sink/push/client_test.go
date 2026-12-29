package push

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/sink"
)

func newTestClient(t *testing.T, srv *httptest.Server, o ClientOptions) *Client {
	t.Helper()
	if o.Service == "" {
		o.Service = "svc"
	}
	c, err := NewClient(srv.Client(), o)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestClientDo(t *testing.T) {
	var got struct {
		method, ct, ua, key string
		body                string
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got.method, got.ct, got.ua, got.key, got.body = r.Method, r.Header.Get("Content-Type"), r.Header.Get("User-Agent"), r.Header.Get("X-Key"), string(b)
		_, _ = io.WriteString(w, `{"id":7}`+strings.Repeat(" ", 10000))
	}))
	defer srv.Close()
	c := newTestClient(t, srv, ClientOptions{UserAgent: "ZA/1", MaxResponseBytes: 64})
	resp, err := c.Do(context.Background(), "open", Request{
		Method: http.MethodPost, URL: srv.URL + "/m", Header: http.Header{"X-Key": {"k"}}, JSON: map[string]int{"a": 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 || len(resp.Body) != 64 || !strings.HasPrefix(string(resp.Body), `{"id":7}`) {
		t.Errorf("resp %d %q", resp.StatusCode, resp.Body)
	}
	if got.method != "POST" || got.ct != "application/json" || got.ua != "ZA/1" || got.key != "k" || got.body != `{"a":1}` {
		t.Errorf("request %+v", got)
	}
}

func TestClientFailedStatus(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"error":"body-secret"}`)
	}))
	defer srv.Close()
	c := newTestClient(t, srv, ClientOptions{Service: "ntfy"})
	resp, err := c.Do(context.Background(), "open", Request{Method: http.MethodPost, URL: srv.URL + "/?q=query-secret"})
	var he *HTTPError
	if !errors.As(err, &he) || he.StatusCode != 429 || resp == nil || !strings.Contains(string(resp.Body), "body-secret") {
		t.Fatalf("err %v resp %+v", err, resp)
	}
	if d, ok := sink.RetryAfter(err); !ok || d != 30*time.Second {
		t.Errorf("RetryAfter %v %v", d, ok)
	}
	if err.Error() != "ntfy: open: HTTP 429" {
		t.Errorf("text %q", err)
	}
}

func TestClientRefusesRedirects(t *testing.T) {
	var hits atomic.Int32
	target := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer target.Close()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", target.URL+"/stolen")
		w.WriteHeader(http.StatusFound)
	}))
	defer srv.Close()
	hc := srv.Client()
	c, err := NewClient(hc, ClientOptions{Service: "svc"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Do(context.Background(), "open", Request{Method: http.MethodPost, URL: srv.URL})
	if !sink.IsPermanent(err) || strings.Contains(err.Error(), "stolen") || hits.Load() != 0 {
		t.Fatalf("err %v hits %d", err, hits.Load())
	}
	if hc.CheckRedirect != nil {
		t.Error("caller's client was changed")
	}
}

func TestClientTimeout(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-block }))
	defer srv.Close()
	defer close(block)
	c := newTestClient(t, srv, ClientOptions{Timeout: 50 * time.Millisecond})
	_, err := c.Do(context.Background(), "open", Request{Method: http.MethodGet, URL: srv.URL})
	if !errors.Is(err, context.DeadlineExceeded) || sink.IsPermanent(err) || !sink.IsUnavailable(err) {
		t.Fatalf("err %v", err)
	}
}

func TestClientEncodeAndBuildErrors(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	c := newTestClient(t, srv, ClientOptions{})
	if _, err := c.Do(context.Background(), "open", Request{Method: "POST", URL: srv.URL, JSON: func() {}}); err == nil || sink.IsUnavailable(err) {
		t.Errorf("encode: %v", err)
	}
	if _, err := c.Do(context.Background(), "open", Request{Method: "BAD METHOD", URL: srv.URL}); err == nil || sink.IsUnavailable(err) {
		t.Errorf("build: %v", err)
	}
}

func TestNewClientValidates(t *testing.T) {
	if _, err := NewClient(nil, ClientOptions{Service: "s"}); err == nil {
		t.Error("nil client accepted")
	}
	if _, err := NewClient(&http.Client{}, ClientOptions{}); err == nil {
		t.Error("empty service accepted")
	}
	if _, err := NewClient(&http.Client{}, ClientOptions{Service: "s", Timeout: -1}); err == nil {
		t.Error("negative timeout accepted")
	}
}

// A body longer than the read limit is marked truncated, and decoding it
// is an unexpected answer, never a silently cut JSON value.
func TestClientTruncatedBody(t *testing.T) {
	long := `{"id":7,"message":"` + strings.Repeat("x", 200) + `"}`
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/long" {
			_, _ = io.WriteString(w, long)
			return
		}
		_, _ = io.WriteString(w, `{"id":7}`)
	}))
	defer srv.Close()
	c := newTestClient(t, srv, ClientOptions{Service: "gotify", MaxResponseBytes: 64})
	var v struct{ ID int }

	resp, err := c.Do(context.Background(), "open", Request{Method: http.MethodPost, URL: srv.URL + "/long"})
	if err != nil || !resp.Truncated || len(resp.Body) != 64 {
		t.Fatalf("resp %+v err %v", resp, err)
	}
	err = c.DecodeJSON("open", resp, &v)
	if sink.ErrorKindOf(err) != "server_error" || sink.IsPermanent(err) || !errors.Is(err, ErrUnexpectedResponse) {
		t.Fatalf("decode truncated: %v", err)
	}

	resp, err = c.Do(context.Background(), "open", Request{Method: http.MethodPost, URL: srv.URL + "/short"})
	if err != nil || resp.Truncated {
		t.Fatalf("resp %+v err %v", resp, err)
	}
	if err := c.DecodeJSON("open", resp, &v); err != nil || v.ID != 7 {
		t.Fatalf("decode: %v %+v", err, v)
	}
	// Exactly at the limit is not truncated.
	c = newTestClient(t, srv, ClientOptions{MaxResponseBytes: int64(len(`{"id":7}`))})
	if resp, err := c.Do(context.Background(), "open", Request{Method: http.MethodPost, URL: srv.URL + "/short"}); err != nil || resp.Truncated {
		t.Fatalf("at limit: %+v %v", resp, err)
	}
	if err := c.DecodeJSON("open", &Response{StatusCode: 200, Body: []byte("nope")}, &v); !errors.Is(err, ErrUnexpectedResponse) {
		t.Errorf("bad JSON: %v", err)
	}
	// A cut body is refused even when its start happens to be valid JSON.
	if err := c.DecodeJSON("open", &Response{StatusCode: 200, Body: []byte(`{"id":7}`), Truncated: true}, &v); !errors.Is(err, ErrUnexpectedResponse) {
		t.Errorf("truncated valid JSON: %v", err)
	}
}

func TestClientForm(t *testing.T) {
	var ct, body string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		ct, body = r.Header.Get("Content-Type"), string(b)
	}))
	defer srv.Close()
	c := newTestClient(t, srv, ClientOptions{})
	if _, err := c.Do(context.Background(), "cancel", Request{Method: http.MethodPost, URL: srv.URL, Form: url.Values{"token": {"a b&c"}}}); err != nil {
		t.Fatal(err)
	}
	if ct != "application/x-www-form-urlencoded" || body != "token=a+b%26c" {
		t.Errorf("%q %q", ct, body)
	}
	if _, err := c.Do(context.Background(), "x", Request{Method: http.MethodPost, URL: srv.URL, Form: url.Values{}, JSON: 1}); err == nil {
		t.Error("JSON and Form together accepted")
	}
}
