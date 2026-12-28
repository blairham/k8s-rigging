// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package rigging_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const module = "github.com/blairham/k8s-rigging"

// importGraph is every package of the module and the in-module packages it
// may import. A package missing from this table fails the test, so each new
// package states its place in the graph when it lands. A package imports
// only packages that sit below it.
func importGraph() map[string][]string {
	return map[string][]string{
		".": {
			"identity",
			"capability",
			"stack",
			"portstore",
			"secret",
			"render",
			"apply",
			"cluster",
			"inspect",
			"image",
		},
		"identity":          {},
		"image":             {"capability"},
		"capability":        {},
		"stack":             {"identity", "capability"},
		"secret":            {"identity", "stack"},
		"render":            {"identity", "capability", "stack", "secret"},
		"portstore":         {},
		"apply":             {"identity", "render"},
		"internal/kubetest": {},
		"cluster":           {"capability"},
		"inspect":           {"identity", "apply"},
		"command":           {".", "cluster", "identity", "inspect", "render"},
		"cmd/k8s-rigging":   {"command"},
		// The engine's plugin binary, its own module: a main, like cmd/.
		"plugins/k8s-rigging": {".", "capability", "identity", "image"},
	}
}

// stdlibOnly are the leaves: they import nothing outside the standard
// library, so any tool can take them without the rest.
func stdlibOnly() []string { return []string{"identity", "capability", "portstore"} }

// processDirs may touch the process: the environment, standard streams,
// exit, signals, the working and home directories. plugins/ holds plugin
// binaries, mains like those under cmd/.
func processDirs() []string { return []string{"command", "cmd", "plugins"} }

// forbiddenPackages are imports only processDirs may use.
func forbiddenPackages() []string { return []string{"flag", "log", "os/signal"} }

// forbiddenCalls are package members only processDirs may use, keyed by
// import path.
func forbiddenCalls() map[string][]string {
	return map[string][]string{
		"os": {
			"Args", "Chdir", "Clearenv", "Environ", "Executable", "Exit", "ExpandEnv", "Getenv",
			"Getwd", "Hostname", "LookupEnv", "Setenv", "Stderr", "Stdin", "Stdout", "TempDir",
			"Unsetenv", "UserCacheDir", "UserConfigDir", "UserHomeDir",
		},
		"fmt": {"Print", "Printf", "Println", "Scan", "Scanf", "Scanln"},
	}
}

// pkgSource is one package's non-test files, parsed.
type pkgSource struct {
	fset  *token.FileSet
	dir   string // relative to the module root, "." for the root
	files []*ast.File
}

func parseDir(root, dir string) (*pkgSource, error) {
	p := &pkgSource{fset: token.NewFileSet(), dir: dir}
	entries, err := os.ReadDir(filepath.Join(root, dir))
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(p.fset, filepath.Join(root, dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		p.files = append(p.files, f)
	}
	return p, nil
}

// packages parses every package directory of the module, skipping testdata
// and hidden directories.
func packages(root string) ([]*pkgSource, error) {
	var out []*pkgSource
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		name := d.Name()
		if p != root && (name == "testdata" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
			return filepath.SkipDir
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		src, err := parseDir(root, filepath.ToSlash(rel))
		if err != nil {
			return err
		}
		if len(src.files) > 0 {
			out = append(out, src)
		}
		return nil
	})
	return out, err
}

// violations returns every architecture rule src breaks, as
// "file:line: message".
func violations(src *pkgSource, graph map[string][]string) []string {
	var out []string
	report := func(pos token.Pos, format string, args ...any) {
		p := src.fset.Position(pos)
		out = append(out, fmt.Sprintf("%s:%d: %s", filepath.Base(p.Filename), p.Line, fmt.Sprintf(format, args...)))
	}
	allowed, known := graph[src.dir]
	if !known {
		out = append(out, fmt.Sprintf("package %q is not in importGraph: add it with the packages it may import", src.dir))
	}
	process := slices.ContainsFunc(processDirs(), func(d string) bool {
		return src.dir == d || strings.HasPrefix(src.dir, d+"/")
	})
	leaf := slices.Contains(stdlibOnly(), src.dir)
	for _, f := range src.files {
		names := map[string]string{} // local name -> import path
		for _, imp := range f.Imports {
			ip, _ := strconv.Unquote(imp.Path.Value)
			local := path.Base(ip)
			if imp.Name != nil {
				local = imp.Name.Name
			}
			names[local] = ip
			switch {
			case strings.HasPrefix(ip, module+"/") || ip == module:
				dep := strings.TrimPrefix(strings.TrimPrefix(ip, module), "/")
				if dep == "" {
					dep = "."
				}
				if known && !slices.Contains(allowed, dep) {
					report(imp.Pos(), "%s may not import %s", src.dir, dep)
				}
			case leaf && strings.Contains(strings.Split(ip, "/")[0], "."):
				report(imp.Pos(), "%s imports only the standard library, not %s", src.dir, ip)
			}
			if !process && slices.Contains(forbiddenPackages(), ip) {
				report(imp.Pos(), "only command/ and cmd/ may import %s", ip)
			}
		}
		for _, decl := range f.Decls {
			// A main package may hold the version the release build stamps
			// with -ldflags -X, which needs a var.
			if g, ok := decl.(*ast.GenDecl); ok && g.Tok == token.VAR && !strings.HasPrefix(src.dir, "cmd/") {
				for _, spec := range g.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for _, n := range vs.Names {
						if n.Name != "_" {
							report(n.Pos(), "package-level var %s: the library keeps no mutable state", n.Name)
						}
					}
				}
			}
		}
		if process {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			x, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			if banned := forbiddenCalls()[names[x.Name]]; slices.Contains(banned, sel.Sel.Name) {
				report(sel.Pos(), "only command/ and cmd/ may use %s.%s", names[x.Name], sel.Sel.Name)
			}
			return true
		})
	}
	return out
}

// TestArchitecture enforces the import graph, the standard-library-only
// leaves, that only command/ and cmd/ touch the process, and that no
// package keeps mutable state.
func TestArchitecture(t *testing.T) {
	pkgs, err := packages(".")
	if err != nil {
		t.Fatal(err)
	}
	graph := importGraph()
	seen := map[string]bool{}
	for _, p := range pkgs {
		seen[p.dir] = true
		for _, v := range violations(p, graph) {
			t.Errorf("%s: %s", p.dir, v)
		}
	}
	for dir := range graph {
		if !seen[dir] {
			t.Errorf("importGraph lists %q, which has no Go files", dir)
		}
	}
	if len(pkgs) < len(graph) {
		t.Fatalf("parsed %d packages, fewer than the %d in the graph", len(pkgs), len(graph))
	}
}

// TestArchitectureCanFail runs the same checks over a fixture that breaks
// every rule once, so a check that stopped matching would show here rather
// than pass silently above.
func TestArchitectureCanFail(t *testing.T) {
	src, err := parseDir("testdata/arch", "identity")
	if err != nil {
		t.Fatal(err)
	}
	got := violations(src, importGraph())
	want := []string{
		"bad.go:8: only command/ and cmd/ may import flag",
		"bad.go:12: identity imports only the standard library, not example.dev/thing",
		"bad.go:13: identity may not import stack",
		"bad.go:16: package-level var cache: the library keeps no mutable state",
		"bad.go:21: only command/ and cmd/ may use os.Getenv",
		"bad.go:22: only command/ and cmd/ may use fmt.Println",
		"bad.go:23: only command/ and cmd/ may use os.Exit",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	unknown, err := parseDir("testdata/arch", "identity")
	if err != nil {
		t.Fatal(err)
	}
	unknown.dir = "newpkg"
	if v := violations(unknown, importGraph()); len(v) == 0 || !strings.Contains(v[0], "not in importGraph") {
		t.Errorf("an undeclared package was not reported: %q", v)
	}
}
