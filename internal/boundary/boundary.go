// Package boundary enforces the monorepo rule that nothing under public/
// depends on cloud/. Its test runs as part of `go test ./...` in public/ and
// is part of the merge gate.
package boundary

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// DefaultCloudModule is the cloud module path, used when cloud/go.mod cannot
// be read.
const DefaultCloudModule = "git.finalfactory.de/finalfactory/zeroaggro/cloud"

// Violation is one forbidden dependency on cloud/.
type Violation struct {
	File   string // path of the offending file
	Detail string // what it imports or requires
}

func (v Violation) String() string { return v.File + ": " + v.Detail }

// FindRepoRoot walks up from dir to the directory that contains go.work.
func FindRepoRoot(dir string) (string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.work")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("boundary: go.work not found above " + dir)
		}
		dir = parent
	}
}

// FindModuleRoot walks up from dir to the nearest directory with a go.mod: for
// this package public/ in the monorepo, or the root of the exported public
// repository.
func FindModuleRoot(dir string) (string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("boundary: go.mod not found above " + dir)
		}
		dir = parent
	}
}

// MonorepoRoot returns the monorepo's root when dir is in its public/ module,
// and "" when dir is in the exported public repository. Any one of go.work,
// docs/ and cloud/ next to public/ makes it the monorepo, so a missing file
// there still fails the tests that need it.
func MonorepoRoot(dir string) (string, error) {
	module, err := FindModuleRoot(dir)
	if err != nil {
		return "", err
	}
	root := filepath.Dir(module)
	if filepath.Base(module) != "public" {
		return "", nil
	}
	for _, name := range []string{"go.work", "docs", "cloud"} {
		if _, err := os.Stat(filepath.Join(root, name)); err == nil {
			return root, nil
		}
	}
	return "", nil
}

// CloudModulePath reads the module path from goModPath, falling back to
// DefaultCloudModule if the file is missing or has no module line.
func CloudModulePath(goModPath string) string {
	if p := modulePath(goModPath); p != "" {
		return p
	}
	return DefaultCloudModule
}

func modulePath(goModPath string) string {
	data, err := os.ReadFile(goModPath)
	if err != nil {
		return ""
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) >= 2 && f[0] == "module" {
			return strings.Trim(f[1], `"`)
		}
	}
	return ""
}

// skipDir reports whether a directory is excluded from scanning.
func skipDir(name string) bool {
	return name == "testdata" || name == "node_modules" || name == "dist" ||
		(strings.HasPrefix(name, ".") && name != ".")
}

// CheckGoImports reports every .go file under publicDir importing cloudModule
// or one of its packages.
func CheckGoImports(publicDir, cloudModule string) ([]Violation, error) {
	var out []Violation
	fset := token.NewFileSet()
	err := filepath.WalkDir(publicDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != publicDir && skipDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return fmt.Errorf("boundary: parse %s: %w", path, err)
		}
		for _, imp := range f.Imports {
			p, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}
			if p == cloudModule || strings.HasPrefix(p, cloudModule+"/") {
				out = append(out, Violation{File: path, Detail: "imports " + p})
			}
		}
		return nil
	})
	return out, err
}

// CheckGoMod reports require or replace directives of cloudModule in the
// go.mod at goModPath.
func CheckGoMod(goModPath, cloudModule string) ([]Violation, error) {
	data, err := os.ReadFile(goModPath)
	if err != nil {
		return nil, err
	}
	var out []Violation
	block := ""
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := sc.Text()
		if i := strings.Index(line, "//"); i >= 0 {
			line = line[:i]
		}
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if block != "" {
			if f[0] == ")" {
				block = ""
				continue
			}
			if f[0] == cloudModule {
				out = append(out, Violation{File: goModPath, Detail: block + " " + cloudModule})
			}
			continue
		}
		if f[0] != "require" && f[0] != "replace" {
			continue
		}
		if len(f) >= 2 && f[1] == "(" {
			block = f[0]
			continue
		}
		if len(f) >= 2 && f[1] == cloudModule {
			out = append(out, Violation{File: goModPath, Detail: f[0] + " " + cloudModule})
		}
	}
	return out, sc.Err()
}

// jsSpecifier matches module specifiers in import/export ... from "x",
// bare import "x", dynamic import("x") and require("x").
var jsSpecifier = regexp.MustCompile(`(?:\bfrom\s*|\bimport\s*\(?\s*|\brequire\s*\(\s*)["'\x60]([^"'\x60\n]+)["'\x60]`)

var jsExts = map[string]bool{".ts": true, ".tsx": true, ".js": true, ".mjs": true, ".vue": true}

// CheckJSImports reports every .ts/.tsx/.js/.mjs/.vue file under publicDir
// whose relative import specifier resolves inside cloudDir. Bare package
// specifiers are not paths and are ignored.
func CheckJSImports(publicDir, cloudDir string) ([]Violation, error) {
	cloudAbs, err := filepath.Abs(cloudDir)
	if err != nil {
		return nil, err
	}
	var out []Violation
	err = filepath.WalkDir(publicDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != publicDir && skipDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !jsExts[filepath.Ext(path)] {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, m := range jsSpecifier.FindAllSubmatch(data, -1) {
			spec := string(m[1])
			if !strings.HasPrefix(spec, "./") && !strings.HasPrefix(spec, "../") {
				continue
			}
			target, err := filepath.Abs(filepath.Join(filepath.Dir(path), filepath.FromSlash(spec)))
			if err != nil {
				continue
			}
			if within(cloudAbs, target) {
				out = append(out, Violation{File: path, Detail: "imports " + spec})
			}
		}
		return nil
	})
	return out, err
}

// within reports whether path is dir or below it.
func within(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// Check runs all checks for the repository at root (containing public/ and
// cloud/).
func Check(root string) ([]Violation, error) {
	return CheckPublic(filepath.Join(root, "public"))
}

// CheckPublic runs all checks for the public module at publicDir. cloud/ is
// its sibling directory and may be missing, as in the exported public
// repository; then DefaultCloudModule names the forbidden module.
func CheckPublic(publicDir string) ([]Violation, error) {
	cloudDir := filepath.Join(filepath.Dir(publicDir), "cloud")
	mod := CloudModulePath(filepath.Join(cloudDir, "go.mod"))

	var all []Violation
	v, err := CheckGoImports(publicDir, mod)
	if err != nil {
		return nil, err
	}
	all = append(all, v...)
	v, err = CheckGoMod(filepath.Join(publicDir, "go.mod"), mod)
	if err != nil {
		return nil, err
	}
	all = append(all, v...)
	v, err = CheckJSImports(publicDir, cloudDir)
	if err != nil {
		return nil, err
	}
	return append(all, v...), nil
}
