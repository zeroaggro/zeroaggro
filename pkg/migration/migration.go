// Package migration holds the rule of ADR 0010's expand/contract policy
// that more than one tool reads: the rollback-unsafe header of a database
// migration. The release signer (public/internal/release) derives the
// manifest's rollback_floor from it, and the CI rollback check
// (e2e/internal/rollback) lets a migration that carries it fail the
// previous release.
//
// A migration is a *.sql file directly in a store's migrations directory
// (what the store embeds).
package migration

import (
	"fmt"
	"strings"
)

// dirs are the migrations directories of the image components, relative
// to the repository root, by component name (update.ComponentCloud,
// update.ComponentRelay). They are fixed here, so the signer refuses a
// component whose directory has no migration instead of reading "no unsafe
// migration" for good after the store moved.
var dirs = map[string]string{
	"cloud": "cloud/internal/store/migrations",
	"relay": "public/internal/relay/store/migrations",
}

// Dir returns the migrations directory of an image component, relative to
// the repository root (slash-separated); ok is false for any other name.
func Dir(component string) (dir string, ok bool) {
	dir, ok = dirs[component]
	return dir, ok
}

// RollbackUnsafeHeader marks a migration that breaks expand/contract: the
// previous release cannot run on the schema it leaves (ADR 0010).
const RollbackUnsafeHeader = "-- zeroaggro:rollback-unsafe"

// RollbackUnsafe reports whether any line of the migration sql, with
// surrounding whitespace and a UTF-8 BOM ignored, is exactly
// RollbackUnsafeHeader. The docs ask for it in the leading comment block,
// but it counts anywhere: migrations start with a description comment, and
// a header one line below it must not read as safe.
//
// A line that is not exactly the header but mentions zeroaggro together
// with rollback or unsafe, or rollback-unsafe with any prefix or separator
// (case-insensitive: "-- ZeroAggro rollback-unsafe", "/* zeroaggro:rollback-unsafe */",
// "-- zero-aggro:rollback-unsafe", "-- rollback_unsafe") is an error rather
// than a silent "safe": a missed flag makes a failed release unrecoverable
// without the backup, while a refusal only needs the file fixed.
func RollbackUnsafe(sql []byte) (bool, error) {
	s := strings.TrimPrefix(string(sql), "\ufeff")
	found := false
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line == RollbackUnsafeHeader {
			found = true
			continue
		}
		l := strings.ToLower(line)
		if strings.Contains(alnum(l), "rollbackunsafe") || strings.Contains(l, "zeroaggro") && (strings.Contains(l, "rollback") || strings.Contains(l, "unsafe")) {
			return false, fmt.Errorf("migration line %q looks like a rollback-unsafe header but is not exactly %q", line, RollbackUnsafeHeader)
		}
	}
	return found, nil
}

// IsMigration reports whether name, a slash-separated path relative to a
// migrations directory, is a migration: a *.sql file directly in it.
func IsMigration(name string) bool {
	return name != "" && !strings.Contains(name, "/") && strings.HasSuffix(name, ".sql")
}

// alnum is s with everything but ASCII letters and digits removed, so
// "rollback-unsafe", "rollback_unsafe" and "rollback unsafe" all read
// "rollbackunsafe".
func alnum(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, s)
}
