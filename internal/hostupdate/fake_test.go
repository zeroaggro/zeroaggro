package hostupdate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/updatestate"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/update"
	"github.com/zeroaggro/zeroaggro/pkg/update/updatetest"
)

const testRepo = "git.example.com/acme/zeroaggro-cloud"

// digest returns a valid digest made of one repeated hex digit.
func digest(c byte) string { return "sha256:" + strings.Repeat(string(c), 64) }

// imageID returns a local image ID distinct from every digest.
func imageID(c byte) string { return "sha256:" + strings.Repeat(string(c), 63) + "0" }

// fakeImage is an image the fake Docker knows: by registry digest, with
// its local ID and version label.
type fakeImage struct {
	digest, id, version string
	// user is its containers' user (Container.User): "user-<c>".
	user   string
	pulled bool // present locally
	// crashing makes a container of it restart: its RestartCount grows by
	// one on every Inspect.
	crashing bool
	// ready is its readiness answer: a status, "" for HTTP 503, or "404"
	// for no readiness endpoint.
	ready string
	// migrates makes a container of it migrate the live database of the
	// fake rollback point when it starts: the database then holds its
	// version's schema.
	migrates bool
}

// crash is what the fake panics with to simulate the updater dying at a
// step: the deferred unlock runs (as the kernel drops a dead process's
// flock), everything else stays as it was on disk.
type crash struct{ step string }

// fakeRuntime is a Compose service in memory.
type fakeRuntime struct {
	t        *testing.T
	stateDir string

	mu        sync.Mutex
	images    map[string]*fakeImage // by digest
	container *Container
	nextID    int
	calls     []string
	// crashAt names a step to die at: "backup", "pull", "switch" (before
	// the switch), "switched" (after it), "ready" (first health
	// readiness), "restore" (the switch back), "stop" and "stopped"
	// (before and after the first Stop), "swapstop" (before a later Stop),
	// and the fake rollback point's steps (fakeRollbackPoint).
	crashAt string
	// failBackup and failPull make those steps return an error;
	// failSwitch makes the next Switch return it (once).
	failBackup, failPull, failSwitch error
	// failPreflight fails every Preflight; failSwitchBefore fails every
	// Switch before it changes anything (ErrNotSwitched).
	failPreflight, failSwitchBefore error
	// pullIDs overrides the image ID a pull of a digest returns.
	pullIDs map[string]string
	// onSwitch and onReady run (unlocked) at the start of every Switch and
	// of every Ready after the first switch.
	onSwitch, onReady func()
	// onInspect runs (unlocked) at the start of every Inspect; an error
	// it returns is Inspect's.
	onInspect func() error
	// noEffect makes every Switch succeed without changing the service,
	// as compose up does when the image does not come from the variable.
	noEffect bool
	switches int
	// onBackup runs (locked) at the start of every Backup.
	onBackup func()
	// failStop makes every Stop fail without stopping.
	failStop error
	stops    int
	// db is the fake rollback point's database server; nil without one.
	db *fakeDB
}

func newFakeRuntime(t *testing.T, stateDir string) *fakeRuntime {
	return &fakeRuntime{t: t, stateDir: stateDir, images: map[string]*fakeImage{}}
}

// addImage registers an image; local images can run without a pull.
func (f *fakeRuntime) addImage(c byte, version string, local bool) *fakeImage {
	im := &fakeImage{digest: digest(c), id: imageID(c), version: version, user: "user-" + string(c), pulled: local, ready: "ok"}
	f.images[im.digest] = im
	return im
}

// start runs a container of the image with digest d.
func (f *fakeRuntime) start(d string) {
	im := f.images[d]
	f.nextID++
	f.container = &Container{
		ID:          fmt.Sprintf("%064x", f.nextID),
		ImageID:     im.id,
		Running:     true,
		RepoDigests: []string{testRepo + "@" + im.digest},
		Version:     im.version,
		User:        im.user,
	}
	if im.migrates && f.db != nil {
		f.db.migrate(im.version)
	}
}

func (f *fakeRuntime) runningDigest() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, im := range f.images {
		if f.container != nil && im.id == f.container.ImageID {
			return im.digest
		}
	}
	return ""
}

func (f *fakeRuntime) record(call string) {
	f.calls = append(f.calls, call)
}

func (f *fakeRuntime) maybeCrash(step string) {
	if f.crashAt == step {
		f.crashAt = ""
		panic(crash{step})
	}
}

// imageOf returns the image of the running container.
func (f *fakeRuntime) imageOf(c *Container) *fakeImage {
	for _, im := range f.images {
		if c != nil && im.id == c.ImageID {
			return im
		}
	}
	return nil
}

func (f *fakeRuntime) Preflight(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("preflight")
	if err := ctx.Err(); err != nil {
		return err
	}
	return f.failPreflight
}

func (f *fakeRuntime) Inspect(ctx context.Context) (Container, error) {
	if f.onInspect != nil {
		if err := f.onInspect(); err != nil {
			f.mu.Lock()
			f.record("inspect")
			f.mu.Unlock()
			return Container{}, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("inspect")
	if err := ctx.Err(); err != nil {
		return Container{}, err
	}
	if f.container == nil {
		return Container{}, nil
	}
	if im := f.imageOf(f.container); im != nil && im.crashing {
		f.container.RestartCount++
	}
	return *f.container, nil
}

// Pull is ensure-present: a local image is not pulled again (the call is
// still recorded).
func (f *fakeRuntime) Pull(ctx context.Context, ref ImageRef) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("pull " + ref.String())
	if err := ctx.Err(); err != nil {
		return "", err
	}
	f.maybeCrash("pull")
	im, ok := f.images[ref.Digest()]
	if !ok || ref.Repository() != testRepo {
		return "", fmt.Errorf("manifest unknown: %s", ref)
	}
	if !im.pulled && f.failPull != nil {
		return "", f.failPull
	}
	im.pulled = true
	if id, ok := f.pullIDs[im.digest]; ok {
		return id, nil
	}
	return im.id, nil
}

func (f *fakeRuntime) Switch(ctx context.Context, ref ImageRef) error {
	if f.onSwitch != nil {
		f.onSwitch()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("switch " + ref.String())
	if f.failSwitchBefore != nil {
		return notSwitched(f.failSwitchBefore)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// The pending record is on disk before any switch.
	if _, err := os.Stat(filepath.Join(f.stateDir, pendingName)); err != nil {
		f.t.Errorf("switch to %s without pending.json: %v", ref, err)
	}
	f.switches++
	if f.switches == 1 {
		f.maybeCrash("switch")
	} else {
		f.maybeCrash("restore")
	}
	if f.failSwitch != nil {
		err := f.failSwitch
		f.failSwitch = nil
		return err
	}
	im, ok := f.images[ref.Digest()]
	if !ok || !im.pulled {
		return fmt.Errorf("no such image %s", ref)
	}
	// Compose keeps a container whose image does not change, and starts
	// it if it is stopped.
	switch {
	case f.noEffect:
	case f.container == nil || f.container.ImageID != im.id:
		f.start(im.digest)
	default:
		f.container.Running = true
	}
	if f.switches == 1 {
		f.maybeCrash("switched")
	}
	return nil
}

func (f *fakeRuntime) Ready(ctx context.Context) (string, error) {
	if f.onReady != nil && f.switches > 0 {
		f.onReady()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("ready")
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if f.container == nil || !f.container.Running {
		return "", errors.New("connection refused")
	}
	if f.switches > 0 {
		f.maybeCrash("ready")
	}
	im := f.imageOf(f.container)
	switch {
	case im == nil:
		return "", errors.New("unknown image")
	case im.ready == "":
		return "", errors.New("readiness: HTTP 503")
	case im.ready == "404":
		return "", codedError{codeReadinessNotFound, errors.New("readiness: HTTP 404")}
	}
	return im.ready, nil
}

func (f *fakeRuntime) Backup(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("backup")
	if f.onBackup != nil {
		f.onBackup()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	f.maybeCrash("backup")
	return f.failBackup
}

// Stop stops the container. The first Stop is the rollback-unsafe
// install's ("stop", "stopped"); later ones are a swap's ("swapstop").
func (f *fakeRuntime) Stop(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("stop")
	if err := ctx.Err(); err != nil {
		return err
	}
	f.stops++
	if f.stops == 1 {
		f.maybeCrash("stop")
	} else {
		f.maybeCrash("swapstop")
	}
	if f.failStop != nil {
		return f.failStop
	}
	if f.container != nil {
		f.container.Running = false
	}
	if f.stops == 1 {
		f.maybeCrash("stopped")
	}
	return nil
}

// count returns how many calls start with prefix.
func (f *fakeRuntime) count(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

// env is one updater host: a fake service, a fake feed, a fake clock.
type env struct {
	t    *testing.T
	feed *updatetest.Feed
	rt   *fakeRuntime
	cfg  Config
	now  time.Time
	// serial is the next manifest serial.
	serial uint64
	// ctx is the context of the next run; nil means context.Background.
	ctx context.Context
	// rp is the rollback point; nil without a database section.
	rp *fakeRollbackPoint
	// self is the updater's own update; nil skips it (self_test.go).
	self *SelfOptions
}

// testNow is a Monday, 10:00 UTC.
var testNow = time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)

// newEnv runs v1.0.0 (digest 'a') of the cloud.
func newEnv(t *testing.T) *env {
	t.Helper()
	stateDir := filepath.Join(t.TempDir(), "state")
	e := &env{t: t, feed: updatetest.New(t), now: testNow, serial: 1}
	e.rt = newFakeRuntime(t, stateDir)
	e.rt.addImage('a', "v1.0.0", true)
	e.rt.start(digest('a'))
	e.cfg = Config{
		Component:       update.ComponentCloud,
		Repository:      testRepo,
		Mode:            protocol.UpdateModeAuto,
		Channel:         update.ChannelStable,
		FeedURL:         e.feed.BaseURL(),
		ReadinessURL:    "http://172.31.250.3:8080/readyz",
		ReadinessStatus: "ok",
		RollbackTimeout: DefaultRollbackTimeout,
		BackupTimeout:   DefaultBackupTimeout,
		StateDir:        stateDir,
		BackupCommand:   []string{"/usr/bin/systemctl", "start", "zeroaggro-backup"},
		Docker:          DefaultDocker,
		Compose: Compose{
			ProjectDir: "/opt/zeroaggro/deploy", Files: []string{"/opt/zeroaggro/deploy/compose.yaml"},
			Service: "cloud", EnvFile: "/opt/zeroaggro/deploy/.env",
			OverrideFile: "/etc/zeroaggro/cloud-image.yaml",
		},
	}
	return e
}

// manifest returns a manifest of version with the cloud image digest(c).
func (e *env) manifest(version string, c byte) update.Manifest {
	m := updatetest.Manifest(update.ChannelStable, version, e.serial, e.now)
	e.serial++
	m.Images = []update.Image{{
		Component: update.ComponentCloud, Repository: testRepo, Tag: version,
		Digest: digest(c), Platforms: []string{"linux/amd64"},
	}}
	return m
}

// publish publishes a release of version with image digest(c) that the
// registry serves.
func (e *env) publish(version string, c byte) update.Manifest {
	if _, ok := e.rt.images[digest(c)]; !ok {
		e.rt.addImage(c, version, false)
	}
	m := e.manifest(version, c)
	e.feed.Publish(m)
	return m
}

func (e *env) run() (res Result) {
	e.t.Helper()
	ctx := e.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	var rp RollbackPoint
	if e.rp != nil {
		rp = e.rp
	}
	return Run(ctx, Options{
		Config: e.cfg, Runtime: e.rt, RollbackPoint: rp, Keys: e.feed.Keys(), HTTPClient: e.feed.HTTPClient(),
		Self: e.self,
		Now:  func() time.Time { return e.now },
		Sleep: func(ctx context.Context, d time.Duration) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			e.now = e.now.Add(d)
			return nil
		},
	})
}

// runCrash runs and expects the fake to crash at its crashAt step.
func (e *env) runCrash() {
	e.t.Helper()
	step := e.rt.crashAt
	defer func() {
		r := recover()
		if _, ok := r.(crash); !ok {
			e.t.Fatalf("crash at %q: run did not reach the step (recovered %v)", step, r)
		}
	}()
	e.run()
}

func (e *env) state() stateFile {
	e.t.Helper()
	st, err := loadState(e.cfg.StateDir, e.cfg.Component)
	if err != nil {
		e.t.Fatal(err)
	}
	return st
}

func (e *env) pending() *pendingFile {
	e.t.Helper()
	p, err := loadPending(e.cfg.StateDir)
	if err != nil {
		e.t.Fatal(err)
	}
	return p
}

// expect checks a result's outcome, state and code.
func (e *env) expect(res Result, outcome Outcome, state protocol.UpdateState, code string) {
	e.t.Helper()
	if res.Outcome != outcome || res.Status.State != state || res.Status.LastError != code {
		e.t.Fatalf("result %s/%s/%q, want %s/%s/%q (calls %v)", res.Outcome, res.Status.State, res.Status.LastError,
			outcome, state, code, e.rt.calls)
	}
	// status.json holds the same.
	var st Status
	if ok, err := updatestate.ReadJSON(filepath.Join(e.cfg.StateDir, statusName), maxStateFile, &st); res.Outcome != OutcomeBusy && (!ok || err != nil || st.State != state || st.LastError != code) {
		e.t.Fatalf("status.json: %+v ok=%v err=%v", st, ok, err)
	}
}

// holdLock takes the updater's lock until the returned func is called;
// that func returns once the lock is free again.
func holdLock(t *testing.T, dir string) (release func()) {
	t.Helper()
	if err := updatestate.EnsureDir(dir); err != nil {
		t.Fatal(err)
	}
	held, done, unlocked := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		unlocked <- updatestate.WithLock(filepath.Join(dir, lockName), 0, func() error {
			close(held)
			<-done
			return nil
		})
	}()
	select {
	case <-held:
	case err := <-unlocked:
		t.Fatalf("could not take the lock: %v", err)
	}
	return func() {
		close(done)
		if err := <-unlocked; err != nil {
			t.Errorf("holding the lock: %v", err)
		}
	}
}
