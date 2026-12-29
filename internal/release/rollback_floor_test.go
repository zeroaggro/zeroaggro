package release_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/update"
)

const (
	cloudMigrations = "cloud/internal/store/migrations/"
	relayMigrations = "public/internal/relay/store/migrations/"
	unsafeHeader    = "-- zeroaggro:rollback-unsafe"
)

// floors is one signed release's version and its images' rollback floors.
type floors struct {
	version, cloud, relay string
}

// signEdgeFloors signs commit on edge and returns the verified manifest's
// version and rollback floors.
func (f *fixture) signEdgeFloors(commit string) floors {
	f.t.Helper()
	f.readyEdge(commit)
	f.advance(time.Minute)
	env, err := f.signer().Sign(ctx, edgeRequest(commit))
	if err != nil {
		f.t.Fatal(err)
	}
	m, _ := f.verify(env, update.ChannelEdge, update.State{})
	return manifestFloors(f.t, m)
}

func manifestFloors(t *testing.T, m update.Manifest) floors {
	t.Helper()
	c, ok := m.Image(update.ComponentCloud)
	if !ok {
		t.Fatal("no cloud image")
	}
	r, ok := m.Image(update.ComponentRelay)
	if !ok {
		t.Fatal("no relay image")
	}
	return floors{version: m.Version, cloud: c.RollbackFloor, relay: r.RollbackFloor}
}

// baseRelease signs a first edge release with the fixture's one safe
// migration per component, and returns it.
func baseRelease(f *fixture) floors {
	f.t.Helper()
	base := f.signEdgeFloors(f.commit("feat: base"))
	if base.cloud != "" || base.relay != "" {
		f.t.Fatalf("base release has floors %+v", base)
	}
	return base
}

func wantFloors(t *testing.T, got floors, cloud, relay string) {
	t.Helper()
	if got.cloud != cloud || got.relay != relay {
		t.Fatalf("release %s: cloud floor %q relay floor %q, want %q %q", got.version, got.cloud, got.relay, cloud, relay)
	}
}

func TestSignRollbackFloor(t *testing.T) {
	t.Run("the first release has no floor", func(t *testing.T) {
		f := newFixture(t)
		baseRelease(f)
	})

	t.Run("an added cloud migration with the header sets the cloud floor only", func(t *testing.T) {
		f := newFixture(t)
		baseRelease(f)
		// CRLF, a BOM and blank lines before the header still count.
		f.write(cloudMigrations+"0002_drop_col.sql", "\ufeff\r\n  \r\n"+unsafeHeader+"\r\nALTER TABLE a DROP COLUMN id;\r\n")
		f.write(relayMigrations+"0002_add.sql", "ALTER TABLE a ADD COLUMN b int;\n")
		r := f.signEdgeFloors(f.commit("feat: contract"))
		wantFloors(t, r, r.version, "")
	})

	t.Run("an added relay migration with the header sets the relay floor only", func(t *testing.T) {
		f := newFixture(t)
		baseRelease(f)
		f.write(relayMigrations+"0002_drop.sql", unsafeHeader+"\nDROP TABLE a;\n")
		r := f.signEdgeFloors(f.commit("feat: contract relay"))
		wantFloors(t, r, "", r.version)
	})

	t.Run("a header below the description comment counts", func(t *testing.T) {
		f := newFixture(t)
		baseRelease(f)
		f.write(cloudMigrations+"0002_late.sql", "-- Drops column id: nothing reads it since v0.3.\n"+unsafeHeader+"\nALTER TABLE a DROP COLUMN id;\n")
		r := f.signEdgeFloors(f.commit("feat: header on line 2"))
		wantFloors(t, r, r.version, "")
	})

	t.Run("a normal migration is safe", func(t *testing.T) {
		f := newFixture(t)
		baseRelease(f)
		f.write(cloudMigrations+"0002_add.sql", "-- Adds column b (expand).\nALTER TABLE a ADD COLUMN b int;\n")
		wantFloors(t, f.signEdgeFloors(f.commit("feat: expand")), "", "")
	})

	t.Run("the floor is carried forward across releases without new migrations", func(t *testing.T) {
		f := newFixture(t)
		baseRelease(f)
		f.write(cloudMigrations+"0002_drop_col.sql", unsafeHeader+"\nALTER TABLE a DROP COLUMN id;\n")
		b := f.signEdgeFloors(f.commit("feat: contract"))
		wantFloors(t, b, b.version, "")
		// Unrelated changes and safe migrations do not move the floor; it
		// stays at the release that added the unsafe one.
		f.write("README.md", "one\n")
		c := f.signEdgeFloors(f.commit("docs: one"))
		wantFloors(t, c, b.version, "")
		f.write(relayMigrations+"0002_add.sql", "ALTER TABLE a ADD COLUMN b int;\n")
		f.write(cloudMigrations+"0003_add.sql", "ALTER TABLE a ADD COLUMN c int;\n")
		d := f.signEdgeFloors(f.commit("feat: two"))
		wantFloors(t, d, b.version, "")
	})

	t.Run("a header added to a released migration raises the floor", func(t *testing.T) {
		f := newFixture(t)
		baseRelease(f)
		f.write(cloudMigrations+"0002_drop_col.sql", "ALTER TABLE a DROP COLUMN id;\n")
		b := f.signEdgeFloors(f.commit("feat: contract, header forgotten"))
		wantFloors(t, b, "", "")
		// The remedy: add the header afterwards. The floor becomes this
		// release, above the true one (b), so it errs on the safe side.
		f.write(cloudMigrations+"0002_drop_col.sql", unsafeHeader+"\nALTER TABLE a DROP COLUMN id;\n")
		c := f.signEdgeFloors(f.commit("fix: mark 0002 rollback-unsafe"))
		wantFloors(t, c, c.version, "")
		d := f.signEdgeFloors(f.commit("docs: later"))
		wantFloors(t, d, c.version, "")
	})

	t.Run("an edit of a released unsafe migration raises the floor", func(t *testing.T) {
		f := newFixture(t)
		baseRelease(f)
		f.write(cloudMigrations+"0002_drop_col.sql", unsafeHeader+"\nALTER TABLE a DROP COLUMN id;\n")
		f.signEdgeFloors(f.commit("feat: contract"))
		f.write(cloudMigrations+"0002_drop_col.sql", unsafeHeader+"\nALTER TABLE a DROP COLUMN id; -- edited\n")
		c := f.signEdgeFloors(f.commit("chore: edit 0002"))
		wantFloors(t, c, c.version, "")
	})

	t.Run("a new unsafe migration raises the floor", func(t *testing.T) {
		f := newFixture(t)
		baseRelease(f)
		f.write(cloudMigrations+"0002_drop_col.sql", unsafeHeader+"\nALTER TABLE a DROP COLUMN id;\n")
		b := f.signEdgeFloors(f.commit("feat: contract one"))
		f.write(cloudMigrations+"0003_drop_tbl.sql", unsafeHeader+"\nDROP TABLE a;\n")
		c := f.signEdgeFloors(f.commit("feat: contract two"))
		wantFloors(t, c, c.version, "")
		if c.version == b.version {
			t.Fatal("same version twice")
		}
	})

	t.Run("cloud and relay floors are independent", func(t *testing.T) {
		f := newFixture(t)
		baseRelease(f)
		f.write(cloudMigrations+"0002_drop_col.sql", unsafeHeader+"\nALTER TABLE a DROP COLUMN id;\n")
		b := f.signEdgeFloors(f.commit("feat: cloud contract"))
		f.write(relayMigrations+"0002_drop.sql", unsafeHeader+"\nDROP TABLE a;\n")
		c := f.signEdgeFloors(f.commit("feat: relay contract"))
		wantFloors(t, c, b.version, c.version)
		d := f.signEdgeFloors(f.commit("docs: later"))
		wantFloors(t, d, b.version, c.version)
	})

	t.Run("migrations of unsigned intermediate commits count", func(t *testing.T) {
		f := newFixture(t)
		baseRelease(f)
		f.write(cloudMigrations+"0002_drop_col.sql", unsafeHeader+"\nALTER TABLE a DROP COLUMN id;\n")
		f.commit("feat: contract (never signed on its own)")
		f.write("README.md", "next\n")
		r := f.signEdgeFloors(f.commit("docs: next"))
		wantFloors(t, r, r.version, "")
	})

	t.Run("a renamed migration counts as added", func(t *testing.T) {
		f := newFixture(t)
		f.write(cloudMigrations+"0001_init.sql", "CREATE TABLE a (id int);\n")
		f.write("drafts/0002_drop_col.sql", unsafeHeader+"\nALTER TABLE a DROP COLUMN id;\n")
		f.signEdgeFloors(f.commit("feat: base"))
		f.git("mv", "drafts/0002_drop_col.sql", cloudMigrations+"0002_drop_col.sql")
		r := f.signEdgeFloors(f.commit("feat: move the draft in"))
		wantFloors(t, r, r.version, "")
	})

	t.Run("only *.sql directly in the migrations directory count", func(t *testing.T) {
		f := newFixture(t)
		baseRelease(f)
		f.write(cloudMigrations+"notes.md", unsafeHeader+"\n")
		f.write(cloudMigrations+"old/0002_x.sql", unsafeHeader+"\n")
		f.write("cloud/internal/other/0002_x.sql", unsafeHeader+"\n")
		wantFloors(t, f.signEdgeFloors(f.commit("chore: unrelated files")), "", "")
	})

	t.Run("a re-run for the same commit keeps the floors", func(t *testing.T) {
		f := newFixture(t)
		baseRelease(f)
		f.write(cloudMigrations+"0002_drop_col.sql", unsafeHeader+"\nALTER TABLE a DROP COLUMN id;\n")
		c := f.commit("feat: contract")
		first := f.signEdgeFloors(c)
		wantFloors(t, f.signEdgeFloors(c), first.version, "")
	})

	t.Run("a malformed header refuses to sign", func(t *testing.T) {
		for _, header := range []string{
			"-- ZeroAggro rollback-unsafe",
			"/* zeroaggro:rollback-unsafe */",
			"-- ZEROAGGRO:ROLLBACK-UNSAFE",
			"-- zeroaggro: rollback-unsafe",
			"--zeroaggro:rollback_unsafe",
		} {
			f := newFixture(t)
			baseRelease(f)
			f.write(cloudMigrations+"0002_x.sql", "-- Drops table a.\n"+header+"\nDROP TABLE a;\n")
			f.refuseEdge(f.commit("feat: typo"), "looks like a rollback-unsafe header")
		}
	})

	t.Run("a malformed header in a modified migration refuses to sign", func(t *testing.T) {
		f := newFixture(t)
		baseRelease(f)
		f.write(cloudMigrations+"0001_init.sql", "-- zeroaggro:rollback unsafe\nCREATE TABLE a (id int);\n")
		f.refuseEdge(f.commit("fix: mark 0001"), "looks like a rollback-unsafe header")
	})

	t.Run("a component without migrations refuses to sign", func(t *testing.T) {
		f := newFixture(t)
		baseRelease(f)
		// The relay store moved its migrations; migration.Dir did not follow.
		f.write("public/internal/relay/db/0001_init.sql", "CREATE TABLE a (id int);\n")
		f.git("rm", "--quiet", relayMigrations+"0001_init.sql")
		f.refuseEdge(f.commit("refactor: move the relay migrations"), "relay has no migrations")
	})

	// Without a recorded floor (the channel's first release, or a manifest
	// signed before rollback_floor existed) the floor is derived again from
	// the base release's tree, failing closed: an unsafe migration that is
	// already there puts the floor at the base release.
	t.Run("first release: an unsafe migration already in the tree sets its version", func(t *testing.T) {
		f := newFixture(t)
		f.write(cloudMigrations+"0001_init.sql", unsafeHeader+"\nCREATE TABLE a (id int);\n")
		a := f.signEdgeFloors(f.commit("feat: first"))
		wantFloors(t, a, a.version, "")
		b := f.signEdgeFloors(f.commit("docs: second"))
		wantFloors(t, b, a.version, "")
		c := f.signEdgeFloors(f.commit("docs: third"))
		wantFloors(t, c, a.version, "") // carried, not moved to b
	})

	t.Run("first release: a misspelt header already in the tree counts as unsafe", func(t *testing.T) {
		f := newFixture(t)
		f.write(relayMigrations+"0001_init.sql", "-- ZeroAggro rollback-unsafe\nCREATE TABLE a (id int);\n")
		a := f.signEdgeFloors(f.commit("feat: first"))
		wantFloors(t, a, "", a.version)
	})

	t.Run("no recorded floor: a re-run re-derives it", func(t *testing.T) {
		f := newFixture(t)
		baseRelease(f)
		f.write(cloudMigrations+"0002_drop_col.sql", unsafeHeader+"\nALTER TABLE a DROP COLUMN id;\n")
		c := f.commit("feat: contract")
		b := f.signEdgeFloors(c)
		dropFloors(t, filepath.Join(f.cfg.StateDir, "edge.json"))
		wantFloors(t, f.signEdgeFloors(c), b.version, "")
	})

	t.Run("no recorded floor: a state from before rollback_floor", func(t *testing.T) {
		f := newFixture(t)
		baseRelease(f)
		f.write(cloudMigrations+"0002_drop_col.sql", unsafeHeader+"\nALTER TABLE a DROP COLUMN id;\n")
		b := f.signEdgeFloors(f.commit("feat: contract"))
		wantFloors(t, b, b.version, "")
		dropFloors(t, filepath.Join(f.cfg.StateDir, "edge.json"))
		c := f.signEdgeFloors(f.commit("docs: next"))
		wantFloors(t, c, b.version, "") // b is the previous release: re-derived, not lost
		d := f.signEdgeFloors(f.commit("docs: later"))
		wantFloors(t, d, b.version, "")
	})

	t.Run("stable: floors over the stable releases", func(t *testing.T) {
		f := newFixture(t)
		v1 := f.signStableFloors(f.commit("feat: one"), "v1.0.0")
		wantFloors(t, v1, "", "")
		f.write(cloudMigrations+"0002_drop_col.sql", unsafeHeader+"\nALTER TABLE a DROP COLUMN id;\n")
		f.commit("feat: contract")
		v11 := f.signStableFloors(f.commit("feat: more"), "v1.1.0")
		wantFloors(t, v11, "v1.1.0", "")
		v12 := f.signStableFloors(f.commit("feat: later"), "v1.2.0")
		wantFloors(t, v12, "v1.1.0", "")
	})
}

// refuseEdge makes commit signable on edge and wants Sign to refuse it
// with an error containing want.
func (f *fixture) refuseEdge(commit, want string) {
	f.t.Helper()
	f.readyEdge(commit)
	_, err := f.signer().Sign(ctx, edgeRequest(commit))
	if err == nil || !strings.Contains(err.Error(), want) {
		f.t.Fatalf("Sign: err %v, want one containing %q", err, want)
	}
}

// signStableFloors tags commit as tag, signs it on stable and returns the
// floors.
func (f *fixture) signStableFloors(commit, tag string) floors {
	f.t.Helper()
	f.tag(tag, commit, "zeroaggro "+tag+"\n")
	f.ci(commit, "success")
	f.publish(update.ChannelStable, tag)
	f.advance(time.Minute)
	env, err := f.signer().Sign(ctx, stableRequest(tag))
	if err != nil {
		f.t.Fatal(err)
	}
	m, _ := f.verify(env, update.ChannelStable, update.State{})
	return manifestFloors(f.t, m)
}

// dropFloors removes every rollback_floor from a signer state file, as a
// state written before the field existed looks.
func dropFloors(t *testing.T, path string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var st map[string]any
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	dropped := 0
	for _, im := range st["manifest"].(map[string]any)["images"].([]any) {
		if _, ok := im.(map[string]any)["rollback_floor"]; ok {
			delete(im.(map[string]any), "rollback_floor")
			dropped++
		}
	}
	if dropped == 0 {
		t.Fatal("no floor in the state to drop")
	}
	out, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatal(err)
	}
}
