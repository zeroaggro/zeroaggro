package boundary

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// publicModule returns the public module's directory and, in the monorepo,
// the repository root (empty in the exported public repository).
func publicModule(t *testing.T) (publicDir, repoRoot string) {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	publicDir, err := FindModuleRoot(filepath.Dir(file))
	if err != nil {
		t.Fatal(err)
	}
	repoRoot, err = MonorepoRoot(publicDir)
	if err != nil {
		t.Fatal(err)
	}
	return publicDir, repoRoot
}

// TestPublicDoesNotDependOnCloud is the merge-gate check on the real tree, in
// the monorepo and in the exported public repository.
func TestPublicDoesNotDependOnCloud(t *testing.T) {
	publicDir, root := publicModule(t)
	if root != "" {
		if got := CloudModulePath(filepath.Join(root, "cloud", "go.mod")); got != DefaultCloudModule {
			t.Errorf("cloud module = %q, want %q (update DefaultCloudModule)", got, DefaultCloudModule)
		}
	}
	v, err := CheckPublic(publicDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range v {
		t.Errorf("boundary violation: public/ must not depend on cloud/: %s", x)
	}
}

// TestPublicUnitsMatchDeploy keeps the units published with the public
// repository byte-identical to the ones in deploy/, which the drills test.
func TestPublicUnitsMatchDeploy(t *testing.T) {
	publicDir, root := publicModule(t)
	if root == "" {
		t.Skip("not in the monorepo: there is no second copy to compare")
	}
	for _, unit := range []string{"agent/zeroaggro-agent.service"} {
		want, err := os.ReadFile(filepath.Join(root, "deploy", filepath.FromSlash(unit)))
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(publicDir, "deploy", filepath.FromSlash(unit)))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("public/deploy/%s differs from deploy/%s; change both together", unit, unit)
		}
	}
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

const testCloudModule = "example.com/acme/cloud"

func fixtureRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	write(t, filepath.Join(root, "go.work"), "go 1.27\n")
	write(t, filepath.Join(root, "cloud", "go.mod"), "module "+testCloudModule+"\n\ngo 1.27\n")
	write(t, filepath.Join(root, "cloud", "api", "types.ts"), "export type X = 1\n")
	write(t, filepath.Join(root, "public", "go.mod"), "module example.com/acme/public\n\ngo 1.27\n")
	write(t, filepath.Join(root, "public", "pkg", "ok", "ok.go"), "package ok\n\nimport \"fmt\"\n\nvar _ = fmt.Sprint\n")
	write(t, filepath.Join(root, "public", "ui", "src", "main.ts"), "import { x } from './lib'\nimport vue from 'vue'\n")
	return root
}

func TestCheckCleanFixture(t *testing.T) {
	root := fixtureRepo(t)
	v, err := Check(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(v) != 0 {
		t.Fatalf("clean fixture reported violations: %v", v)
	}
	if got, err := FindRepoRoot(filepath.Join(root, "public", "pkg", "ok")); err != nil || got != root {
		t.Fatalf("FindRepoRoot = %q, %v; want %q", got, err, root)
	}
}

func TestMonorepoRoot(t *testing.T) {
	for _, marker := range []string{"go.work", "docs/x.md", "cloud/go.mod"} {
		root := t.TempDir()
		write(t, filepath.Join(root, "public", "go.mod"), "module example.com/acme/public\n")
		dir := filepath.Join(root, "public", "pkg", "ok")
		write(t, filepath.Join(dir, "ok.go"), "package ok\n")
		if got, err := MonorepoRoot(dir); err != nil || got != "" {
			t.Errorf("nothing next to public/: %q, %v; want none", got, err)
		}
		write(t, filepath.Join(root, filepath.FromSlash(marker)), "x\n")
		if got, err := MonorepoRoot(dir); err != nil || got != root {
			t.Errorf("with %s: %q, %v; want %q", marker, got, err, root)
		}
	}
	// An exported repository that happens to have a docs directory next to it.
	root := t.TempDir()
	write(t, filepath.Join(root, "zeroaggro", "go.mod"), "module example.com/acme/public\n")
	write(t, filepath.Join(root, "docs", "x.md"), "x\n")
	if got, err := MonorepoRoot(filepath.Join(root, "zeroaggro")); err != nil || got != "" {
		t.Errorf("exported repository: %q, %v; want none", got, err)
	}
}

// The exported public repository: the module at the root, no go.work, no
// cloud/. The default cloud module and paths that lead out to a sibling cloud/
// stay forbidden.
func TestCheckPublicStandalone(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "export")
	write(t, filepath.Join(dir, "go.mod"), "module example.com/acme/public\n\ngo 1.27\n")
	write(t, filepath.Join(dir, "pkg", "ok", "ok.go"), "package ok\n")
	if got, err := FindModuleRoot(filepath.Join(dir, "pkg", "ok")); err != nil || got != dir {
		t.Fatalf("FindModuleRoot = %q, %v; want %q", got, err, dir)
	}
	if v, err := CheckPublic(dir); err != nil || len(v) != 0 {
		t.Fatalf("clean export: %v, %v", v, err)
	}
	write(t, filepath.Join(dir, "pkg", "bad", "bad.go"), "package bad\n\nimport _ \""+DefaultCloudModule+"/internal/db\"\n")
	write(t, filepath.Join(dir, "ui", "src", "a.ts"), "import '../../../cloud/api'\n")
	v, err := CheckPublic(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(v) != 2 {
		t.Fatalf("got %v, want the Go and the TypeScript import", v)
	}
}

func TestCheckCatchesViolations(t *testing.T) {
	tests := []struct {
		name  string
		file  string
		body  string
		match string
	}{
		{"go import of module root", "public/pkg/bad/bad.go",
			"package bad\n\nimport _ \"" + testCloudModule + "\"\n", "imports " + testCloudModule},
		{"go import of sub-package", "public/cmd/x/main.go",
			"package main\n\nimport (\n\t\"fmt\"\n\tc \"" + testCloudModule + "/internal/db\"\n)\n\nfunc main() { fmt.Println(c.X) }\n", "/internal/db"},
		{"ts relative import into cloud", "public/ui/src/a.ts",
			"import { T } from '../../../cloud/api/types'\n", "../../../cloud/api/types"},
		{"vue dynamic import", "public/ui/src/V.vue",
			"<script setup lang=\"ts\">\nconst m = await import(\"../../../cloud/api\")\n</script>\n", "../../../cloud/api"},
		{"js require", "public/ui/tools/b.js",
			"const t = require('../../../cloud/api/types')\n", "require"},
		{"mjs bare import", "public/ui/c.mjs",
			"import '../../cloud/side-effect.mjs'\n", "../../cloud/side-effect.mjs"},
		{"go.mod require", "public/go.mod",
			"module example.com/acme/public\n\ngo 1.27\n\nrequire " + testCloudModule + " v0.0.0\n", "require " + testCloudModule},
		{"go.mod replace block", "public/go.mod",
			"module example.com/acme/public\n\ngo 1.27\n\nreplace (\n\t" + testCloudModule + " => ../cloud\n)\n", "replace " + testCloudModule},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := fixtureRepo(t)
			write(t, filepath.Join(root, filepath.FromSlash(tt.file)), tt.body)
			v, err := Check(root)
			if err != nil {
				t.Fatal(err)
			}
			if len(v) != 1 {
				t.Fatalf("got %d violations %v, want 1", len(v), v)
			}
			if tt.match != "require" && !strings.Contains(v[0].Detail, tt.match) {
				t.Errorf("violation %q does not mention %q", v[0], tt.match)
			}
		})
	}
}

func TestCheckIgnoresSkippedAndSimilarPaths(t *testing.T) {
	root := fixtureRepo(t)
	// Excluded directories.
	write(t, filepath.Join(root, "public", "ui", "node_modules", "x", "i.js"), "require('../../../../cloud/api')\n")
	write(t, filepath.Join(root, "public", "ui", "dist", "a.js"), "import '../../../cloud/api'\n")
	write(t, filepath.Join(root, "public", "pkg", "testdata", "x.go"), "package x\n\nimport _ \""+testCloudModule+"\"\n")
	// Look-alikes that are not cloud/.
	write(t, filepath.Join(root, "public", "pkg", "near", "near.go"), "package near\n\nimport _ \""+testCloudModule+"x/y\"\n")
	write(t, filepath.Join(root, "public", "ui", "src", "n.ts"), "import a from '../../../cloudy/a'\nimport b from 'cloud/pkg'\n")
	v, err := Check(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(v) != 0 {
		t.Fatalf("unexpected violations: %v", v)
	}
}

func TestCloudModulePathFallback(t *testing.T) {
	if got := CloudModulePath(filepath.Join(t.TempDir(), "missing.mod")); got != DefaultCloudModule {
		t.Fatalf("fallback = %q, want %q", got, DefaultCloudModule)
	}
}
