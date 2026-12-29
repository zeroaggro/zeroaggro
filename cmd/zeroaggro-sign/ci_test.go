package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/release"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

func TestParseCIArgs(t *testing.T) {
	got, err := parseSignCIArgs(strings.Fields("--channel stable --tag v1.2.3 --artifacts-dir dist --key-file k"))
	want := release.CISignRequest{
		Tag: "v1.2.3", ArtifactsDir: "dist", KeyFile: "k", RepoDir: ".",
		ArtifactURL: "https://github.com/zeroaggro/zeroaggro/releases/download/{version}/{file}",
		LiveFeedURL: "https://zeroaggro.com/feed/v1/stable.json",
	}
	if err != nil || got != want {
		t.Errorf("defaults: %+v, %v", got, err)
	}
	got, err = parseSignCIArgs(strings.Fields("--repo-dir r --live-feed-url https://f.example/s.json --artifact-url-template https://a.example/{version}/{file} --channel stable --tag v1.2.3 --artifacts-dir dist --key-file k"))
	want.RepoDir, want.LiveFeedURL, want.ArtifactURL = "r", "https://f.example/s.json", "https://a.example/{version}/{file}"
	if err != nil || got != want {
		t.Errorf("all flags: %+v, %v", got, err)
	}
	ref, err := parseRefreshCIArgs(strings.Fields("--channel edge --key-file k"))
	if err != nil || ref != (release.CIRefreshRequest{Channel: update.ChannelEdge, LiveFeedURL: "https://zeroaggro.com/feed/v1/edge.json", KeyFile: "k"}) {
		t.Errorf("refresh: %+v, %v", ref, err)
	}

	for _, argv := range []string{
		"sign-ci",
		"sign-ci --channel edge --tag v1.2.3 --artifacts-dir dist --key-file k",
		"sign-ci --tag v1.2.3 --artifacts-dir dist --key-file k",
		"sign-ci --channel stable --tag v1.2.3-rc.1 --artifacts-dir dist --key-file k",
		"sign-ci --channel stable --tag v1.2.3 --artifacts-dir dist",
		"sign-ci --channel stable --tag v1.2.3 --key-file k",
		"sign-ci --channel stable --tag v1.2.3 --artifacts-dir dist --key-file k --live-feed-url http://f.example/s.json",
		"sign-ci --channel stable --tag v1.2.3 --artifacts-dir dist --key-file k --config c.json",
		"refresh-ci --channel beta --key-file k",
		"refresh-ci --channel stable",
		"refresh-ci --channel stable --key-file k --tag v1.2.3",
	} {
		var out, errb bytes.Buffer
		if code := run(context.Background(), strings.Fields(argv), &out, &errb, noSigner(t)); code != exitUsage || out.Len() != 0 {
			t.Errorf("%q: exit %d, stdout %q", argv, code, out.String())
		}
	}
	// The dedicated runner's commands take none of the CI flags.
	for _, argv := range []string{
		"sign --channel stable --tag v1.2.3 --key-file k",
		"sign --channel stable --tag v1.2.3 --artifacts-dir dist",
		"refresh --channel stable --live-feed-url https://f.example/s.json",
	} {
		var out, errb bytes.Buffer
		if code := run(context.Background(), strings.Fields(argv), &out, &errb, noSigner(t)); code != exitUsage {
			t.Errorf("%q: exit %d", argv, code)
		}
	}
}

// TestRefreshCICommand runs refresh-ci against a live feed: the envelope and
// nothing else on stdout, and exit 4 without a feed.
func TestRefreshCICommand(t *testing.T) {
	key := filepath.Join(t.TempDir(), "current.key")
	pub, err := release.GenerateKeyFile(key)
	if err != nil {
		t.Fatal(err)
	}
	priv, err := release.ReadKeyFile(key)
	if err != nil {
		t.Fatal(err)
	}
	issued := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	env, err := update.Sign(update.Manifest{
		ManifestVersion: 1, Channel: update.ChannelStable, Serial: uint64(issued.Unix()), IssuedAt: issued, ExpiresAt: issued.Add(time.Hour),
		Version: "v1.0.0", Commit: sha, Protocol: update.ProtocolCompat{Version: 1, MinSupported: 1},
		Artifacts: []update.Artifact{{Component: "agent", OS: "linux", Arch: "amd64", URL: "https://example.invalid/a", SHA256: strings.Repeat("a", 64), Size: 1}},
	}, priv)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/stable.json" {
			http.NotFound(w, r)
			return
		}
		w.Write(env)
	}))
	defer srv.Close()
	refresh := func(channel string) (int, string, string) {
		var out, errb bytes.Buffer
		code := refreshCI(context.Background(), []string{"--channel", channel, "--key-file", key, "--live-feed-url", srv.URL + "/" + channel + ".json"},
			&out, &errb, release.Options{HTTPClient: srv.Client()})
		return code, out.String(), errb.String()
	}
	code, out, errs := refresh("stable")
	if code != exitOK {
		t.Fatalf("exit %d: %s", code, errs)
	}
	m, _, err := update.Verify([]byte(out), update.ChannelStable, []update.PublicKey{pub}, update.State{}, time.Now())
	if err != nil || m.Serial <= uint64(issued.Unix()) || !m.ExpiresAt.After(time.Now().Add(29*24*time.Hour)) {
		t.Fatalf("%+v, %v", m, err)
	}
	if code, out, errs := refresh("edge"); code != exitNothingToRef || out != "" {
		t.Fatalf("without a feed: exit %d, stdout %q, stderr %s", code, out, errs)
	}
}
