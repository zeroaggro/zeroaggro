// Package updatetest is a fake release feed for tests of update consumers:
// an httptest TLS server with its own signing key that serves signed
// channel envelopes and artifacts.
//
//	feed := updatetest.New(t)
//	a := feed.AddArtifact("zeroaggro-agent", binary)
//	a.Component, a.OS, a.Arch = update.ComponentAgent, "linux", "amd64"
//	m := updatetest.Manifest(update.ChannelStable, "v1.2.3", 1, time.Now())
//	m.Artifacts = []update.Artifact{a}
//	feed.Publish(m)
//	c, _ := update.NewClient(update.Options{
//		FeedBaseURL: feed.BaseURL(), Channel: update.ChannelStable,
//		Keys: feed.Keys(), HTTPClient: feed.HTTPClient(),
//	})
package updatetest

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// Feed is a running fake feed. Its methods are safe for concurrent use.
type Feed struct {
	t   testing.TB
	srv *httptest.Server
	key ed25519.PrivateKey

	mu    sync.Mutex
	files map[string][]byte // URL path → body
}

// New starts a fake feed with a fresh signing key; it is closed by
// t.Cleanup.
func New(t testing.TB) *Feed {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("updatetest: generate key: %v", err)
	}
	f := &Feed{t: t, key: key, files: map[string][]byte{}}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *Feed) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	body, ok := f.files[r.URL.Path]
	f.mu.Unlock()
	if !ok || r.Method != http.MethodGet {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = w.Write(body)
}

// Keys returns the feed's public key as the only trusted key.
func (f *Feed) Keys() []update.PublicKey {
	pub := f.key.Public().(ed25519.PublicKey)
	return []update.PublicKey{{ID: update.KeyID(pub), Key: pub}}
}

// HTTPClient returns a client that trusts the feed's TLS certificate.
func (f *Feed) HTTPClient() *http.Client { return f.srv.Client() }

// BaseURL is the feed base URL for update.Options.FeedBaseURL.
func (f *Feed) BaseURL() string { return f.srv.URL + "/feed" }

// AddArtifact serves data at <server>/artifacts/<name> and returns its
// URL, SHA-256 and size. The caller fills Component, OS and Arch.
func (f *Feed) AddArtifact(name string, data []byte) update.Artifact {
	path := "/artifacts/" + name
	f.set(path, append([]byte(nil), data...))
	sum := sha256.Sum256(data)
	return update.Artifact{URL: f.srv.URL + path, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))}
}

// Publish signs m with the feed key and serves it at
// <BaseURL>/<m.Channel>.json. An invalid m fails the test.
func (f *Feed) Publish(m update.Manifest) {
	f.t.Helper()
	env, err := update.Sign(m, f.key)
	if err != nil {
		f.t.Fatalf("updatetest: publish: %v", err)
	}
	f.PublishRaw(m.Channel, env)
}

// PublishRaw serves body unchanged at <BaseURL>/<channel>.json, e.g. a
// tampered envelope.
func (f *Feed) PublishRaw(channel update.Channel, body []byte) {
	f.set("/feed/"+string(channel)+".json", append([]byte(nil), body...))
}

func (f *Feed) set(path string, body []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[path] = body
}

// Manifest returns a valid manifest without artifacts for version on
// channel, issued at now (UTC, whole seconds) and expiring 30 days later.
// For edge, version must end in .g<sha7>; the commit starts with that sha7.
func Manifest(channel update.Channel, version string, serial uint64, now time.Time) update.Manifest {
	issued := now.UTC().Truncate(time.Second)
	sum := sha256.Sum256([]byte(version))
	commit := hex.EncodeToString(sum[:])[:40]
	if i := strings.LastIndex(version, ".g"); channel == update.ChannelEdge && i >= 0 && len(version)-i-2 == 7 {
		commit = version[i+2:] + commit[7:]
	}
	return update.Manifest{
		ManifestVersion: 1,
		Channel:         channel,
		Serial:          serial,
		IssuedAt:        issued,
		ExpiresAt:       issued.Add(30 * 24 * time.Hour),
		Version:         version,
		Commit:          commit,
		Protocol:        update.ProtocolCompat{Version: protocol.Version, MinSupported: protocol.MinSupportedVersion},
		Artifacts:       []update.Artifact{},
	}
}
