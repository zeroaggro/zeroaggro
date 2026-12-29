//go:build zeroaggro_drill

// Command zeroaggro-drill-feed is the local feed and receiver of the agent
// and relay self-update drills (deploy/agent/drill/systemd-drill.sh,
// scripts/windows-service-drill.ps1,
// public/deploy/systemd/drill/relay-drill.sh) and of the host updater rehearsal
// (deploy/rehearsal/updater-rehearse.sh). It exists only with the
// zeroaggro_drill build tag and is never released.
//
//	zeroaggro-drill-feed init -dir D [-hosts 127.0.0.1,localhost]
//	    generates a throwaway Ed25519 feed key and a CA with a server
//	    certificate into D (private files 0600) and writes D/ldflags, the
//	    -X flags that make a drill build of the agent trust them.
//	zeroaggro-drill-feed publish -dir D -version v1.1.0 -file BIN -os linux -arch amd64 -base https://127.0.0.1:8443 [-component relay [-rollback-floor v1.1.0]]
//	    signs a stable manifest for BIN, the agent or the relay, and serves
//	    it from D/www. For the relay the manifest also has its image, which
//	    states the rollback floor; the image does not exist.
//	zeroaggro-drill-feed publish-image -dir D -version v1.1.0 -component cloud -digest sha256:... [-repository R] [-platform linux/amd64] [-rollback-floor v1.1.0]
//	    [-extra-image component=repository@sha256:...]... [-tool-file BIN [-tool-sha HEX] -base https://127.0.0.1:8443] [-security]
//	    signs a stable manifest with one container image (no artifacts)
//	    for the host updater and serves it from D/www; each -extra-image
//	    adds another component's image (same tag and platform, no floor),
//	    so one feed serves two updater instances. With -tool-file the
//	    manifest's tools[] has BIN as the updater for linux/amd64 and
//	    linux/arm64; -tool-sha signs another sha256 than BIN's (a tampered
//	    download).
//	zeroaggro-drill-feed serve -dir D [-feed 127.0.0.1:8443] [-receiver 127.0.0.1:8080]
//	    serves D/www over HTTPS and a fake receiver over plain HTTP. The
//	    receiver accepts every heartbeat and ingest batch, except from agent
//	    versions listed in D/reject (one per line, re-read per request),
//	    and appends one JSON line per request to D/received.jsonl.
//
// The private key never leaves D, which the drill deletes afterwards.
package main

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

const usage = "usage: zeroaggro-drill-feed init|publish|publish-image|serve -dir DIR [flags]"

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "init":
		err = cmdInit(os.Args[2:])
	case "publish":
		err = cmdPublish(os.Args[2:])
	case "publish-image":
		err = cmdPublishImage(os.Args[2:])
	case "serve":
		err = cmdServe(os.Args[2:])
	default:
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "zeroaggro-drill-feed:", err)
		os.Exit(1)
	}
}

// Files in the drill directory.
const (
	keyFile        = "feed-key"       // base64 Ed25519 seed (private, 0600)
	caFile         = "ca.pem"         // the drill CA certificate
	serverCertFile = "server.pem"     // server certificate signed by the CA
	serverKeyFile  = "server-key.pem" // its key (private, 0600)
	ldflagsFile    = "ldflags"        // -X flags for drill builds of the agent
	serialFile     = "serial"         // last published serial
	rejectFile     = "reject"         // agent versions the receiver refuses
	receivedFile   = "received.jsonl" // one line per receiver request
	wwwDir         = "www"            // feed/<channel>.json and artifacts/
	updatePkg      = "github.com/zeroaggro/zeroaggro/pkg/update"
)

func cmdInit(args []string) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	dir := fs.String("dir", "", "drill directory (created)")
	hosts := fs.String("hosts", "127.0.0.1,localhost", "comma-separated IPs and names for the server certificate")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dir == "" {
		return errors.New("init: -dir is required")
	}
	if err := os.MkdirAll(filepath.Join(*dir, wwwDir), 0o700); err != nil {
		return err
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(*dir, keyFile), []byte(base64.StdEncoding.EncodeToString(priv.Seed())), 0o600); err != nil {
		return err
	}
	caPEM, err := writeCA(*dir, strings.Split(*hosts, ","))
	if err != nil {
		return err
	}
	flags := fmt.Sprintf("-X %s.drillKey=%s -X %s.drillCA=%s", updatePkg, base64.StdEncoding.EncodeToString(pub),
		updatePkg, base64.StdEncoding.EncodeToString(caPEM))
	if err := os.WriteFile(filepath.Join(*dir, ldflagsFile), []byte(flags), 0o644); err != nil {
		return err
	}
	fmt.Printf("drill key %s, CA and server certificate in %s\n", update.KeyID(pub), *dir)
	return nil
}

// writeCA creates a one-week CA and a server certificate for hosts and
// returns the CA's PEM.
func writeCA(dir string, hosts []string) ([]byte, error) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	ca := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "zeroaggro drill CA (throwaway)"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(7 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, err
	}
	ca, err = x509.ParseCertificate(caDER)
	if err != nil {
		return nil, err
	}
	srvKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	srv := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "zeroaggro drill feed"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(7 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	for _, h := range hosts {
		h = strings.TrimSpace(h)
		if ip := net.ParseIP(h); ip != nil {
			srv.IPAddresses = append(srv.IPAddresses, ip)
		} else if h != "" {
			srv.DNSNames = append(srv.DNSNames, h)
		}
	}
	srvDER, err := x509.CreateCertificate(rand.Reader, srv, ca, &srvKey.PublicKey, caKey)
	if err != nil {
		return nil, err
	}
	srvKeyDER, err := x509.MarshalPKCS8PrivateKey(srvKey)
	if err != nil {
		return nil, err
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	for _, f := range []struct {
		name string
		data []byte
		mode os.FileMode
	}{
		{caFile, caPEM, 0o644},
		{serverCertFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srvDER}), 0o644},
		{serverKeyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: srvKeyDER}), 0o600},
	} {
		if err := os.WriteFile(filepath.Join(dir, f.name), f.data, f.mode); err != nil {
			return nil, err
		}
	}
	return caPEM, nil
}

func cmdPublish(args []string) error {
	fs := flag.NewFlagSet("publish", flag.ContinueOnError)
	dir := fs.String("dir", "", "drill directory (from init)")
	version := fs.String("version", "", "release version, e.g. v1.1.0")
	component := fs.String("component", update.ComponentAgent, "artifact component: agent or relay")
	file := fs.String("file", "", "the binary to publish")
	goos := fs.String("os", "linux", "artifact GOOS")
	goarch := fs.String("arch", "amd64", "artifact GOARCH")
	floor := fs.String("rollback-floor", "", "with -component relay: the rollback floor (empty: none), at most -version")
	base := fs.String("base", "https://127.0.0.1:8443", "https origin the feed is served at")
	security := fs.Bool("security", false, "mark the release security_forced")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dir == "" || *version == "" || *file == "" {
		return errors.New("publish: -dir, -version and -file are required")
	}
	if *floor != "" && *component != update.ComponentRelay {
		return errors.New("publish: -rollback-floor needs -component relay")
	}
	key, err := loadKey(*dir)
	if err != nil {
		return err
	}
	bin, err := os.ReadFile(*file)
	if err != nil {
		return err
	}
	name := fmt.Sprintf("zeroaggro-%s_%s_%s_%s", *component, *version, *goos, *goarch)
	if err := writeAtomic(filepath.Join(*dir, wwwDir, "artifacts", name), bin); err != nil {
		return err
	}
	sum := sha256.Sum256(bin)
	m, err := newManifest(*dir, *version, *security)
	if err != nil {
		return err
	}
	m.Artifacts = []update.Artifact{{
		Component: *component, OS: *goos, Arch: *goarch,
		URL:    strings.TrimSuffix(*base, "/") + "/artifacts/" + name,
		SHA256: hex.EncodeToString(sum[:]), Size: int64(len(bin)),
	}}
	if *component == update.ComponentRelay {
		m.Images = []update.Image{{
			Component: *component, Repository: "drill.invalid/zeroaggro-relay", Tag: *version,
			Digest: "sha256:" + hex.EncodeToString(sum[:]), Platforms: []string{"linux/amd64"}, RollbackFloor: *floor,
		}}
	}
	if err := signAndServe(*dir, m, key); err != nil {
		return err
	}
	fmt.Printf("published %s %s (serial %d, %s/%s, %d bytes)\n", *component, *version, m.Serial, *goos, *goarch, len(bin))
	return nil
}

// cmdPublishImage publishes a release with one container image, as the
// host updater reads it.
func cmdPublishImage(args []string) error {
	fs := flag.NewFlagSet("publish-image", flag.ContinueOnError)
	dir := fs.String("dir", "", "drill directory (from init)")
	version := fs.String("version", "", "release version, e.g. v1.1.0")
	component := fs.String("component", update.ComponentCloud, "image component: cloud or relay")
	repository := fs.String("repository", "", "image repository named in the manifest (empty: omitted)")
	digest := fs.String("digest", "", "registry digest of the image, sha256:...")
	platform := fs.String("platform", "linux/amd64", "image platform")
	floor := fs.String("rollback-floor", "", "the image's rollback floor (empty: none), at most -version")
	toolFile := fs.String("tool-file", "", "an updater binary to publish in tools[] (empty: no tools)")
	toolSHA := fs.String("tool-sha", "", "the sha256 to sign for -tool-file instead of its own")
	base := fs.String("base", "https://127.0.0.1:8443", "https origin the feed is served at")
	security := fs.Bool("security", false, "mark the release security_forced")
	var extra []update.Image
	fs.Func("extra-image", "another image, component=repository@sha256:... (repeatable)", func(s string) error {
		comp, ref, ok := strings.Cut(s, "=")
		repo, dg, ok2 := strings.Cut(ref, "@")
		if !ok || !ok2 || comp == "" || repo == "" {
			return fmt.Errorf("want component=repository@digest, got %q", s)
		}
		extra = append(extra, update.Image{Component: comp, Repository: repo, Digest: dg})
		return nil
	})
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dir == "" || *version == "" || *digest == "" {
		return errors.New("publish-image: -dir, -version and -digest are required")
	}
	if *toolSHA != "" && *toolFile == "" {
		return errors.New("publish-image: -tool-sha needs -tool-file")
	}
	key, err := loadKey(*dir)
	if err != nil {
		return err
	}
	m, err := newManifest(*dir, *version, *security)
	if err != nil {
		return err
	}
	m.Artifacts = []update.Artifact{}
	m.Images = []update.Image{{
		Component: *component, Repository: *repository, Tag: *version, Digest: *digest, Platforms: []string{*platform},
		RollbackFloor: *floor,
	}}
	for _, im := range extra {
		im.Tag, im.Platforms = *version, []string{*platform}
		m.Images = append(m.Images, im)
	}
	if *toolFile != "" {
		if m.Tools, err = publishTool(*dir, *base, *version, *toolFile, *toolSHA); err != nil {
			return err
		}
	}
	if err := signAndServe(*dir, m, key); err != nil {
		return err
	}
	fmt.Printf("published %s (serial %d, %s image %s, %d tools)\n", *version, m.Serial, *component, *digest, len(m.Tools))
	return nil
}

// publishTool serves bin as the updater of version for linux/amd64 and
// linux/arm64 and returns their tools[] entries, signed with sha (when not
// empty) instead of bin's own sha256.
func publishTool(dir, base, version, file, sha string) ([]update.Artifact, error) {
	bin, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	if sha == "" {
		sum := sha256.Sum256(bin)
		sha = hex.EncodeToString(sum[:])
	}
	var tools []update.Artifact
	for _, arch := range []string{"amd64", "arm64"} {
		name := fmt.Sprintf("zeroaggro-updater_%s_linux_%s", version, arch)
		if err := writeAtomic(filepath.Join(dir, wwwDir, "artifacts", name), bin); err != nil {
			return nil, err
		}
		tools = append(tools, update.Artifact{
			Component: update.ComponentUpdater, OS: "linux", Arch: arch,
			URL:    strings.TrimSuffix(base, "/") + "/artifacts/" + name,
			SHA256: sha, Size: int64(len(bin)),
		})
	}
	return tools, nil
}

// loadKey reads the drill feed key from dir.
func loadKey(dir string) (ed25519.PrivateKey, error) {
	seed, err := os.ReadFile(filepath.Join(dir, keyFile))
	if err != nil {
		return nil, err
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(seed)))
	if err != nil || len(raw) != ed25519.SeedSize {
		return nil, fmt.Errorf("bad %s", keyFile)
	}
	return ed25519.NewKeyFromSeed(raw), nil
}

// newManifest is a stable manifest of version with the next serial, valid
// for a week, without artifacts or images.
func newManifest(dir, version string, security bool) (update.Manifest, error) {
	vsum := sha256.Sum256([]byte(version))
	now := time.Now().UTC().Truncate(time.Second)
	serial, err := nextSerial(dir, now)
	if err != nil {
		return update.Manifest{}, err
	}
	return update.Manifest{
		ManifestVersion: 1,
		Channel:         update.ChannelStable,
		Serial:          serial,
		IssuedAt:        now,
		ExpiresAt:       now.Add(7 * 24 * time.Hour),
		Version:         version,
		Commit:          hex.EncodeToString(vsum[:])[:40],
		Protocol:        update.ProtocolCompat{Version: protocol.Version, MinSupported: protocol.MinSupportedVersion},
		SecurityForced:  security,
	}, nil
}

// signAndServe signs m and writes it as the stable feed in dir.
func signAndServe(dir string, m update.Manifest, key ed25519.PrivateKey) error {
	env, err := update.Sign(m, key)
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(dir, wwwDir, "feed", string(update.ChannelStable)+".json"), env)
}

// nextSerial is max(now, last+1), persisted.
func nextSerial(dir string, now time.Time) (uint64, error) {
	p := filepath.Join(dir, serialFile)
	var last uint64
	if b, err := os.ReadFile(p); err == nil {
		last, _ = strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
	} else if !errors.Is(err, os.ErrNotExist) {
		return 0, err
	}
	s := max(uint64(now.Unix()), last+1)
	return s, os.WriteFile(p, []byte(strconv.FormatUint(s, 10)), 0o600)
}

func writeAtomic(p string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func cmdServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	dir := fs.String("dir", "", "drill directory (from init)")
	feedAddr := fs.String("feed", "127.0.0.1:8443", "HTTPS feed listen address")
	recvAddr := fs.String("receiver", "127.0.0.1:8080", "plain HTTP receiver listen address")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dir == "" {
		return errors.New("serve: -dir is required")
	}
	cert, err := tls.LoadX509KeyPair(filepath.Join(*dir, serverCertFile), filepath.Join(*dir, serverKeyFile))
	if err != nil {
		return err
	}
	feed := &http.Server{
		Addr:              *feedAddr,
		Handler:           fileHandler(filepath.Join(*dir, wwwDir)),
		TLSConfig:         &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12},
		ReadHeaderTimeout: 10 * time.Second,
	}
	rc := &receiver{dir: *dir}
	recv := &http.Server{Addr: *recvAddr, Handler: rc, ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 2)
	go func() { errc <- feed.ListenAndServeTLS("", "") }()
	go func() { errc <- recv.ListenAndServe() }()
	log.Printf("feed https://%s, receiver http://%s, dir %s", *feedAddr, *recvAddr, *dir)
	return <-errc
}

// fileHandler serves GET requests for regular files under root, nothing
// else (no listings, no paths outside root).
func fileHandler(root string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clean := path.Clean("/" + r.URL.Path)
		p := filepath.Join(root, filepath.FromSlash(clean))
		fi, err := os.Stat(p)
		if r.Method != http.MethodGet || err != nil || !fi.Mode().IsRegular() {
			log.Printf("feed: %s %s -> 404", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		log.Printf("feed: GET %s -> 200", clean)
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeFile(w, r, p)
	})
}

type receiver struct {
	dir string
	mu  sync.Mutex
}

// record is one line of received.jsonl.
type record struct {
	Time         time.Time              `json:"time"`
	Path         string                 `json:"path"`
	Status       int                    `json:"status"`
	AgentVersion string                 `json:"agent_version,omitempty"`
	Hostname     string                 `json:"hostname,omitempty"`
	IntervalSec  int                    `json:"interval_sec,omitempty"`
	Update       *protocol.UpdateStatus `json:"update,omitempty"`
	Sources      []protocol.SourceID    `json:"sources,omitempty"`
	Issues       []string               `json:"issues,omitempty"`
	Details      []string               `json:"details,omitempty"` // per issue, in order
	Error        string                 `json:"error,omitempty"`
}

func (rc *receiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rec := record{Time: time.Now().UTC(), Path: r.URL.Path}
	b, err := protocol.DecodeBatch(io.LimitReader(r.Body, protocol.MaxBatchBytes+1))
	switch {
	case r.Method != http.MethodPost || (r.URL.Path != "/api/v1/heartbeat" && r.URL.Path != "/api/v1/ingest"):
		rec.Status = http.StatusNotFound
	case err != nil:
		rec.Status, rec.Error = http.StatusBadRequest, err.Error()
	default:
		rec.AgentVersion, rec.Update = b.Heartbeat.AgentVersion, b.Heartbeat.Update
		rec.Hostname, rec.IntervalSec = b.Heartbeat.Hostname, b.Heartbeat.IntervalSec
		for _, s := range b.Snapshots {
			rec.Sources = append(rec.Sources, s.SourceID)
			for _, o := range s.Issues {
				rec.Issues = append(rec.Issues, string(o.StableKey)+": "+o.Title)
				rec.Details = append(rec.Details, o.Detail)
			}
		}
		rec.Status = http.StatusAccepted
		if rc.rejected(rec.AgentVersion) {
			rec.Status = http.StatusServiceUnavailable
		}
	}
	rc.append(rec)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(rec.Status)
	if rec.Status == http.StatusAccepted {
		_ = json.NewEncoder(w).Encode(api.IngestAck{Accepted: true, ServerTime: time.Now()})
	}
}

func (rc *receiver) rejected(version string) bool {
	f, err := os.Open(filepath.Join(rc.dir, rejectFile))
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v := strings.TrimSpace(sc.Text()); v != "" && v == version {
			return true
		}
	}
	return false
}

func (rc *receiver) append(rec record) {
	line, err := json.Marshal(rec)
	if err != nil {
		return
	}
	line = append(bytes.TrimSpace(line), '\n')
	rc.mu.Lock()
	defer rc.mu.Unlock()
	f, err := os.OpenFile(filepath.Join(rc.dir, receivedFile), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		log.Printf("receiver: %v", err)
		return
	}
	defer f.Close()
	_, _ = f.Write(line)
	upd := ""
	if rec.Update != nil {
		upd = fmt.Sprintf(" update=%s/%s rolled_back_from=%s", rec.Update.State, rec.Update.LastError, rec.Update.RolledBackFrom)
	}
	log.Printf("receiver: %s from %s -> %d%s", strings.TrimPrefix(rec.Path, "/api/v1/"), rec.AgentVersion, rec.Status, upd)
}
