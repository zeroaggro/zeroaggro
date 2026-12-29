package hostupdate

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

// sqliteFixture is a relay Compose project whose service container runs
// image 'a' as user 65532 and carries the database commands' label.
type sqliteFixture struct {
	*dockerFixture
	s       *SQLite
	cid     string
	running bool
	// run is the "docker run" argv up to and including "-config <file>",
	// for image 'a'.
	run string
}

func newSQLiteFixture(t *testing.T) *sqliteFixture {
	t.Helper()
	f := &sqliteFixture{dockerFixture: newDockerFixture(t), cid: strings.Repeat("c", 64), running: true}
	f.cfg.Component = "relay"
	f.cfg.Compose.Service = "relay"
	f.cfg.Database = &Database{Service: "relay", Name: RelayDBName, RelayConfig: DefaultRelayConfig, SnapshotTimeout: DefaultSnapshotTimeout}
	f.d.cfg = f.cfg
	f.s = NewSQLite(f.d, f.cfg)
	f.setContainer(true, imageID('a'))
	f.setImage(imageID('a'), dbCommandsVersion)
	f.setImage(imageID('b'), dbCommandsVersion)
	f.run = f.runArgv(imageID('a'))
	return f
}

func (f *sqliteFixture) setContainer(running bool, image string) {
	f.running = running
	f.r.answers[f.compose+" ps --all --quiet relay"] = f.cid + "\n"
	state := `"State":{"Running":false,"Status":"exited"}`
	if running {
		state = `"State":{"Running":true,"Status":"running"}`
	}
	f.r.answers[f.cfg.Docker+" container inspect "+f.cid] = `[{"Id":"` + f.cid + `","Image":"` + image + `",` + state +
		`,"Config":{"User":"65532:65532"},"Name":"/relay-relay-1"}]`
}

// setImage answers the inspect of image id, with the database commands'
// label at version label ("" for none).
func (f *sqliteFixture) setImage(id, label string) {
	labels := `"org.opencontainers.image.version":"v1.0.0"`
	if label != "" {
		labels += `,"` + dbCommandsLabel + `":"` + label + `"`
	}
	f.r.answers[f.cfg.Docker+" image inspect "+id] = `[{"Id":"` + id + `","RepoDigests":["` + testRepo + `@` + digest('a') +
		`"],"Config":{"Labels":{` + labels + `}}}]`
}

func (f *sqliteFixture) runArgv(image string) string {
	return f.cfg.Docker + " run --rm --name " + f.s.containerName() + " --pull never --network none --volumes-from " + f.cid +
		" --read-only --tmpfs /tmp --cap-drop ALL --security-opt no-new-privileges --label org.zeroaggro.updater=rollback-point" +
		" --env SQLITE_TMPDIR=/tmp --entrypoint /usr/local/bin/zeroaggro-relay --user 65532:65532 " + image +
		" db %s -config /etc/zeroaggro/relay.json"
}

// cmd is the run argv of op in image 'a', followed by args.
func (f *sqliteFixture) cmd(op string, args ...string) string {
	return strings.Join(append([]string{strings.Replace(f.run, "%s", op, 1)}, args...), " ")
}

// runs returns the docker run commands that ran.
func (f *sqliteFixture) runs() []string {
	var out []string
	for _, a := range f.r.argvs() {
		if strings.HasPrefix(a, f.cfg.Docker+" run ") || strings.HasPrefix(a, f.cfg.Docker+" rm ") {
			out = append(out, a)
		}
	}
	return out
}

func TestSQLiteNames(t *testing.T) {
	f := newSQLiteFixture(t)
	for n, want := range map[DBName]string{
		"relay":                     "live",
		"relay_pre_v1_2_0":          "pre_v1_2_0",
		"relay_failed_v1_2_0":       "failed_v1_2_0",
		"relay_unverified_v1_2_0":   "unverified_v1_2_0",
		"relay_pre_v1_2_0_edge_1_g": "pre_v1_2_0_edge_1_g",
	} {
		if got, err := f.s.arg(n); err != nil || got != want {
			t.Errorf("arg(%s) = %q, %v; want %q", n, got, err, want)
		}
	}
	for _, n := range []DBName{"zeroaggro", "zeroaggro_pre_v1_2_0", "relay_other", "relayx_pre_v1"} {
		if got, err := f.s.arg(n); err == nil {
			t.Errorf("arg(%s) = %q, want an error", n, got)
		}
	}
	// One container name per project and service, a valid Docker name.
	other := NewSQLite(f.d, Config{Compose: Compose{ProjectDir: f.cfg.Compose.ProjectDir, Service: "relay2"}, Database: f.cfg.Database})
	if f.s.containerName() == other.containerName() || !strings.HasPrefix(f.s.containerName(), "zeroaggro-updater-db-") || len(f.s.containerName()) != len("zeroaggro-updater-db-")+12 {
		t.Fatalf("container names %q, %q", f.s.containerName(), other.containerName())
	}
}

// The relay's backup lands in the data volume before the snapshot, so its
// free-space check counts it; Postgres' dump goes elsewhere.
func TestSpaceRequired(t *testing.T) {
	const gib = 1 << 30
	relay := Space{Database: 4 * gib, Backup: 4 * gib}
	cloud := Space{Database: 4 * gib}
	if relay.required() != 10*gib || cloud.required() != 6*gib {
		t.Fatalf("required: relay %d, cloud %d", relay.required(), cloud.required())
	}
}

func TestSQLiteSpaceExistsDerived(t *testing.T) {
	f := newSQLiteFixture(t)
	f.r.answers[f.cmd("space")] = `{"database":4096,"free":1048576}` + "\n"
	if sp, err := f.s.Space(t.Context()); err != nil || sp != (Space{Database: 4096, Free: 1 << 20, Backup: 4096}) {
		t.Fatalf("Space %+v %v", sp, err)
	}
	// While the relay runs, exists only looks: a pending swap fails it.
	f.r.answers[f.cmd("exists", "pre_v1_2_0", "failed_v1_2_0")] = `{"pre_v1_2_0":true,"failed_v1_2_0":false}` + "\n"
	ex, err := f.s.Exists(t.Context(), "relay_pre_v1_2_0", "relay_failed_v1_2_0")
	if err != nil || !ex["relay_pre_v1_2_0"] || ex["relay_failed_v1_2_0"] || len(ex) != 2 {
		t.Fatalf("Exists %v %v", ex, err)
	}
	// With it stopped, exists finishes a swap a crash cut off first.
	f.setContainer(false, imageID('a'))
	f.r.answers[f.cmd("exists", "-recover", "live", "pre_v1_2_0", "failed_v1_2_0")] = `{"live":true,"pre_v1_2_0":false,"failed_v1_2_0":true}` + "\n"
	ex, err = f.s.Exists(t.Context(), "relay", "relay_pre_v1_2_0", "relay_failed_v1_2_0")
	if err != nil || !ex["relay"] || ex["relay_pre_v1_2_0"] || !ex["relay_failed_v1_2_0"] {
		t.Fatalf("Exists after the stop %v %v", ex, err)
	}
	f.r.answers[f.cmd("list")] = `["failed_v1_1_0","pre_v1_2_0"]` + "\n"
	if got, err := f.s.Derived(t.Context()); err != nil || !slices.Equal(got, []DBName{"relay_failed_v1_1_0", "relay_pre_v1_2_0"}) {
		t.Fatalf("Derived %v %v", got, err)
	}
	if got := f.runs(); !slices.Equal(got, []string{
		f.cmd("space"),
		f.cmd("exists", "pre_v1_2_0", "failed_v1_2_0"),
		f.cmd("exists", "-recover", "live", "pre_v1_2_0", "failed_v1_2_0"),
		f.cmd("list"),
	}) {
		t.Fatalf("runs %q", got)
	}

	// Answers the updater does not trust.
	for name, tc := range map[string]struct {
		key, out string
		call     func() error
	}{
		"space incomplete": {f.cmd("space"), `{"database":4096}`, func() error { _, err := f.s.Space(t.Context()); return err }},
		"space negative":   {f.cmd("space"), `{"database":-1,"free":5}`, func() error { _, err := f.s.Space(t.Context()); return err }},
		"exists missing":   {f.cmd("exists", "-recover", "pre_v1_2_0"), `{}`, func() error { _, err := f.s.Exists(t.Context(), "relay_pre_v1_2_0"); return err }},
		"list odd name":    {f.cmd("list"), `["pre_v1_2_0","../x"]`, func() error { _, err := f.s.Derived(t.Context()); return err }},
		"not json":         {f.cmd("list"), `pre_v1_2_0`, func() error { _, err := f.s.Derived(t.Context()); return err }},
	} {
		f.r.answers[tc.key] = tc.out
		if err := tc.call(); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestSQLiteSnapshotSwapDrop(t *testing.T) {
	f := newSQLiteFixture(t)
	// Snapshot and swap refuse a running relay without running anything.
	if err := f.s.Snapshot(t.Context(), "relay_pre_v1_2_0"); err == nil || !strings.Contains(err.Error(), "still runs") {
		t.Fatalf("Snapshot of a running relay: %v", err)
	}
	if err := f.s.Swap(t.Context(), "relay_failed_v1_2_0", "relay_pre_v1_2_0"); err == nil {
		t.Fatal("Swap of a running relay passed")
	}
	// Drop works on a running relay: the snapshot file is not open.
	f.r.answers[f.cmd("drop-snapshot", "pre_v1_1_0")] = "{}\n"
	if err := f.s.Drop(t.Context(), "relay_pre_v1_1_0"); err != nil {
		t.Fatal(err)
	}
	f.setContainer(false, imageID('a'))
	f.r.answers[f.cmd("snapshot", "pre_v1_2_0")] = "{}\n"
	f.r.answers[f.cmd("swap", "unverified_v1_2_0", "pre_v1_2_0")] = "{}\n"
	if err := f.s.Snapshot(t.Context(), "relay_pre_v1_2_0"); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Swap(t.Context(), "relay_unverified_v1_2_0", "relay_pre_v1_2_0"); err != nil {
		t.Fatal(err)
	}
	if got := f.runs(); !slices.Equal(got, []string{
		f.cmd("drop-snapshot", "pre_v1_1_0"), f.cmd("snapshot", "pre_v1_2_0"), f.cmd("swap", "unverified_v1_2_0", "pre_v1_2_0"),
	}) {
		t.Fatalf("runs %q", got)
	}
	// Names the commands must never get.
	for name, err := range map[string]error{
		"snapshot of a kept name": f.s.Snapshot(t.Context(), "relay_failed_v1_2_0"),
		"drop of a kept name":     f.s.Drop(t.Context(), "relay_failed_v1_2_0"),
		"drop of the live name":   f.s.Drop(t.Context(), "relay"),
		"swap the wrong way":      f.s.Swap(t.Context(), "relay_pre_v1_2_0", "relay_failed_v1_2_0"),
		"another database":        f.s.Snapshot(t.Context(), "zeroaggro_pre_v1_2_0"),
	} {
		if err == nil {
			t.Errorf("%s passed", name)
		}
	}

	// A failed run removes its container (a cut-off snapshot must not keep
	// writing its partial file); StopCopy removes a leftover one.
	rm := f.cfg.Docker + " rm --force " + f.s.containerName()
	f.r.answers[rm] = ""
	f.r.errs[f.cmd("snapshot", "pre_v1_3_0")] = errors.New("exit status 1: db snapshot failed: database is locked")
	before := len(f.runs())
	if err := f.s.Snapshot(t.Context(), "relay_pre_v1_3_0"); err == nil {
		t.Fatal("a failed snapshot passed")
	}
	if err := f.s.StopCopy(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.r.errs[rm] = errors.New("Error response from daemon: No such container: " + f.s.containerName())
	if err := f.s.StopCopy(t.Context()); err != nil {
		t.Fatalf("StopCopy without a container: %v", err)
	}
	if got := f.runs()[before:]; !slices.Equal(got, []string{f.cmd("snapshot", "pre_v1_3_0"), rm, rm, rm}) {
		t.Fatalf("runs %q", got)
	}
}

// The commands run in the bound image, which must declare them: an older
// relay binary would read "db ..." as arguments and start the relay.
func TestSQLiteImage(t *testing.T) {
	f := newSQLiteFixture(t)
	f.setContainer(false, imageID('b'))
	b := f.s.WithImage(DBImage{ID: imageID('a'), User: "65532:65532"})
	f.r.answers[f.cmd("snapshot", "pre_v1_2_0")] = "{}\n"
	if err := b.Snapshot(t.Context(), "relay_pre_v1_2_0"); err != nil {
		t.Fatal(err)
	}
	// Unbound: the image the service's container runs.
	unbound := strings.Replace(f.runArgv(imageID('b')), "%s", "list", 1)
	f.r.answers[unbound] = "[]\n"
	if _, err := f.s.Derived(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := f.runs(); !slices.Equal(got, []string{f.cmd("snapshot", "pre_v1_2_0"), unbound}) {
		t.Fatalf("runs %q", got)
	}

	for name, label := range map[string]string{"no label": "", "other version": "2"} {
		f.setImage(imageID('a'), label)
		before := len(f.runs())
		_, err := b.Space(context.Background())
		if code(err) != codeRollbackPointUnsupported {
			t.Errorf("%s: Space %v, want %s", name, err, codeRollbackPointUnsupported)
		}
		if len(f.runs()) != before {
			t.Errorf("%s: ran %q", name, f.runs()[before:])
		}
	}

	// No container: nothing to take the volume from.
	f.r.answers[f.compose+" ps --all --quiet relay"] = ""
	if _, err := f.s.Space(t.Context()); err == nil || !strings.Contains(err.Error(), "docker compose create relay") {
		t.Fatalf("Space without a container: %v", err)
	}
	// A user the updater does not pass on.
	f.setContainer(true, imageID('b'))
	f.r.answers[f.cfg.Docker+" container inspect "+f.cid] = strings.Replace(f.r.answers[f.cfg.Docker+" container inspect "+f.cid], "65532:65532", "--privileged", 1)
	if _, err := f.s.Space(t.Context()); err == nil || !strings.Contains(err.Error(), "runs as") {
		t.Fatalf("Space with an odd user: %v", err)
	}
}

// The swap back runs in the previous version's image, as the user of the
// container that ran it: an image prune after the switch (nothing runs the
// previous image then) must not leave the relay stopped for good, and the
// release being rolled back must not choose the user its rollback runs as.
func TestSQLitePreviousImage(t *testing.T) {
	f := newSQLiteFixture(t)
	f.setContainer(false, imageID('b')) // the failed release's container, as 65532:65532
	ref := mustRef(t, testRepo, digest('a'))
	prev := f.s.WithImage(DBImage{ID: imageID('a'), Ref: ref, User: "1000:1000"})
	swap := strings.Replace(strings.Replace(f.runArgv(imageID('a')), "--user 65532:65532", "--user 1000:1000", 1), "%s", "swap", 1) +
		" failed_v1_2_0 pre_v1_2_0"
	f.r.answers[swap] = "{}\n"
	inspectID := f.cfg.Docker + " image inspect " + imageID('a')
	inspectRef := f.cfg.Docker + " image inspect " + ref.String()
	pull := f.cfg.Docker + " pull --quiet " + ref.String()
	present := f.r.answers[inspectID]

	// Present: no pull.
	if err := prev.Swap(t.Context(), "relay_failed_v1_2_0", "relay_pre_v1_2_0"); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(f.r.argvs(), pull) {
		t.Fatalf("pulled a present image: %q", f.r.argvs())
	}

	// Pruned: pulled again by digest, then the swap runs in it.
	prune := func() {
		delete(f.r.answers, inspectID)
		f.r.errs[inspectID] = errors.New("Error: No such image: " + imageID('a'))
		f.r.errs[inspectRef] = errors.New("Error: No such image: " + ref.String())
	}
	prune()
	f.r.answers[pull] = ""
	f.r.after[pull] = func() {
		delete(f.r.errs, inspectID)
		delete(f.r.errs, inspectRef)
		f.r.answers[inspectID] = present
		f.r.answers[inspectRef] = present
	}
	before := len(f.r.argvs())
	if err := prev.Swap(t.Context(), "relay_failed_v1_2_0", "relay_pre_v1_2_0"); err != nil {
		t.Fatal(err)
	}
	got := f.r.argvs()[before:]
	if i, j := slices.Index(got, pull), slices.Index(got, swap); i < 0 || j < i {
		t.Fatalf("calls %q: want the pull, then the swap", got)
	}

	// The digest names another image now, or the pull fails: no command
	// runs, and the error says why.
	for name, set := range map[string]func(){
		"other image": func() {
			f.r.after[pull] = func() {
				delete(f.r.errs, inspectRef)
				f.r.answers[inspectRef] = strings.Replace(present, imageID('a'), imageID('c'), 1)
			}
		},
		"pull fails": func() {
			delete(f.r.after, pull)
			f.r.errs[pull] = errors.New("exit status 1: manifest unknown")
		},
	} {
		prune()
		set()
		before := len(f.runs())
		err := prev.Swap(t.Context(), "relay_failed_v1_2_0", "relay_pre_v1_2_0")
		if err == nil || len(f.runs()) != before {
			t.Errorf("%s: Swap %v, ran %q", name, err, f.runs()[before:])
		}
	}

	// Without a reference (none recorded) a missing image is an error.
	prune()
	if err := f.s.WithImage(DBImage{ID: imageID('a')}).Swap(t.Context(), "relay_failed_v1_2_0", "relay_pre_v1_2_0"); err == nil {
		t.Fatal("ran without the image")
	}
}

func TestNewRollbackPointRelay(t *testing.T) {
	f := newSQLiteFixture(t)
	if _, ok := NewRollbackPoint(f.cfg, f.d).(*SQLite); !ok {
		t.Fatal("no SQLite rollback point for the relay")
	}
}

func mustRef(t *testing.T, repo, d string) ImageRef {
	t.Helper()
	ref, err := NewImageRef(repo, d)
	if err != nil {
		t.Fatal(err)
	}
	return ref
}
