package release_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/release"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// ciFixture is a fixture used the way the CI job uses the signer: a
// directory of release files with SHA256SUMS, a key file and the live feed.
type ciFixture struct {
	*fixture
	dir string // release files
}

func newCIFixture(t *testing.T) *ciFixture {
	release.SetCIFeedRetryDelay(t, time.Millisecond)
	return &ciFixture{fixture: newFixture(t), dir: t.TempDir()}
}

func (f *ciFixture) opts() release.Options {
	return release.Options{HTTPClient: f.srv.Client(), Now: f.clock}
}

func (f *ciFixture) key() string { return filepath.Join(f.cfg.KeysDir, "current.key") }

func (f *ciFixture) feedURL(c update.Channel) string {
	return f.srv.URL + "/feed/" + string(c) + ".json"
}

func (f *ciFixture) req(tag string) release.CISignRequest {
	return release.CISignRequest{
		Tag: tag, ArtifactsDir: f.dir, ArtifactURL: release.DefaultCIArtifactURL,
		LiveFeedURL: f.feedURL(update.ChannelStable), KeyFile: f.key(), RepoDir: f.repo,
	}
}

func (f *ciFixture) refreshReq(c update.Channel) release.CIRefreshRequest {
	return release.CIRefreshRequest{Channel: c, LiveFeedURL: f.feedURL(c), KeyFile: f.key()}
}

// ciFiles are the files a stable manifest names, of a release's assets.
func ciFiles(version string) []string {
	var out []string
	for _, comp := range []string{"agent", "relay"} {
		for _, p := range [][2]string{{"linux", "amd64"}, {"linux", "arm64"}, {"windows", "amd64"}} {
			out = append(out, release.ArtifactFileName(comp, version, p[0], p[1]))
		}
	}
	return append(out, release.ArtifactFileName("updater", version, "linux", "amd64"), release.ArtifactFileName("updater", version, "linux", "arm64"))
}

// build writes the release files of version and their SHA256SUMS, plus a
// listed file the manifest does not name.
func (f *ciFixture) build(version string) {
	f.t.Helper()
	var sums strings.Builder
	for _, name := range append(ciFiles(version), "install.sh") {
		body := []byte("binary " + name + " " + version)
		f.put(name, body)
		fmt.Fprintf(&sums, "%s  %s\n", sha256Hex(body), name)
	}
	f.put("SHA256SUMS", []byte(sums.String()))
}

func (f *ciFixture) put(name string, body []byte) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, name), body, 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// tagged commits, tags the commit with msg and builds the files.
func (f *ciFixture) tagged(tag, msg string) string {
	f.t.Helper()
	c := f.commit("release " + tag)
	f.tag(tag, c, msg)
	f.build(tag)
	return c
}

// signLive signs tag and publishes the envelope as the live feed.
func (f *ciFixture) signLive(tag string) update.Manifest {
	f.t.Helper()
	env, err := release.SignCI(ctx, f.req(tag), f.opts())
	if err != nil {
		f.t.Fatal(err)
	}
	f.setFile("/feed/stable.json", env)
	m, _ := f.verify(env, update.ChannelStable, update.State{})
	return m
}

func TestSignCIFirstRelease(t *testing.T) {
	f := newCIFixture(t)
	c := f.tagged("v1.2.0", "Release\n\nSecurity-Forced: true\nMin-Update-From: v1.0.0\n")
	env, err := release.SignCI(ctx, f.req("v1.2.0"), f.opts())
	if err != nil {
		t.Fatal(err)
	}
	m, _ := f.verify(env, update.ChannelStable, update.State{})
	if m.Version != "v1.2.0" || m.Commit != c || m.Serial != uint64(f.clock().Unix()) ||
		!m.IssuedAt.Equal(f.clock()) || !m.ExpiresAt.Equal(f.clock().Add(30*24*time.Hour)) {
		t.Errorf("manifest %+v", m)
	}
	if m.Protocol != (update.ProtocolCompat{Version: 2, MinSupported: 1}) || !m.SecurityForced || m.MinUpdateFrom != "v1.0.0" {
		t.Errorf("protocol %+v, forced %v, min_update_from %q", m.Protocol, m.SecurityForced, m.MinUpdateFrom)
	}
	if m.ReleaseNotesURL != "https://github.com/zeroaggro/zeroaggro/releases/tag/v1.2.0" {
		t.Errorf("release notes %q", m.ReleaseNotesURL)
	}
	if len(m.Images) != 0 {
		t.Errorf("images %+v: the job has no digest to vouch for", m.Images)
	}
	var names []string
	for _, a := range append(slices.Clone(m.Artifacts), m.Tools...) {
		name := release.ArtifactFileName(a.Component, m.Version, a.OS, a.Arch)
		body, err := os.ReadFile(filepath.Join(f.dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if a.SHA256 != sha256Hex(body) || a.Size != int64(len(body)) ||
			a.URL != "https://github.com/zeroaggro/zeroaggro/releases/download/v1.2.0/"+name {
			t.Errorf("%s: %+v", name, a)
		}
		names = append(names, name)
	}
	if !slices.Equal(names, ciFiles("v1.2.0")) {
		t.Errorf("files %v", names)
	}
}

// TestSignCICheckout signs from a clone like the job's: main only as
// refs/remotes/origin/main, and a local main that is not trusted.
func TestSignCICheckout(t *testing.T) {
	f := newCIFixture(t)
	f.tagged("v1.0.0", "release")
	f.git("checkout", "--quiet", "-b", "side")
	side := f.commit("not on main")
	f.tag("v1.1.0", side, "release")
	f.git("checkout", "--quiet", "main")

	clone := filepath.Join(t.TempDir(), "clone")
	f.git("clone", "--quiet", f.repo, clone)
	f.git("-C", clone, "checkout", "--quiet", "--detach")
	f.git("-C", clone, "branch", "--force", "main", side)

	req := f.req("v1.0.0")
	req.RepoDir = clone
	if _, err := release.SignCI(ctx, req, f.opts()); err != nil {
		t.Errorf("tag on origin's main: %v", err)
	}
	f.build("v1.1.0")
	req.Tag = "v1.1.0"
	if _, err := release.SignCI(ctx, req, f.opts()); err == nil || !strings.Contains(err.Error(), "not on main") {
		t.Errorf("tag only on the local main: %v", err)
	}
}

func TestSignCIUpgrade(t *testing.T) {
	f := newCIFixture(t)
	f.tagged("v1.0.0", "release")
	first := f.signLive("v1.0.0")

	// The clock has not moved: the serial still does.
	c := f.tagged("v1.1.0", "release")
	second := f.signLive("v1.1.0")
	if second.Version != "v1.1.0" || second.Commit != c || second.Serial != first.Serial+1 {
		t.Errorf("after serial %d: %+v", first.Serial, second)
	}

	// A re-run signs the same release again.
	f.advance(time.Minute)
	if again := f.signLive("v1.1.0"); again.Version != "v1.1.0" || again.Serial <= second.Serial {
		t.Errorf("re-run: %+v", again)
	}

	f.build("v1.0.0")
	env, err := release.SignCI(ctx, f.req("v1.0.0"), f.opts())
	if !errors.Is(err, release.ErrSuperseded) || env != nil {
		t.Errorf("older tag: %v, envelope %q", err, env)
	}
}

func TestSignCIRefusesHistory(t *testing.T) {
	t.Run("not a descendant of the live release", func(t *testing.T) {
		f := newCIFixture(t)
		old := f.commit("old")
		f.tagged("v1.0.0", "release")
		f.signLive("v1.0.0")
		f.tag("v1.1.0", old, "release")
		f.build("v1.1.0")
		refuseCI(t, f, f.req("v1.1.0"), "")
	})
	t.Run("moved tag", func(t *testing.T) {
		f := newCIFixture(t)
		f.tagged("v1.0.0", "release")
		f.signLive("v1.0.0")
		f.git("tag", "-d", "v1.0.0")
		f.tagged("v1.0.0", "release")
		refuseCI(t, f, f.req("v1.0.0"), "already signed for commit")
	})
	t.Run("lightweight tag", func(t *testing.T) {
		f := newCIFixture(t)
		f.git("tag", "v1.0.0", f.commit("release"))
		f.build("v1.0.0")
		refuseCI(t, f, f.req("v1.0.0"), "lightweight")
	})
	t.Run("missing tag", func(t *testing.T) {
		f := newCIFixture(t)
		f.build("v1.0.0")
		refuseCI(t, f, f.req("v1.0.0"), "not found")
	})
	t.Run("misspelt trailer", func(t *testing.T) {
		f := newCIFixture(t)
		f.tagged("v1.0.0", "release\n\nSecurity-Forced: maybe\n")
		refuseCI(t, f, f.req("v1.0.0"), "")
	})
	t.Run("migrations moved", func(t *testing.T) {
		f := newCIFixture(t)
		f.git("mv", relayMigrations+"0001_init.sql", "public/internal/relay/0001_init.sql")
		f.tagged("v1.0.0", "release")
		refuseCI(t, f, f.req("v1.0.0"), "has no migrations")
	})
}

// refuseCI expects SignCI to fail with want in the message, as a refusal
// and not as a superseded release.
func refuseCI(t *testing.T, f *ciFixture, req release.CISignRequest, want string) {
	t.Helper()
	env, err := release.SignCI(ctx, req, f.opts())
	if err == nil || env != nil || errors.Is(err, release.ErrSuperseded) || !strings.Contains(err.Error(), want) {
		t.Fatalf("error %v (want %q), envelope %q", err, want, env)
	}
}

// TestSignCILiveFeed: only a 404 means "no feed yet".
func TestSignCILiveFeed(t *testing.T) {
	f := newCIFixture(t)
	f.tagged("v1.0.0", "release")
	f.signLive("v1.0.0")
	live := f.file("/feed/stable.json")
	f.tagged("v1.1.0", "release")

	for name, body := range map[string][]byte{
		"tampered":     tamper(t, live),
		"not JSON":     []byte("<html>"),
		"empty":        {},
		"other signer": signedByOther(t, f),
	} {
		t.Run(name, func(t *testing.T) {
			f.setFile("/feed/stable.json", body)
			refuseCI(t, f, f.req("v1.1.0"), "")
			if _, err := release.RefreshCI(ctx, f.refreshReq(update.ChannelStable), f.opts()); err == nil || errors.Is(err, release.ErrNothingToRefresh) {
				t.Errorf("refresh: %v", err)
			}
		})
	}
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusInternalServerError} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
			defer srv.Close()
			opts := f.opts()
			opts.HTTPClient = srv.Client()
			req := f.req("v1.1.0")
			req.LiveFeedURL = srv.URL + "/stable.json"
			if env, err := release.SignCI(ctx, req, opts); err == nil || env != nil {
				t.Errorf("signed over a live feed answering %d", status)
			}
		})
	}
	t.Run("missing for a moment", func(t *testing.T) {
		// Replacing the published file leaves a gap; signing in it must
		// not lose the floor.
		calls := 0
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls++; calls == 1 {
				http.NotFound(w, r)
				return
			}
			w.Write(live)
		}))
		defer srv.Close()
		opts := f.opts()
		opts.HTTPClient = srv.Client()
		req := f.req("v1.1.0")
		req.LiveFeedURL = srv.URL + "/stable.json"
		env, err := release.SignCI(ctx, req, opts)
		if err != nil {
			t.Fatal(err)
		}
		if m, _ := f.verify(env, update.ChannelStable, update.State{}); m.Serial != uint64(f.clock().Unix())+1 {
			t.Errorf("serial %d ignores the live feed", m.Serial)
		}
	})
}

// tamper changes the envelope's payload and keeps its signature.
func tamper(t *testing.T, env []byte) []byte {
	t.Helper()
	i := strings.Index(string(env), `"payload":`)
	if i < 0 {
		t.Fatalf("no payload in %q", env)
	}
	out := slices.Clone(env)
	at := i + len(`"payload":`) + 40
	if out[at] == 'A' {
		out[at] = 'B'
	} else {
		out[at] = 'A'
	}
	return out
}

// signedByOther is a valid envelope of a key nobody trusts.
func signedByOther(t *testing.T, f *ciFixture) []byte {
	t.Helper()
	g := newCIFixture(t)
	g.now = f.clock()
	g.tagged("v1.0.0", "release")
	g.signLive("v1.0.0")
	return g.file("/feed/stable.json")
}

func TestSignCIKeyFile(t *testing.T) {
	f := newCIFixture(t)
	f.tagged("v1.0.0", "release")
	missing := f.req("v1.0.0")
	missing.KeyFile = filepath.Join(f.dir, "nope.key")
	refuseCI(t, f, missing, "key")
	f.put("bad.key", []byte("not a key\n"))
	if err := os.Chmod(filepath.Join(f.dir, "bad.key"), 0o600); err != nil {
		t.Fatal(err)
	}
	bad := f.req("v1.0.0")
	bad.KeyFile = filepath.Join(f.dir, "bad.key")
	refuseCI(t, f, bad, "")

	if runtime.GOOS == "windows" {
		t.Skip("no unix modes")
	}
	f.signLive("v1.0.0")
	for mode, ok := range map[os.FileMode]bool{0o400: true, 0o600: true, 0o440: false, 0o604: false, 0o644: false, 0o700: false} {
		if err := os.Chmod(f.key(), mode); err != nil {
			t.Fatal(err)
		}
		_, err := release.SignCI(ctx, f.req("v1.0.0"), f.opts())
		_, rerr := release.RefreshCI(ctx, f.refreshReq(update.ChannelStable), f.opts())
		if (err == nil) != ok || (rerr == nil) != ok {
			t.Errorf("mode %04o: sign %v, refresh %v", mode, err, rerr)
		}
		if !ok && (err == nil || !strings.Contains(err.Error(), "0400 or 0600")) {
			t.Errorf("mode %04o: %v", mode, err)
		}
	}
}

func TestSignCIArtifacts(t *testing.T) {
	const v = "v1.0.0"
	agent := release.ArtifactFileName("agent", v, "linux", "amd64")
	sums := func(f *ciFixture) string {
		b, err := os.ReadFile(filepath.Join(f.dir, "SHA256SUMS"))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	cases := []struct {
		name string
		edit func(f *ciFixture)
		want string
	}{
		{"no SHA256SUMS", func(f *ciFixture) { os.Remove(filepath.Join(f.dir, "SHA256SUMS")) }, "SHA256SUMS"},
		{"empty SHA256SUMS", func(f *ciFixture) { f.put("SHA256SUMS", nil) }, "does not list"},
		{"changed file", func(f *ciFixture) { f.put(agent, []byte("evil")) }, "has SHA-256"},
		{"changed file the manifest does not name", func(f *ciFixture) { f.put("install.sh", []byte("evil")) }, "has SHA-256"},
		{"missing file", func(f *ciFixture) { os.Remove(filepath.Join(f.dir, agent)) }, "artifact missing"},
		{"unlisted file", func(f *ciFixture) {
			var keep []string
			for _, l := range strings.SplitAfter(sums(f), "\n") {
				if !strings.Contains(l, agent) {
					keep = append(keep, l)
				}
			}
			f.put("SHA256SUMS", []byte(strings.Join(keep, "")))
		}, "does not list"},
		{"listed twice", func(f *ciFixture) {
			s := sums(f)
			f.put("SHA256SUMS", []byte(s+s[:strings.Index(s, "\n")+1]))
		}, "twice"},
		{"path outside the directory", func(f *ciFixture) {
			f.put("SHA256SUMS", []byte(sums(f)+strings.Repeat("a", 64)+"  ../secret\n"))
		}, "malformed"},
		{"upper-case hash", func(f *ciFixture) { f.put("SHA256SUMS", []byte(strings.ToUpper(sums(f)))) }, "malformed"},
		{"empty file", func(f *ciFixture) {
			f.put("empty.bin", nil)
			f.put("SHA256SUMS", []byte(sums(f)+sha256Hex(nil)+"  empty.bin\n"))
		}, "is empty"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newCIFixture(t)
			f.tagged(v, "release")
			tc.edit(f)
			refuseCI(t, f, f.req(v), tc.want)
		})
	}
}

func TestRefreshCI(t *testing.T) {
	f := newCIFixture(t)
	for _, c := range []update.Channel{update.ChannelStable, update.ChannelEdge} {
		if env, err := release.RefreshCI(ctx, f.refreshReq(c), f.opts()); !errors.Is(err, release.ErrNothingToRefresh) || env != nil {
			t.Fatalf("%s without a feed: %v", c, err)
		}
	}
	f.tagged("v1.0.0", "release")
	old := f.signLive("v1.0.0")

	refresh := func() update.Manifest {
		t.Helper()
		env, err := release.RefreshCI(ctx, f.refreshReq(update.ChannelStable), f.opts())
		if err != nil {
			t.Fatal(err)
		}
		m, _ := f.verify(env, update.ChannelStable, update.State{})
		return m
	}
	if m := refresh(); m.Serial != old.Serial+1 {
		t.Errorf("same second: serial %d after %d", m.Serial, old.Serial)
	}
	// Also when the live manifest has expired: that is what refresh is for.
	f.advance(40 * 24 * time.Hour)
	m := refresh()
	if m.Serial != uint64(f.clock().Unix()) || !m.IssuedAt.Equal(f.clock()) || !m.ExpiresAt.Equal(f.clock().Add(30*24*time.Hour)) {
		t.Errorf("serial %d, issued %s, expires %s", m.Serial, m.IssuedAt, m.ExpiresAt)
	}
	m.Serial, m.IssuedAt, m.ExpiresAt = old.Serial, old.IssuedAt, old.ExpiresAt
	if fmt.Sprintf("%+v", m) != fmt.Sprintf("%+v", old) {
		t.Errorf("refresh changed more:\n%+v\n%+v", m, old)
	}

	// The stable envelope at the edge address is not an edge feed.
	f.setFile("/feed/edge.json", f.file("/feed/stable.json"))
	if _, err := release.RefreshCI(ctx, f.refreshReq(update.ChannelEdge), f.opts()); err == nil || errors.Is(err, release.ErrNothingToRefresh) {
		t.Errorf("stable envelope as edge: %v", err)
	}
}

// TestCIKeyRotation walks through "Rotate in CI signing mode" of
// docs/release-signing.md: the secret changes from the current to the next key
// while keys.go still names both, so the live feed stays the floor.
func TestCIKeyRotation(t *testing.T) {
	f := newCIFixture(t)
	current := f.pubs[0]
	nextFile := filepath.Join(t.TempDir(), "next.key")
	next, err := release.GenerateKeyFile(nextFile)
	if err != nil {
		t.Fatal(err)
	}
	offline, err := release.GenerateKeyFile(filepath.Join(t.TempDir(), "offline.key"))
	if err != nil {
		t.Fatal(err)
	}
	release.SetCITrustedKeys(t, current, next)
	f.tagged("v1.0.0", "release")
	f.tagged("v1.1.0", "release")
	old := f.signLive("v1.1.0")
	oldFeed := f.file("/feed/stable.json")

	// The secret is now the next key. Everything below must verify with it
	// alone: clients of the coming release no longer trust the old key.
	f.pubs = []update.PublicKey{next}
	signReq := func(tag string) release.CISignRequest {
		r := f.req(tag)
		r.KeyFile = nextFile
		return r
	}
	refreshReq := f.refreshReq(update.ChannelStable)
	refreshReq.KeyFile = nextFile

	t.Run("refresh", func(t *testing.T) {
		env, err := release.RefreshCI(ctx, refreshReq, f.opts())
		if err != nil {
			t.Fatal(err)
		}
		m, _ := f.verify(env, update.ChannelStable, update.State{})
		if m.Version != old.Version || m.Commit != old.Commit || m.Serial != old.Serial+1 {
			t.Errorf("after %+v: %+v", old, m)
		}
		f.setFile("/feed/stable.json", env)
	})
	t.Run("release without a refresh", func(t *testing.T) {
		live := f.file("/feed/stable.json")
		defer f.setFile("/feed/stable.json", live)
		f.setFile("/feed/stable.json", oldFeed)
		f.build("v1.0.0")
		if _, err := release.SignCI(ctx, signReq("v1.0.0"), f.opts()); !errors.Is(err, release.ErrSuperseded) {
			t.Errorf("older release: %v", err)
		}
		f.build("v1.1.0")
		env, err := release.SignCI(ctx, signReq("v1.1.0"), f.opts())
		if err != nil {
			t.Fatal(err)
		}
		if m, _ := f.verify(env, update.ChannelStable, update.State{}); m.Serial != old.Serial+1 {
			t.Errorf("serial %d after %d", m.Serial, old.Serial)
		}
	})

	// The release that drops the old key from keys.go.
	release.SetCITrustedKeys(t, next, offline)
	f.tagged("v1.2.0", "release")
	t.Run("release with the new keys", func(t *testing.T) {
		env, err := release.SignCI(ctx, signReq("v1.2.0"), f.opts())
		if err != nil {
			t.Fatal(err)
		}
		if m, _ := f.verify(env, update.ChannelStable, update.State{}); m.Version != "v1.2.0" || m.Serial != old.Serial+2 {
			t.Errorf("after serial %d: %+v", old.Serial, m)
		}
	})
	t.Run("a feed of the dropped key is refused", func(t *testing.T) {
		f.setFile("/feed/stable.json", oldFeed)
		refuseCI(t, f, signReq("v1.2.0"), "does not verify")
		if _, err := release.RefreshCI(ctx, refreshReq, f.opts()); err == nil || errors.Is(err, release.ErrNothingToRefresh) {
			t.Errorf("refresh: %v", err)
		}
	})
}

func TestCIRequestsValidate(t *testing.T) {
	f := newCIFixture(t)
	good := f.req("v1.0.0")
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(r *release.CISignRequest){
		"pre-release tag":     func(r *release.CISignRequest) { r.Tag = "v1.0.0-rc.1" },
		"no tag":              func(r *release.CISignRequest) { r.Tag = "" },
		"no artifacts dir":    func(r *release.CISignRequest) { r.ArtifactsDir = "" },
		"no key":              func(r *release.CISignRequest) { r.KeyFile = "" },
		"no repo":             func(r *release.CISignRequest) { r.RepoDir = "" },
		"http artifacts":      func(r *release.CISignRequest) { r.ArtifactURL = "http://example.com/{version}/{file}" },
		"template w/o file":   func(r *release.CISignRequest) { r.ArtifactURL = "https://example.com/{version}" },
		"http live feed":      func(r *release.CISignRequest) { r.LiveFeedURL = "http://example.com/stable.json" },
		"live feed not a URL": func(r *release.CISignRequest) { r.LiveFeedURL = "" },
	} {
		r := good
		edit(&r)
		if r.Validate() == nil {
			t.Errorf("%s accepted", name)
		}
	}
	for name, r := range map[string]release.CIRefreshRequest{
		"channel":   {Channel: "beta", LiveFeedURL: good.LiveFeedURL, KeyFile: "k"},
		"no key":    {Channel: update.ChannelEdge, LiveFeedURL: good.LiveFeedURL},
		"http feed": {Channel: update.ChannelEdge, LiveFeedURL: "http://example.com/edge.json", KeyFile: "k"},
	} {
		if r.Validate() == nil {
			t.Errorf("refresh: %s accepted", name)
		}
	}
	if got := release.DefaultLiveFeedURL(update.ChannelStable); got != "https://zeroaggro.com/feed/v1/stable.json" {
		t.Errorf("default live feed %s", got)
	}
}
