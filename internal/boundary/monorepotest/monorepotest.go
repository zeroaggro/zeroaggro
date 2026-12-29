// Package monorepotest is for tests that compare public/ with files outside it
// (docs, workflows, the private migrations). Those files are not in the
// exported public repository.
package monorepotest

import (
	"testing"

	"github.com/zeroaggro/zeroaggro/internal/boundary"
)

// Root returns the monorepo's root for a test of a package below public/. In
// the exported public repository it skips the test instead.
func Root(t testing.TB) string {
	t.Helper()
	root, err := boundary.MonorepoRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	if root == "" {
		t.Skip("exported public repository: this test compares files that exist only in the monorepo")
	}
	return root
}
