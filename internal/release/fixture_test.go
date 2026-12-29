package release_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/release"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

const (
	testRepo      = "FinalFactory/ZeroAggro"
	registryUser  = "reader"
	registryToken = "read-package-token"
	bearerToken   = "registry-bearer"
)

// fixture is an origin git repository plus one TLS server faking Gitea's
// status API, artifact downloads, the feed and an OCI registry with a
// Bearer challenge.
type fixture struct {
	t    *testing.T
	repo string // origin work tree (branch main)
	srv  *httptest.Server
	host string
	cfg  release.Config
	pubs []update.PublicKey

	mu        sync.Mutex
	now       time.Time
	statuses  map[string][]map[string]string // commit → statuses
	files     map[string][]byte              // URL path → body
	manifests map[string]registryDoc         // /v2/<name>/manifests/<tag>
	blobs     map[string][]byte              // /v2/<name>/blobs/<digest>
	// digestHeader overrides Docker-Content-Digest per manifest path.
	digestHeader map[string]string
	// gets counts GETs per URL path.
	gets map[string]int
	// foreignRealm puts the registry's token realm on another host name
	// (same server).
	foreignRealm bool

	// built is what the build jobs produced, by file name (publish).
	built map[string][]byte
	// rebuilder is the signer's Rebuilder unless real is set.
	rebuilder *fakeRebuilder
	real      release.Rebuilder
}

// workflowWithGo is a release workflow pinning a Go version.
func workflowWithGo(version string) string {
	return "env:\n  # The pinned Go.\n  GO_VERSION: " + version + "\njobs:\n  binaries:\n    go-version: ${{ env.GO_VERSION }}\n"
}

type registryDoc struct {
	mediaType string
	body      []byte
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	f := &fixture{
		t:            t,
		repo:         filepath.Join(root, "origin"),
		now:          time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC),
		statuses:     map[string][]map[string]string{},
		files:        map[string][]byte{},
		manifests:    map[string]registryDoc{},
		blobs:        map[string][]byte{},
		digestHeader: map[string]string{},
		gets:         map[string]int{},
		built:        map[string][]byte{},
	}
	f.rebuilder = &fakeRebuilder{f: f}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	f.host = strings.TrimPrefix(f.srv.URL, "https://")

	if err := os.MkdirAll(f.repo, 0o755); err != nil {
		t.Fatal(err)
	}
	f.git("init", "--quiet", "--initial-branch=main")
	f.write("public/pkg/protocol/batch.go", "package protocol\n\n// Version is the wire protocol version.\nconst Version = 2\n\nconst MinSupportedVersion = 1\n")
	f.write("public/pkg/protocol/batch_test.go", "package protocol\n\nconst Version = 9\n")
	// The signer refuses an image component without migrations.
	f.write("cloud/internal/store/migrations/0001_init.sql", "CREATE TABLE a (id int);\n")
	f.write("public/internal/relay/store/migrations/0001_init.sql", "CREATE TABLE a (id int);\n")
	f.write(".gitea/workflows/edge.yml", workflowWithGo("1.27.5"))
	f.write(".gitea/workflows/release.yml", workflowWithGo("1.27.5"))
	f.write("public/ui/.nvmrc", "22.24.0\n")
	f.commit("initial")

	keys := filepath.Join(root, "keys")
	if err := os.Mkdir(keys, 0o700); err != nil {
		t.Fatal(err)
	}
	pub, err := release.GenerateKeyFile(filepath.Join(keys, "current.key"))
	if err != nil {
		t.Fatal(err)
	}
	f.pubs = []update.PublicKey{pub}
	tokenFile := filepath.Join(root, "registry-token")
	if err := os.WriteFile(tokenFile, []byte(registryToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(root, "state")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	f.cfg = release.Config{
		GitURL:            f.repo,
		MirrorDir:         filepath.Join(root, "mirror"),
		StateDir:          state,
		KeysDir:           keys,
		APIURL:            f.srv.URL + "/api/v1",
		Repo:              testRepo,
		WebURL:            "https://git.example/" + testRepo,
		FeedBaseURL:       f.srv.URL + "/feed",
		EdgeArtifactURL:   f.srv.URL + "/edge/{version}/{file}",
		StableArtifactURL: f.srv.URL + "/stable/{version}/{file}",
		Components:        []string{update.ComponentAgent, update.ComponentRelay},
		Platforms:         []string{"linux/amd64", "linux/arm64", "windows/amd64"},
		Images: []release.ImageConfig{
			{Component: update.ComponentRelay, Repository: f.host + "/finalfactory/zeroaggro-relay", Platforms: []string{"linux/amd64", "linux/arm64"}},
			{Component: update.ComponentCloud, Repository: f.host + "/private/zeroaggro-cloud", Platforms: []string{"linux/amd64"}},
		},
		Rebuild: release.RebuildConfig{
			GoDir: filepath.Join(root, "go"), GoVersion: "go1.27.5",
			NodeDir: filepath.Join(root, "node"), NodeVersion: "v22.24.0",
			UIUser: "ui-build",
		},
		GiteaUser:      registryUser,
		GiteaTokenFile: tokenFile,
	}
	return f
}

func (f *fixture) signer() *release.Signer {
	f.t.Helper()
	// Every host name reaches the fake; TLS checks its certificate's
	// example.com name.
	tr := f.srv.Client().Transport.(*http.Transport).Clone()
	addr := f.srv.Listener.Addr().String()
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	tr.TLSClientConfig.ServerName = "example.com"
	var rebuilder release.Rebuilder = f.rebuilder
	if f.real != nil {
		rebuilder = f.real
	}
	s, err := release.New(f.cfg, release.Options{
		Rebuilder:  rebuilder,
		HTTPClient: &http.Client{Transport: tr},
		Now: func() time.Time {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.now
		},
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return s
}

func (f *fixture) advance(d time.Duration) {
	f.mu.Lock()
	f.now = f.now.Add(d)
	f.mu.Unlock()
}

func (f *fixture) clock() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

// gitCmd runs git in the origin repo with a fixed identity and no user
// config.
func (f *fixture) git(args ...string) string {
	f.t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false", "-c", "core.autocrlf=false", "-C", f.repo}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.invalid",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.invalid",
	)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		f.t.Fatalf("git %v: %v: %s", args, err, errb.String())
	}
	return strings.TrimSpace(out.String())
}

func (f *fixture) write(path, content string) {
	f.t.Helper()
	p := filepath.Join(f.repo, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// commit commits everything (plus a changing file) with msg on the
// current branch and returns the commit.
func (f *fixture) commit(msg string) string {
	f.t.Helper()
	f.write("counter.txt", fmt.Sprintf("%s %d\n", msg, time.Now().UnixNano()))
	f.git("add", "-A")
	f.git("commit", "--quiet", "-m", msg)
	return f.git("rev-parse", "HEAD")
}

// tag creates an annotated tag on commit.
func (f *fixture) tag(name, commit, msg string) {
	f.t.Helper()
	f.git("tag", "-a", name, "-m", msg, commit)
}

// ciGreen sets the commit's "ci / gate (push)" status to state, next to an
// unrelated status.
func (f *fixture) ci(commit, state string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statuses[commit] = []map[string]string{
		{"context": "ci / changes (push)", "status": "success"},
		{"context": "ci / gate (push)", "status": state},
	}
}

func (f *fixture) setFile(path string, body []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if body == nil {
		delete(f.files, path)
		return
	}
	f.files[path] = body
}

func (f *fixture) file(path string) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.files[path]
}

// artifactPath is where the fake serves an artifact of channel.
func artifactPath(channel update.Channel, version, file string) string {
	return "/" + string(channel) + "/" + version + "/" + file
}

// publish serves every artifact and image of version on channel: the
// relay as an OCI index (amd64, arm64, plus an attestation entry), the
// cloud as a single Docker v2 manifest with its config blob.
func (f *fixture) publish(channel update.Channel, version string) {
	for _, comp := range f.cfg.Components {
		for _, p := range f.cfg.Platforms {
			goos, goarch, _ := strings.Cut(p, "/")
			file := release.ArtifactFileName(comp, version, goos, goarch)
			f.built[file] = []byte("binary " + file)
			f.setFile(artifactPath(channel, version, file), f.built[file])
		}
	}
	for _, tc := range f.cfg.Tools {
		for _, p := range tc.Platforms {
			goos, goarch, _ := strings.Cut(p, "/")
			file := release.ArtifactFileName(tc.Component, version, goos, goarch)
			f.built[file] = []byte("tool " + file)
			f.setFile(artifactPath(channel, version, file), f.built[file])
		}
	}
	f.setIndex("finalfactory/zeroaggro-relay", version, []string{"linux/amd64", "linux/arm64", "unknown/unknown"})
	f.setSingle("private/zeroaggro-cloud", version, "linux", "amd64")
}

func (f *fixture) setIndex(name, tag string, platforms []string) {
	var ms []map[string]any
	for i, p := range platforms {
		goos, arch, _ := strings.Cut(p, "/")
		ms = append(ms, map[string]any{
			"mediaType": "application/vnd.oci.image.manifest.v1+json",
			"digest":    fmt.Sprintf("sha256:%064x", i+1),
			"size":      100,
			"platform":  map[string]string{"os": goos, "architecture": arch},
		})
	}
	body, _ := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.oci.image.index.v1+json",
		"manifests":     ms,
	})
	f.mu.Lock()
	defer f.mu.Unlock()
	f.manifests["/v2/"+name+"/manifests/"+tag] = registryDoc{"application/vnd.oci.image.index.v1+json", body}
}

func (f *fixture) setSingle(name, tag, goos, arch string) {
	cfgBlob, _ := json.Marshal(map[string]any{"os": goos, "architecture": arch, "config": map[string]any{}})
	sum := sha256.Sum256(cfgBlob)
	digest := "sha256:" + hex.EncodeToString(sum[:])
	body, _ := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.docker.distribution.manifest.v2+json",
		"config":        map[string]any{"mediaType": "application/vnd.docker.container.image.v1+json", "digest": digest, "size": len(cfgBlob)},
		"layers":        []any{},
	})
	f.mu.Lock()
	defer f.mu.Unlock()
	f.manifests["/v2/"+name+"/manifests/"+tag] = registryDoc{"application/vnd.docker.distribution.manifest.v2+json", body}
	f.blobs["/v2/"+name+"/blobs/"+digest] = cfgBlob
}

func (f *fixture) manifestBody(name, tag string) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.manifests["/v2/"+name+"/manifests/"+tag].body
}

func (f *fixture) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gets[r.URL.Path]++
	p := r.URL.Path
	switch {
	case strings.HasPrefix(p, "/api/v1/repos/"+testRepo+"/commits/") && strings.HasSuffix(p, "/status"):
		// A private repository: the status API needs the read credential.
		if user, pass, ok := r.BasicAuth(); !ok || user != registryUser || pass != registryToken {
			http.NotFound(w, r)
			return
		}
		commit := strings.TrimSuffix(strings.TrimPrefix(p, "/api/v1/repos/"+testRepo+"/commits/"), "/status")
		json.NewEncoder(w).Encode(map[string]any{"sha": commit, "statuses": f.statuses[commit]})
	case p == "/token":
		user, pass, ok := r.BasicAuth()
		if !ok || user != registryUser || pass != registryToken {
			http.Error(w, "bad credentials", http.StatusUnauthorized)
			return
		}
		if r.URL.Query().Get("service") != "test-registry" || !strings.HasPrefix(r.URL.Query().Get("scope"), "repository:") {
			http.Error(w, "bad token request", http.StatusBadRequest)
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"token": bearerToken})
	case strings.HasPrefix(p, "/v2/"):
		if r.Header.Get("Authorization") != "Bearer "+bearerToken {
			name := strings.SplitN(strings.TrimPrefix(p, "/v2/"), "/manifests/", 2)[0]
			realmHost := f.host
			if f.foreignRealm {
				realmHost = "realm.example:" + strings.Split(f.host, ":")[1]
			}
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="https://%s/token",service="test-registry",scope="repository:%s:pull"`, realmHost, name))
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if doc, ok := f.manifests[p]; ok {
			sum := sha256.Sum256(doc.body)
			d := "sha256:" + hex.EncodeToString(sum[:])
			if o, ok := f.digestHeader[p]; ok {
				d = o
			}
			w.Header().Set("Docker-Content-Digest", d)
			w.Header().Set("Content-Type", doc.mediaType)
			w.Write(doc.body)
			return
		}
		if b, ok := f.blobs[p]; ok {
			w.Write(b)
			return
		}
		http.NotFound(w, r)
	default:
		if b, ok := f.files[p]; ok {
			w.Write(b)
			return
		}
		http.NotFound(w, r)
	}
}

// verify checks env like a fresh client trusting the fixture's key.
func (f *fixture) verify(env []byte, channel update.Channel, prev update.State) (update.Manifest, update.State) {
	f.t.Helper()
	m, st, err := update.Verify(env, channel, f.pubs, prev, f.clock())
	if err != nil {
		f.t.Fatalf("update.Verify: %v", err)
	}
	return m, st
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// edgeRequest is the edge Request for commit.
func edgeRequest(commit string) release.Request {
	return release.Request{Channel: update.ChannelEdge, Commit: commit}
}

func stableRequest(tag string) release.Request {
	return release.Request{Channel: update.ChannelStable, Tag: tag}
}

var ctx = context.Background()

// edgeVersionOf computes the edge version of commit in the origin repo.
func (f *fixture) edgeVersionOf(commit string) string {
	f.t.Helper()
	v, err := release.EdgeVersion(ctx, f.repo, commit)
	if err != nil {
		f.t.Fatal(err)
	}
	return v
}

// readyEdge makes commit signable: CI green and everything published.
func (f *fixture) readyEdge(commit string) string {
	f.t.Helper()
	v := f.edgeVersionOf(commit)
	f.ci(commit, "success")
	f.publish(update.ChannelEdge, v)
	return v
}

// payloadOf decodes the manifest bytes of an envelope (no verification).
func payloadOf(t *testing.T, env []byte) map[string]any {
	t.Helper()
	var e struct {
		Payload string `json:"payload"`
	}
	if err := json.Unmarshal(env, &e); err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(e.Payload)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}
