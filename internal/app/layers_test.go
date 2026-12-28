package app

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const module = "github.com/luminyra/atoll/"

// TestLayers enforces Luminyra's 4-layer hexagonal DDD + CQS architecture:
//
//   - Dependencies point strictly inward:
//     port -> application -> domain
//     adapter -> application -> domain
//   - internal/port never imports internal/adapter.
//   - internal/application never imports internal/adapter or internal/port,
//     and never imports SQL/HTTP/provider/ward/crew/wake/trans infrastructure
//     packages (only internal/domain, stdlib, writ, and conc).
//   - internal/domain never imports internal/application, internal/port, or
//     internal/adapter, and has zero infrastructure or third-party imports
//     (pure standard library only).
//   - No writ.Query exists anywhere in production code (reads are pure Queries).
func TestLayers(t *testing.T) {
	internal, external, queryUses := scanModule(t, "../..")

	// 1. Internal layer dependency rules (transitive).
	rules := []struct{ from, to string }{
		{"internal/port/", "internal/adapter/"},
		{"internal/application/", "internal/adapter/"},
		{"internal/application/", "internal/port/"},
		{"internal/domain/", "internal/adapter/"},
		{"internal/domain/", "internal/port/"},
		{"internal/domain/", "internal/application/"},
	}
	checked := 0
	for _, pkg := range sortedKeys(internal) {
		for _, r := range rules {
			if !strings.HasPrefix(pkg+"/", r.from) {
				continue
			}
			checked++
			if path, ok := reaches(internal, pkg, r.to); ok {
				t.Errorf("%s depends on %s: %s", pkg, r.to, strings.Join(path, " -> "))
			}
		}
	}
	if checked == 0 {
		t.Fatal("no internal layer package checked; module root not found")
	}

	// 2. Domain purity: zero third-party or infrastructure imports.
	forbiddenDomainStd := []string{"net/http", "database/sql", "database/sql/driver"}
	domainChecked := 0
	for _, pkg := range sortedKeys(external) {
		if !strings.HasPrefix(pkg+"/", "internal/domain/") {
			continue
		}
		domainChecked++
		for _, imp := range external[pkg] {
			if strings.Contains(imp, ".") || slices.Contains(forbiddenDomainStd, imp) {
				t.Errorf("domain package %s imports forbidden package %q", pkg, imp)
			}
		}
	}
	if domainChecked == 0 {
		t.Fatal("no internal/domain package found")
	}

	// 3. Application boundary: only internal/domain, stdlib, writ, conc.
	allowedAppExternal := map[string]bool{
		"github.com/luminyra/writ": true,
		"github.com/luminyra/conc": true,
	}
	forbiddenAppStd := []string{"net/http", "database/sql", "database/sql/driver"}
	appChecked := 0
	for _, pkg := range sortedKeys(external) {
		if !strings.HasPrefix(pkg+"/", "internal/application/") {
			continue
		}
		appChecked++
		for _, imp := range external[pkg] {
			if slices.Contains(forbiddenAppStd, imp) {
				t.Errorf("application package %s imports forbidden stdlib package %q", pkg, imp)
			}
			if strings.Contains(imp, ".") && !allowedAppExternal[imp] {
				t.Errorf("application package %s imports disallowed external package %q", pkg, imp)
			}
		}
	}
	if appChecked == 0 {
		t.Fatal("no internal/application package found")
	}

	// 4. CQS read rule: zero writ.Query / writ.NewQuery in production code.
	for _, use := range queryUses {
		t.Errorf("forbidden writ.Query usage in %s (reads must be pure Queries)", use)
	}
}

func scanModule(t *testing.T, root string) (internal map[string][]string, external map[string][]string, queryUses []string) {
	t.Helper()
	internal = map[string][]string{}
	external = map[string][]string{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if path != root && (strings.HasPrefix(name, ".") || name == "testdata" || name == "sdk" || name == "tools" || name == "integration") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		pkg := filepath.ToSlash(rel)
		if _, ok := internal[pkg]; !ok {
			internal[pkg] = nil
		}
		if _, ok := external[pkg]; !ok {
			external[pkg] = nil
		}
		for _, spec := range f.Imports {
			p, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			if dep, ok := strings.CutPrefix(p, module); ok {
				if !slices.Contains(internal[pkg], dep) {
					internal[pkg] = append(internal[pkg], dep)
				}
			} else if !slices.Contains(external[pkg], p) {
				external[pkg] = append(external[pkg], p)
			}
		}
		// Check AST for writ.Query or writ.NewQuery references.
		for _, decl := range f.Decls {
			if hasWritQuery(decl) {
				relFile, _ := filepath.Rel(root, path)
				queryUses = append(queryUses, filepath.ToSlash(relFile))
				break
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return internal, external, queryUses
}

func hasWritQuery(node ast.Node) bool {
	found := false
	ast.Inspect(node, func(n ast.Node) bool {
		if found {
			return false
		}
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		id, ok := sel.X.(*ast.Ident)
		if ok && id.Name == "writ" && (sel.Sel.Name == "Query" || sel.Sel.Name == "NewQuery") {
			found = true
			return false
		}
		return true
	})
	return found
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func reaches(imports map[string][]string, pkg, prefix string) ([]string, bool) {
	seen := map[string]bool{pkg: true}
	var walk func(p string, path []string) ([]string, bool)
	walk = func(p string, path []string) ([]string, bool) {
		for _, dep := range imports[p] {
			next := append(slices.Clip(path), dep)
			if strings.HasPrefix(dep+"/", prefix) {
				return next, true
			}
			if seen[dep] {
				continue
			}
			seen[dep] = true
			if found, ok := walk(dep, next); ok {
				return found, true
			}
		}
		return nil, false
	}
	return walk(pkg, []string{pkg})
}
