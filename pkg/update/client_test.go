package update_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/update"
	"github.com/zeroaggro/zeroaggro/pkg/update/updatetest"
)

func newClient(t *testing.T, opts update.Options) *update.Client {
	t.Helper()
	if opts.Channel == "" {
		opts.Channel = update.ChannelStable
	}
	if opts.Now == nil {
		opts.Now = func() time.Time { return t0 }
	}
	c, err := update.NewClient(opts)
	if err != nil {
		t.Fatal(err)
	}
	update.SetRetryDelay(c, time.Millisecond)
	return c
}

// tlsServer starts a TLS test server and returns it with a client options
// skeleton pointing at it.
func tlsServer(t *testing.T, h http.HandlerFunc) (*httptest.Server, update.Options) {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	return srv, update.Options{FeedBaseURL: srv.URL + "/feed", HTTPClient: srv.Client()}
}

func feedClient(t *testing.T, feed *updatetest.Feed, ch update.Channel) *update.Client {
	return newClient(t, update.Options{FeedBaseURL: feed.BaseURL(), Channel: ch, Keys: feed.Keys(), HTTPClient: feed.HTTPClient()})
}

func TestCheckHappyPath(t *testing.T) {
	feed := updatetest.New(t)
	for _, ch := range []update.Channel{update.ChannelStable, update.ChannelEdge} {
		t.Run(string(ch), func(t *testing.T) {
			version := "v1.2.3"
			if ch == update.ChannelEdge {
				version = "v1.2.4-edge.42.g0a1b2c3"
			}
			m := updatetest.Manifest(ch, version, 7, t0)
			feed.Publish(m)
			c := feedClient(t, feed, ch)
			got, st, err := c.Check(context.Background(), update.State{})
			checkErr(t, err, nil)
			if !reflect.DeepEqual(got, m) || st.LastSerial != 7 || st.LastVersion != version {
				t.Fatalf("got %+v, state %+v", got, st)
			}
			_, st2, err := c.Check(context.Background(), st)
			checkErr(t, err, nil)
			if st2 != st {
				t.Fatalf("re-poll changed state: %+v -> %+v", st, st2)
			}
		})
	}
}

func TestCheckRejects(t *testing.T) {
	feed := updatetest.New(t)
	m := updatetest.Manifest(update.ChannelStable, "v1.2.3", 7, t0)
	feed.Publish(m)
	env := sign(t, m, newKey(t))

	t.Run("default keys fail closed", func(t *testing.T) {
		c := newClient(t, update.Options{FeedBaseURL: feed.BaseURL(), Channel: update.ChannelStable, HTTPClient: feed.HTTPClient()})
		_, st, err := c.Check(context.Background(), update.State{LastSerial: 3})
		if len(update.TrustedKeys()) == 0 {
			checkErr(t, err, update.ErrInvalidSignature)
			if st.LastSerial != 3 {
				t.Fatalf("on error the state must be prev, got %+v", st)
			}
		}
	})
	t.Run("empty key list fails closed", func(t *testing.T) {
		c := newClient(t, update.Options{FeedBaseURL: feed.BaseURL(), Keys: []update.PublicKey{}, HTTPClient: feed.HTTPClient()})
		_, _, err := c.Check(context.Background(), update.State{})
		checkErr(t, err, update.ErrInvalidSignature)
	})
	t.Run("signed by an untrusted key", func(t *testing.T) {
		feed.PublishRaw(update.ChannelEdge, env)
		c := feedClient(t, feed, update.ChannelEdge)
		_, _, err := c.Check(context.Background(), update.State{})
		checkErr(t, err, update.ErrInvalidSignature)
	})
	t.Run("stable served as edge", func(t *testing.T) {
		feed.PublishRaw(update.ChannelEdge, served(t, feed, update.ChannelStable))
		c := feedClient(t, feed, update.ChannelEdge)
		_, _, err := c.Check(context.Background(), update.State{})
		checkErr(t, err, update.ErrChannelMismatch)
	})
}

// served returns the envelope the feed currently serves for ch.
func served(t *testing.T, feed *updatetest.Feed, ch update.Channel) []byte {
	t.Helper()
	resp, err := feed.HTTPClient().Get(feed.BaseURL() + "/" + string(ch) + ".json")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(resp.Body); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestCheckRetry(t *testing.T) {
	k := newKey(t)
	env := sign(t, validManifest(), k)
	tests := []struct {
		name     string
		statuses []int // per request; 200 serves env
		requests int32
		want     error
		status   int
	}{
		{"404 then success", []int{404, 200}, 2, nil, 0},
		{"503 then success", []int{503, 200}, 2, nil, 0},
		{"500 twice", []int{500, 500, 200}, 2, nil, 500},
		{"404 twice", []int{404, 404, 200}, 2, nil, 404},
		{"403 is not retried", []int{403, 200}, 1, nil, 403},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var n atomic.Int32
			_, opts := tlsServer(t, func(w http.ResponseWriter, r *http.Request) {
				i := n.Add(1) - 1
				if s := tt.statuses[i]; s != 200 {
					w.WriteHeader(s)
					return
				}
				_, _ = w.Write(env)
			})
			opts.Keys = trust(k)
			_, _, err := newClient(t, opts).Check(context.Background(), update.State{})
			if got := n.Load(); got != tt.requests {
				t.Fatalf("requests = %d, want %d", got, tt.requests)
			}
			if tt.status == 0 {
				checkErr(t, err, nil)
				return
			}
			var he *update.HTTPError
			if !errors.As(err, &he) || he.Status != tt.status || !strings.HasSuffix(he.URL, "/feed/stable.json") {
				t.Fatalf("err = %v, want *HTTPError %d", err, tt.status)
			}
			for _, s := range []error{update.ErrInvalidEnvelope, update.ErrInvalidSignature, update.ErrTooLarge, update.ErrInsecureURL} {
				if errors.Is(err, s) {
					t.Fatalf("HTTPError matches %v", s)
				}
			}
		})
	}
}

func TestCheckRetryHonoursContext(t *testing.T) {
	_, opts := tlsServer(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404) })
	opts.Channel, opts.Now = update.ChannelStable, func() time.Time { return t0 }
	c, err := update.NewClient(opts) // real 2 s retry delay
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := c.Check(ctx, update.State{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestCheckBodyLimit(t *testing.T) {
	const limit = 256 << 10
	k := newKey(t)
	env := sign(t, validManifest(), k)
	pad := func(n int) []byte {
		return append(append([]byte(nil), env...), bytes.Repeat([]byte(" "), n-len(env))...)
	}
	tests := []struct {
		name          string
		size          int
		contentLength bool
		want          error
	}{
		{"exactly 256 KiB, chunked", limit, false, nil},
		{"exactly 256 KiB, with length", limit, true, nil},
		{"256 KiB + 1, chunked", limit + 1, false, update.ErrTooLarge},
		{"256 KiB + 1, with length", limit + 1, true, update.ErrTooLarge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := pad(tt.size)
			_, opts := tlsServer(t, func(w http.ResponseWriter, r *http.Request) {
				if tt.contentLength {
					w.Header().Set("Content-Length", strconv.Itoa(len(body)))
				} else {
					w.(http.Flusher).Flush()
				}
				_, _ = w.Write(body)
			})
			opts.Keys = trust(k)
			_, _, err := newClient(t, opts).Check(context.Background(), update.State{})
			checkErr(t, err, tt.want)
		})
	}
}

func TestNewClientOptions(t *testing.T) {
	tests := []struct {
		name string
		opts update.Options
		want error
	}{
		{"http base URL", update.Options{FeedBaseURL: "http://example.test/feed", Channel: update.ChannelStable}, update.ErrInsecureURL},
		{"relative base URL", update.Options{FeedBaseURL: "example.test/feed", Channel: update.ChannelStable}, update.ErrInsecureURL},
		{"unknown channel", update.Options{Channel: "beta"}, errors.New("any")},
		{"empty channel", update.Options{}, errors.New("any")},
		{"defaults", update.Options{Channel: update.ChannelEdge}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := update.NewClient(tt.opts)
			switch {
			case tt.want == nil:
				checkErr(t, err, nil)
			case tt.want.Error() == "any":
				if err == nil {
					t.Fatal("want error")
				}
			default:
				checkErr(t, err, tt.want)
			}
		})
	}
	// Released clients have it compiled in, so it never changes.
	if update.DefaultFeedBaseURL != "https://zeroaggro.com/feed/v1" {
		t.Fatalf("DefaultFeedBaseURL is %q", update.DefaultFeedBaseURL)
	}
	if err := update.ValidateFeedBaseURL(update.DefaultFeedBaseURL); err != nil {
		t.Fatalf("DefaultFeedBaseURL %q: %v", update.DefaultFeedBaseURL, err)
	}
}

func TestValidateFeedBaseURL(t *testing.T) {
	for _, tt := range []struct {
		url string
		ok  bool
	}{
		{"https://feed.example.test", true},
		{"https://feed.example.test:8443/a/b/", true},
		{"http://feed.example.test", false},
		{"HTTPS://feed.example.test", true}, // url.Parse lowercases the scheme
		{"feed.example.test/v1", false},
		{"/v1", false},
		{"https://", false},
		{"https://:443/v1", false},
		{"https://user:secret@feed.example.test", false},
		{"https://feed.example.test/v1?token=x", false},
		{"https://feed.example.test/v1?", false},
		{"https://feed.example.test/v1#frag", false},
		{"https://feed.example.test/%zz", false},
		{"", false},
	} {
		err := update.ValidateFeedBaseURL(tt.url)
		if (err == nil) != tt.ok {
			t.Errorf("%q: err = %v, want ok=%v", tt.url, err, tt.ok)
			continue
		}
		if err != nil && !errors.Is(err, update.ErrInsecureURL) {
			t.Errorf("%q: err = %v, want ErrInsecureURL", tt.url, err)
		}
		if err != nil && strings.Contains(err.Error(), "secret") {
			t.Errorf("%q: error leaks the URL: %v", tt.url, err)
		}
	}
	// NewClient applies the same rule.
	if _, err := update.NewClient(update.Options{FeedBaseURL: "https://feed.example.test/v1?x=1", Channel: update.ChannelStable}); !errors.Is(err, update.ErrInsecureURL) {
		t.Fatalf("NewClient with a query: %v", err)
	}
}

// redirectServer serves /hop/<n> as a redirect to /hop/<n-1> and /hop/0 as
// body.
func redirectServer(t *testing.T, body []byte) (*httptest.Server, update.Options) {
	return tlsServer(t, func(w http.ResponseWriter, r *http.Request) {
		n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/hop/"), "/stable.json"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if n == 0 {
			_, _ = w.Write(body)
			return
		}
		http.Redirect(w, r, fmt.Sprintf("/hop/%d/stable.json", n-1), http.StatusFound)
	})
}

func TestCheckRedirects(t *testing.T) {
	k := newKey(t)
	env := sign(t, validManifest(), k)
	srv, opts := redirectServer(t, env)
	opts.Keys = trust(k)
	callerClient := opts.HTTPClient

	for _, tt := range []struct {
		hops int
		want error
	}{{0, nil}, {5, nil}, {6, update.ErrInsecureURL}} {
		t.Run(fmt.Sprintf("%d hops", tt.hops), func(t *testing.T) {
			o := opts
			o.FeedBaseURL = fmt.Sprintf("%s/hop/%d", srv.URL, tt.hops)
			_, _, err := newClient(t, o).Check(context.Background(), update.State{})
			checkErr(t, err, tt.want)
		})
	}
	t.Run("https to http", func(t *testing.T) {
		plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(env) }))
		t.Cleanup(plain.Close)
		_, o := tlsServer(t, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, plain.URL+"/stable.json", http.StatusFound)
		})
		o.Keys = trust(k)
		_, _, err := newClient(t, o).Check(context.Background(), update.State{})
		checkErr(t, err, update.ErrInsecureURL)
	})
	if callerClient.CheckRedirect != nil {
		t.Fatal("NewClient mutated the caller's http.Client")
	}
}

func TestCheckCallerRedirectPolicyStillApplies(t *testing.T) {
	k := newKey(t)
	srv, opts := redirectServer(t, sign(t, validManifest(), k))
	opts.Keys = trust(k)
	opts.FeedBaseURL = srv.URL + "/hop/1"
	errStop := errors.New("caller says no")
	hc := *opts.HTTPClient
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return errStop }
	opts.HTTPClient = &hc
	_, _, err := newClient(t, opts).Check(context.Background(), update.State{})
	checkErr(t, err, errStop)
}

// artifactFixture is an artifact served by a custom handler.
type artifactFixture struct {
	data []byte
	art  update.Artifact
}

func newArtifact(size int) artifactFixture {
	data := bytes.Repeat([]byte("zeroaggro!"), size/10+1)[:size]
	sum := sha256.Sum256(data)
	return artifactFixture{data: data, art: update.Artifact{
		Component: update.ComponentAgent, OS: "linux", Arch: "amd64",
		SHA256: hex.EncodeToString(sum[:]), Size: int64(size),
	}}
}

func assertEmptyDir(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("dir holds %d entries after a failed download, first %s", len(entries), entries[0].Name())
	}
}

func TestDownloadHappyPath(t *testing.T) {
	feed := updatetest.New(t)
	data := bytes.Repeat([]byte{0, 1, 2, 3, 254, 255}, 50_000)
	a := feed.AddArtifact("zeroaggro-agent-linux-amd64", data)
	a.Component, a.OS, a.Arch = update.ComponentAgent, "linux", "amd64"
	dir := t.TempDir()

	path, err := feedClient(t, feed, update.ChannelStable).Download(context.Background(), a, dir)
	checkErr(t, err, nil)
	if filepath.Dir(path) != filepath.Clean(dir) || !strings.HasPrefix(filepath.Base(path), ".zeroaggro-update-") {
		t.Fatalf("path %s is not a temp file in %s", path, dir)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Fatal("downloaded bytes differ")
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if perm := fi.Mode().Perm(); perm != 0o600 {
			t.Fatalf("perm = %o, want 600", perm)
		}
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("dir holds %d entries, want 1", len(entries))
	}
}

func TestDownloadFailures(t *testing.T) {
	fx := newArtifact(100_000)
	tests := []struct {
		name    string
		handler func(w http.ResponseWriter, r *http.Request)
		want    error
		status  int
	}{
		{"tampered byte", func(w http.ResponseWriter, r *http.Request) {
			b := append([]byte(nil), fx.data...)
			b[len(b)/2] ^= 1
			_, _ = w.Write(b)
		}, update.ErrHashMismatch, 0},
		{"truncated, chunked", func(w http.ResponseWriter, r *http.Request) {
			w.(http.Flusher).Flush()
			_, _ = w.Write(fx.data[:len(fx.data)-1])
		}, update.ErrSizeMismatch, 0},
		{"truncated after announcing the full length", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", strconv.Itoa(len(fx.data)))
			_, _ = w.Write(fx.data[:len(fx.data)/2])
		}, update.ErrSizeMismatch, 0},
		{"one byte too many, chunked", func(w http.ResponseWriter, r *http.Request) {
			w.(http.Flusher).Flush()
			_, _ = w.Write(append(append([]byte(nil), fx.data...), 'x'))
		}, update.ErrTooLarge, 0},
		{"endless body without length", func(w http.ResponseWriter, r *http.Request) {
			w.(http.Flusher).Flush()
			chunk := bytes.Repeat([]byte("x"), 32<<10)
			for r.Context().Err() == nil {
				if _, err := w.Write(chunk); err != nil {
					return
				}
			}
		}, update.ErrTooLarge, 0},
		{"Content-Length larger than size", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", strconv.Itoa(len(fx.data)+1))
			_, _ = w.Write(append(append([]byte(nil), fx.data...), 'x'))
		}, update.ErrSizeMismatch, 0},
		{"Content-Length smaller than size", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", strconv.Itoa(len(fx.data)-1))
			_, _ = w.Write(fx.data[:len(fx.data)-1])
		}, update.ErrSizeMismatch, 0},
		{"404", func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }, nil, 404},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, opts := tlsServer(t, tt.handler)
			a := fx.art
			a.URL = srv.URL + "/artifact"
			dir := t.TempDir()
			path, err := newClient(t, opts).Download(context.Background(), a, dir)
			if path != "" {
				t.Fatalf("path = %q on error", path)
			}
			if tt.status != 0 {
				var he *update.HTTPError
				if !errors.As(err, &he) || he.Status != tt.status {
					t.Fatalf("err = %v, want *HTTPError %d", err, tt.status)
				}
			} else {
				checkErr(t, err, tt.want)
			}
			assertEmptyDir(t, dir)
		})
	}
}

func TestDownloadContextCancel(t *testing.T) {
	fx := newArtifact(100_000)
	started := make(chan struct{})
	srv, opts := tlsServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(fx.data)))
		_, _ = w.Write(fx.data[:len(fx.data)/2])
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
	})
	a := fx.art
	a.URL = srv.URL + "/artifact"
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-started
		cancel()
	}()
	path, err := newClient(t, opts).Download(ctx, a, dir)
	if path != "" || !errors.Is(err, context.Canceled) {
		t.Fatalf("path %q, err = %v, want context.Canceled", path, err)
	}
	assertEmptyDir(t, dir)
}

// TestDownloadStalled: a server that sends part of the body and then
// nothing must not hold Download forever (review 1, P2-1).
func TestDownloadStalled(t *testing.T) {
	fx := newArtifact(100_000)
	srv, opts := tlsServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(fx.data)))
		_, _ = w.Write(fx.data[:len(fx.data)/2])
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	a := fx.art
	a.URL = srv.URL + "/artifact"
	dir := t.TempDir()
	c := newClient(t, opts)
	update.SetDownloadIdle(c, 50*time.Millisecond)
	done := make(chan error, 1)
	go func() {
		path, err := c.Download(context.Background(), a, dir)
		if path != "" {
			err = errors.New("returned a path for a stalled download")
		}
		done <- err
	}()
	select {
	case err := <-done:
		checkErr(t, err, update.ErrDownloadTimeout)
	case <-time.After(10 * time.Second):
		t.Fatal("Download still blocked 10 s after the body stalled")
	}
	assertEmptyDir(t, dir)
}

// TestDownloadSlowButSteady: the idle timeout restarts with every chunk, so
// a body that keeps arriving completes even when it takes longer than one
// idle period in total.
func TestDownloadSlowButSteady(t *testing.T) {
	fx := newArtifact(10_000)
	srv, opts := tlsServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(fx.data)))
		for i := 0; i < len(fx.data); i += 1000 {
			_, _ = w.Write(fx.data[i : i+1000])
			w.(http.Flusher).Flush()
			time.Sleep(60 * time.Millisecond)
		}
	})
	a := fx.art
	a.URL = srv.URL + "/artifact"
	c := newClient(t, opts)
	// Each gap (60ms) is far below the idle limit, the whole body (~600ms)
	// far above it: only a per-read deadline passes this.
	update.SetDownloadIdle(c, 300*time.Millisecond)
	path, err := c.Download(context.Background(), a, t.TempDir())
	checkErr(t, err, nil)
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, fx.data) {
		t.Fatalf("read %d bytes, err %v", len(got), err)
	}
}

// TestDownloadCallerCause: a caller's own cancellation stays visible (and
// is not reported as a download timeout).
func TestDownloadCallerCause(t *testing.T) {
	fx := newArtifact(100_000)
	started := make(chan struct{})
	srv, opts := tlsServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(fx.data)))
		_, _ = w.Write(fx.data[:len(fx.data)/2])
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
	})
	a := fx.art
	a.URL = srv.URL + "/artifact"
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	go func() {
		<-started
		cancel(errors.New("shutting down"))
	}()
	_, err := newClient(t, opts).Download(ctx, a, t.TempDir())
	if !errors.Is(err, context.Canceled) || errors.Is(err, update.ErrDownloadTimeout) {
		t.Fatalf("err = %v, want context.Canceled and not ErrDownloadTimeout", err)
	}
}

func TestDownloadInsecure(t *testing.T) {
	fx := newArtifact(1000)
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(fx.data) }))
	t.Cleanup(plain.Close)
	srv, opts := tlsServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+"/artifact", http.StatusFound)
	})
	c := newClient(t, opts)

	t.Run("http artifact URL", func(t *testing.T) {
		a := fx.art
		a.URL = plain.URL + "/artifact"
		dir := t.TempDir()
		_, err := c.Download(context.Background(), a, dir)
		checkErr(t, err, update.ErrInsecureURL)
		assertEmptyDir(t, dir)
	})
	t.Run("redirect to http", func(t *testing.T) {
		a := fx.art
		a.URL = srv.URL + "/artifact"
		dir := t.TempDir()
		_, err := c.Download(context.Background(), a, dir)
		checkErr(t, err, update.ErrInsecureURL)
		assertEmptyDir(t, dir)
	})
	t.Run("invalid artifact", func(t *testing.T) {
		a := fx.art
		a.URL = srv.URL + "/artifact"
		a.SHA256 = "nope"
		_, err := c.Download(context.Background(), a, t.TempDir())
		checkErr(t, err, update.ErrInvalidManifest)
	})
}
