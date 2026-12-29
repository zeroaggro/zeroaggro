package hostupdate

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// fakeDB is the database server behind the fake rollback point: each
// database's content is the version whose schema it holds.
type fakeDB struct {
	live DBName
	dbs  map[DBName]string
	// late is a snapshot the server still finishes after Snapshot gave up
	// (lateSnapshot); it appears at the next Exists.
	late DBName
}

// migrate is a container of version starting with migrations: the live
// database gets its schema.
func (d *fakeDB) migrate(version string) {
	if _, ok := d.dbs[d.live]; ok {
		d.dbs[d.live] = version
	}
}

// fakeRollbackPoint is a RollbackPoint over the fake runtime's fakeDB. It
// shares the runtime's lock and call log, so tests see the order of service
// and database steps, and it fails a test that snapshots or swaps while the
// service runs.
type fakeRollbackPoint struct {
	f *fakeRuntime
	// size and free are what Space reports.
	size, free int64
	// fail* make that method fail without an effect.
	failSpace, failExists, failSnapshot, failSwap, failDrop, failDerived error
	// otherSession is a session on the live database that is not the
	// service's (an operator's psql): the copy and the renames refuse.
	otherSession bool
	// lateSnapshot makes Snapshot give up while the server finishes the
	// copy anyway.
	lateSnapshot bool
	// images records, per call ("space", "snapshot", ...), the image the
	// rollback point was bound to (WithImage); unsupported lists image IDs
	// without the database commands (codeRollbackPointUnsupported).
	images      map[string][]DBImage
	unsupported map[string]bool
}

// boundFakeRP is the fake rollback point bound to an image.
type boundFakeRP struct {
	p     *fakeRollbackPoint
	image DBImage
}

func (p *fakeRollbackPoint) WithImage(img DBImage) RollbackPoint { return boundFakeRP{p, img} }

// bind records the image of call and refuses an unsupported one. A bound
// image that is not here (pruned) is pulled again by its Ref, as SQLite
// does ("db repull" in the calls); without a Ref that names it, the call
// fails like a "docker run --pull never" of a missing image.
func (b boundFakeRP) bind(call string) error {
	b.p.f.mu.Lock()
	defer b.p.f.mu.Unlock()
	if b.p.images == nil {
		b.p.images = map[string][]DBImage{}
	}
	b.p.images[call] = append(b.p.images[call], b.image)
	if b.image.ID != "" {
		for _, im := range b.p.f.images {
			if im.id != b.image.ID || im.pulled {
				continue
			}
			if b.image.Ref.IsZero() || b.image.Ref.Digest() != im.digest {
				return fmt.Errorf("Unable to find image '%s' locally", b.image.ID)
			}
			b.p.f.record("db repull " + b.image.Ref.String())
			im.pulled = true
		}
	}
	if b.p.unsupported[b.image.ID] {
		return codedError{codeRollbackPointUnsupported, fmt.Errorf("image %s has no database commands", b.image.ID)}
	}
	return nil
}

func (b boundFakeRP) WithImage(img DBImage) RollbackPoint { return boundFakeRP{b.p, img} }

func (b boundFakeRP) Space(ctx context.Context) (Space, error) {
	if err := b.bind("space"); err != nil {
		return Space{}, err
	}
	return b.p.Space(ctx)
}

func (b boundFakeRP) Exists(ctx context.Context, names ...DBName) (map[DBName]bool, error) {
	if err := b.bind("exists"); err != nil {
		return nil, err
	}
	return b.p.Exists(ctx, names...)
}

func (b boundFakeRP) Derived(ctx context.Context) ([]DBName, error) {
	if err := b.bind("derived"); err != nil {
		return nil, err
	}
	return b.p.Derived(ctx)
}

func (b boundFakeRP) Snapshot(ctx context.Context, snap DBName) error {
	if err := b.bind("snapshot"); err != nil {
		return err
	}
	return b.p.Snapshot(ctx, snap)
}

func (b boundFakeRP) Swap(ctx context.Context, failed, snap DBName) error {
	if err := b.bind("swap"); err != nil {
		return err
	}
	return b.p.Swap(ctx, failed, snap)
}

func (b boundFakeRP) Drop(ctx context.Context, snap DBName) error {
	if err := b.bind("drop"); err != nil {
		return err
	}
	return b.p.Drop(ctx, snap)
}

func (b boundFakeRP) StopCopy(ctx context.Context) error {
	if err := b.bind("stopcopy"); err != nil {
		return err
	}
	return b.p.StopCopy(ctx)
}

// imagesOf returns the image IDs call ran with.
func (p *fakeRollbackPoint) imagesOf(call string) []string {
	var out []string
	for _, img := range p.boundOf(call) {
		out = append(out, img.ID)
	}
	return out
}

// boundOf returns the images call ran with.
func (p *fakeRollbackPoint) boundOf(call string) []DBImage {
	p.f.mu.Lock()
	defer p.f.mu.Unlock()
	return slices.Clone(p.images[call])
}

// Crash steps of the fake rollback point (fakeRuntime.crashAt):
// "snapshot" and "snapshotted" (before and after the copy), "swap" and
// "swapped" (before and after the renames), "drop" (before a drop).

// withDB configures the database section and a fake rollback point with a
// live database "zeroaggro" holding v1.0.0's schema.
func (e *env) withDB() *fakeRollbackPoint {
	e.cfg.Database = &Database{Service: "postgres", Name: "zeroaggro", User: "postgres"}
	e.rt.db = &fakeDB{live: "zeroaggro", dbs: map[DBName]string{"zeroaggro": "v1.0.0"}}
	e.rp = &fakeRollbackPoint{f: e.rt, size: 1 << 30, free: 100 << 30}
	return e.rp
}

// dbs returns a copy of the databases.
func (e *env) dbs() map[DBName]string {
	e.rt.mu.Lock()
	defer e.rt.mu.Unlock()
	return maps.Clone(e.rt.db.dbs)
}

// publishUnsafe publishes a release of version with image digest(c),
// whose migrations run when it starts, with rollback floor floor.
func (e *env) publishUnsafe(version string, c byte, floor string) update.Manifest {
	im := e.rt.addImage(c, version, false)
	im.migrates = true
	m := e.manifest(version, c)
	m.Images[0].RollbackFloor = floor
	e.feed.Publish(m)
	return m
}

func (p *fakeRollbackPoint) lock(call string) *fakeDB {
	p.f.mu.Lock()
	p.f.record("db " + call)
	return p.f.db
}

// serviceRuns reports a running service: it holds the live database.
func (p *fakeRollbackPoint) serviceRuns() bool {
	return p.f.container != nil && p.f.container.Running
}

func (p *fakeRollbackPoint) Space(ctx context.Context) (Space, error) {
	_ = p.lock("space")
	defer p.f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Space{}, err
	}
	if p.failSpace != nil {
		return Space{}, p.failSpace
	}
	return Space{Database: p.size, Free: p.free}, nil
}

func (p *fakeRollbackPoint) Exists(ctx context.Context, names ...DBName) (map[DBName]bool, error) {
	d := p.lock("exists " + joinNames(names))
	defer p.f.mu.Unlock()
	if err := checkNames(names...); err != nil {
		p.f.t.Errorf("Exists(%v): %v", names, err)
		return nil, err
	}
	if p.failExists != nil {
		return nil, p.failExists
	}
	if d.late != "" {
		d.dbs[d.late] = d.dbs[d.live]
		d.late = ""
	}
	out := map[DBName]bool{}
	for _, n := range names {
		_, out[n] = d.dbs[n]
	}
	return out, nil
}

func (p *fakeRollbackPoint) Derived(ctx context.Context) ([]DBName, error) {
	d := p.lock("derived")
	defer p.f.mu.Unlock()
	if p.failDerived != nil {
		return nil, p.failDerived
	}
	if d.late != "" {
		d.dbs[d.late] = d.dbs[d.live]
		d.late = ""
	}
	var out []DBName
	for n := range d.dbs {
		if IsSnapshotOf(n, d.live) || isKeptOf(n, d.live) {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out, nil
}

func (p *fakeRollbackPoint) Snapshot(ctx context.Context, snap DBName) error {
	d := p.lock("snapshot " + string(snap))
	defer p.f.mu.Unlock()
	if !IsSnapshotOf(snap, d.live) {
		p.f.t.Errorf("Snapshot(%s): not a snapshot name", snap)
		return errors.New("not a snapshot name")
	}
	if p.serviceRuns() {
		p.f.t.Errorf("Snapshot(%s) while the service runs", snap)
	}
	if p.serviceRuns() || p.otherSession {
		return fmt.Errorf(`ERROR:  source database %q is being accessed by other users`, d.live)
	}
	if _, ok := d.dbs[snap]; ok {
		return fmt.Errorf(`ERROR:  database %q already exists`, snap)
	}
	if p.failSnapshot != nil {
		return p.failSnapshot
	}
	p.f.maybeCrash("snapshot")
	if p.lateSnapshot {
		d.late = snap
		return context.DeadlineExceeded
	}
	d.dbs[snap] = d.dbs[d.live]
	p.f.maybeCrash("snapshotted")
	return nil
}

func (p *fakeRollbackPoint) Swap(ctx context.Context, failed, snap DBName) error {
	d := p.lock("swap " + string(failed) + " " + string(snap))
	defer p.f.mu.Unlock()
	if p.serviceRuns() {
		p.f.t.Errorf("Swap(%s, %s) while the service runs", failed, snap)
		return errors.New("swap while the service runs")
	}
	if p.otherSession {
		return fmt.Errorf(`ERROR:  database %q is being accessed by other users`, d.live)
	}
	_, hasLive := d.dbs[d.live]
	_, hasSnap := d.dbs[snap]
	_, hasFailed := d.dbs[failed]
	if !hasLive || !hasSnap || hasFailed {
		return fmt.Errorf("ERROR:  cannot rename: %s exists %v, %s exists %v, %s exists %v", d.live, hasLive, snap, hasSnap, failed, hasFailed)
	}
	if p.failSwap != nil {
		return p.failSwap
	}
	p.f.maybeCrash("swap")
	d.dbs[failed] = d.dbs[d.live]
	d.dbs[d.live] = d.dbs[snap]
	delete(d.dbs, snap)
	p.f.maybeCrash("swapped")
	return nil
}

func (p *fakeRollbackPoint) Drop(ctx context.Context, snap DBName) error {
	d := p.lock("drop " + string(snap))
	defer p.f.mu.Unlock()
	if !IsSnapshotOf(snap, d.live) {
		p.f.t.Errorf("Drop(%s): not a snapshot of %s", snap, d.live)
		return errors.New("not a snapshot")
	}
	if p.failDrop != nil {
		return p.failDrop
	}
	p.f.maybeCrash("drop")
	delete(d.dbs, snap)
	return nil
}

// StopCopy records the call: the fake's copy never outlives Snapshot.
func (p *fakeRollbackPoint) StopCopy(ctx context.Context) error {
	_ = p.lock("stopcopy")
	defer p.f.mu.Unlock()
	return nil
}

// dbCalls returns the fake rollback point's calls, in order.
func (f *fakeRuntime) dbCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(f.calls), func(c string) bool { return !strings.HasPrefix(c, "db ") })
}
