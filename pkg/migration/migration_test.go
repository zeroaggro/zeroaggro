package migration_test

import (
	"path/filepath"
	"testing"

	"github.com/zeroaggro/zeroaggro/internal/boundary/monorepotest"
	"github.com/zeroaggro/zeroaggro/pkg/migration"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

func TestRollbackUnsafe(t *testing.T) {
	cases := []struct {
		sql     string
		want    bool
		wantErr bool
	}{
		{"-- zeroaggro:rollback-unsafe\nDROP TABLE a;\n", true, false},
		{"-- zeroaggro:rollback-unsafe", true, false},
		{"\n\n  -- zeroaggro:rollback-unsafe  \r\nDROP TABLE a;\r\n", true, false},
		{"\ufeff-- zeroaggro:rollback-unsafe\n", true, false},
		{"", false, false},
		{"\n \n", false, false},
		{"CREATE TABLE a (id int);\n", false, false},
		// The header counts on any line: migrations start with a description.
		{"-- Adds a table.\n-- zeroaggro:rollback-unsafe\n", true, false},
		{"-- Drops a column.\n--\n-- More text.\n\nALTER TABLE a DROP COLUMN b;\n  -- zeroaggro:rollback-unsafe\n", true, false},
		{"-- zeroaggro is great\n", false, false},
		{"UPDATE s SET x = 1 WHERE starts_with(id, 'zeroaggro/dms/');\n", false, false},
		{"-- an unsafe rollback would hurt here\n", false, false},
		// Anything else naming zeroaggro with rollback or unsafe refuses.
		{"-- zeroaggro:rollback-safe\n", false, true},
		{"-- zeroaggro: rollback-unsafe\n", false, true},
		{"--zeroaggro:rollback-unsafe\n", false, true},
		{"-- ZEROAGGRO:ROLLBACK-UNSAFE\n", false, true},
		{"-- zeroaggro:Rollback-Unsafe\n", false, true},
		{"-- ZeroAggro rollback-unsafe\n", false, true},
		{"/* zeroaggro:rollback-unsafe */\n", false, true},
		{"-- zeroaggro:rollback-unsafe because of x\n", false, true},
		{"-- Adds a table.\n-- zeroaggro unsafe\n", false, true},
		{"-- zeroaggro:rollback-unsafe\n-- zeroaggro:rollback_unsafe\n", false, true},
		// So does rollback-unsafe with any other prefix or separator.
		{"-- rollback-unsafe\n", false, true},
		{"-- zero-aggro:rollback-unsafe\n", false, true},
		{"-- zeroagro:rollback-unsafe\n", false, true},
		{"-- Rollback Unsafe\n", false, true},
		{"/* rollback_unsafe */\n", false, true},
	}
	for _, tc := range cases {
		got, err := migration.RollbackUnsafe([]byte(tc.sql))
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("%q: got %v, %v; want %v, error %v", tc.sql, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestIsMigration(t *testing.T) {
	for name, want := range map[string]bool{
		"0001_init.sql": true,
		"0001_init.SQL": false,
		"README.md":     false,
		"sub/0002.sql":  false,
		"":              false,
		".sql":          true,
	} {
		if got := migration.IsMigration(name); got != want {
			t.Errorf("IsMigration(%q) = %v, want %v", name, got, want)
		}
	}
}

// TestDir pins Dir to the image components and to directories that hold
// migrations in this repository.
func TestDir(t *testing.T) {
	if dir, ok := migration.Dir(update.ComponentAgent); ok {
		t.Errorf("Dir(%q) = %q, want none", update.ComponentAgent, dir)
	}
	root := monorepotest.Root(t)
	for _, c := range []string{update.ComponentCloud, update.ComponentRelay} {
		dir, ok := migration.Dir(c)
		if !ok {
			t.Fatalf("Dir lacks %q", c)
		}
		got, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(dir), "*.sql"))
		if err != nil || len(got) == 0 {
			t.Errorf("%s: no migrations in %s (%v)", c, dir, err)
		}
	}
}
