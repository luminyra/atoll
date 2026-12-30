// Package contract checks sdk/contract/openapi.json against the handlers and types of
// the service. The clients are generated from it, and Go code does not use it.
//
// Every service with such a contract has the same copy of this file. Edit
// sdk/ in github.com/luminyra/.github and copy it over: CI compares them.
package contract

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

type schema struct {
	Ref        string            `json:"$ref"`
	Type       any               `json:"type"`
	Properties map[string]schema `json:"properties"`
	Items      *schema           `json:"items"`
	Values     json.RawMessage   `json:"additionalProperties"`
	Required   []string          `json:"required"`
	Go         string            `json:"x-go"`
	Omitted    []string          `json:"x-omitted"`
	Of         *schema           `json:"x-of"`
}

type content map[string]struct {
	Schema schema `json:"schema"`
}

type operation struct {
	Parameters []struct {
		Name   string `json:"name"`
		In     string `json:"in"`
		Schema schema `json:"schema"`
	} `json:"parameters"`
	RequestBody struct {
		Content content `json:"content"`
	} `json:"requestBody"`
	Responses map[string]struct {
		Content content `json:"content"`
	} `json:"responses"`
}

type contract struct {
	Handlers   []string                        `json:"x-handlers"`
	Paths      map[string]map[string]operation `json:"paths"`
	Components struct {
		Schemas map[string]schema `json:"schemas"`
	} `json:"components"`
}

func TestContract(t *testing.T) {
	data, err := os.ReadFile("openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var c contract
	if err := json.Unmarshal(data, &c); err != nil {
		t.Fatal(err)
	}
	source := &sources{t: t, packages: map[string]*goPackage{}}
	handlers := map[string]bool{}
	for _, dir := range c.Handlers {
		maps.Copy(handlers, source.dir(filepath.Join("..", "..", dir)).words)
	}
	// Types without a Go type of their own are checked by their field names.
	named := func(in schema, where string) {
		words := handlers
		if in.Go != "" {
			words = source.load(in.Go[:strings.LastIndex(in.Go, ".")]).words
		}
		for field := range in.Properties {
			if !words[field] {
				t.Errorf("%s: the service does not know %q", where, field)
			}
		}
	}
	answers, seen := map[string]bool{}, map[string]bool{}
	var visit func(in schema, where string, answer bool)
	visit = func(in schema, where string, answer bool) {
		if in.Ref != "" {
			if in.Of != nil {
				visit(*in.Of, where, answer)
			}
			where = filepath.Base(in.Ref)
			if seen[where] && (!answer || answers[where]) {
				return
			}
			seen[where] = true
			answers[where] = answers[where] || answer
			in = c.Components.Schemas[where]
		}
		if spec := source.find(in.Go); spec != nil {
			source.compare(in, spec, where, answer)
		} else {
			named(in, where)
		}
		for _, field := range in.Properties {
			visit(field, where, answer)
		}
		if in.Items != nil {
			visit(*in.Items, where, answer)
		}
		var values schema
		if len(in.Values) > 0 && in.Values[0] == '{' {
			if err := json.Unmarshal(in.Values, &values); err != nil {
				t.Fatal(err)
			}
			visit(values, where, answer)
		}
	}
	for path, methods := range c.Paths {
		for method, op := range methods {
			route := strings.ToUpper(method) + " " + path
			if !handlers[route] {
				t.Errorf("no handler for %s", route)
			}
			for _, p := range op.Parameters {
				switch {
				case p.Schema.Ref != "":
					visit(p.Schema, route, false)
				case p.In != "path" && !handlers[p.Name]:
					t.Errorf("%s: the service does not read %q", route, p.Name)
				}
			}
			for _, body := range op.RequestBody.Content {
				visit(body.Schema, route, false)
			}
			for _, response := range op.Responses {
				for _, body := range response.Content {
					visit(body.Schema, route, true)
				}
			}
		}
	}
	for name := range c.Components.Schemas {
		if !seen[name] {
			t.Errorf("schema %s is not used", name)
		}
	}
}

// goPackage is a parsed package with its struct types and string literals.
type goPackage struct {
	types map[string]*typeSpec
	words map[string]bool
	// marshals are the types that choose their JSON themselves.
	marshals map[string]bool
}

type typeSpec struct {
	*ast.TypeSpec
	imports map[string]string
	pkg     string
}

type sources struct {
	t        *testing.T
	packages map[string]*goPackage
}

func (s *sources) load(path string) *goPackage {
	if p := s.packages[path]; p != nil {
		return p
	}
	dir, err := exec.CommandContext(s.t.Context(), "go", "list", "-f", "{{.Dir}}", path).Output()
	if err != nil {
		s.t.Fatalf("find package %s: %v", path, err)
	}
	p := s.dir(strings.TrimSpace(string(dir)))
	s.packages[path] = p
	for _, spec := range p.types {
		spec.pkg = path
	}
	return p
}

func (s *sources) dir(dir string) *goPackage {
	p := &goPackage{types: map[string]*typeSpec{}, words: map[string]bool{}, marshals: map[string]bool{}}
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil || len(files) == 0 {
		s.t.Fatalf("no Go files in %s", dir)
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			s.t.Fatal(err)
		}
		imports := map[string]string{}
		for _, i := range file.Imports {
			path, _ := strconv.Unquote(i.Path.Value)
			alias := filepath.Base(path)
			if i.Name != nil {
				alias = i.Name.Name
			}
			imports[alias] = path
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.TypeSpec:
				p.types[n.Name.Name] = &typeSpec{TypeSpec: n, imports: imports}
			case *ast.FuncDecl:
				if n.Recv != nil && strings.HasPrefix(n.Name.Name, "Marshal") {
					receiver := n.Recv.List[0].Type
					if star, ok := receiver.(*ast.StarExpr); ok {
						receiver = star.X
					}
					if id, ok := receiver.(*ast.Ident); ok {
						p.marshals[id.Name] = true
					}
				}
			case *ast.Field:
				if n.Tag != nil {
					if tag, err := strconv.Unquote(n.Tag.Value); err == nil {
						name, _, _ := strings.Cut(reflect.StructTag(tag).Get("json"), ",")
						p.words[name] = true
					}
				}
			case *ast.BasicLit:
				if n.Kind == token.STRING {
					if text, err := strconv.Unquote(n.Value); err == nil {
						p.words[text] = true
					}
				}
			}
			return true
		})
	}
	return p
}

// find returns the type of "path/of/package.Name", or nil for a function.
func (s *sources) find(name string) *typeSpec {
	i := strings.LastIndex(name, ".")
	if i < 0 {
		return nil
	}
	p := s.load(name[:i])
	return p.types[name[i+1:]]
}

type goField struct {
	kind    string
	omitted bool
}

// compare reports fields that only one side has, and what a required field needs.
func (s *sources) compare(want schema, spec *typeSpec, where string, answer bool) {
	fields := map[string]goField{}
	s.fields(spec, fields)
	for name, property := range want.Properties {
		field, ok := fields[name]
		if !ok {
			s.t.Errorf("%s.%s is not in %s.%s", where, name, spec.pkg, spec.Name)
			continue
		}
		if kind := property.kind(); kind != "" && field.kind != "" && kind != field.kind {
			s.t.Errorf("%s.%s is a %s, and in Go a %s", where, name, kind, field.kind)
		}
		if answer && field.omitted && slices.Contains(want.Required, name) {
			s.t.Errorf("%s.%s is required, but the service may leave it out", where, name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		if _, ok := want.Properties[name]; !ok && answer && !slices.Contains(want.Omitted, name) {
			s.t.Errorf("%s lacks %s, which the service sends. Add it, or list it in x-omitted", where, name)
		}
	}
}

func (s schema) kind() string {
	if s.Ref != "" {
		return ""
	}
	switch kind := s.Type.(type) {
	case string:
		return kind
	case []any:
		return kind[0].(string)
	}
	return ""
}

func (s *sources) fields(spec *typeSpec, out map[string]goField) {
	switch t := spec.Type.(type) {
	case *ast.StructType:
		for _, f := range t.Fields.List {
			var tag string
			if f.Tag != nil {
				tag, _ = strconv.Unquote(f.Tag.Value)
			}
			name, options, _ := strings.Cut(reflect.StructTag(tag).Get("json"), ",")
			if len(f.Names) == 0 && name == "" {
				if embedded := s.resolve(f.Type, spec); embedded != nil {
					s.fields(embedded, out)
				}
				continue
			}
			for _, id := range f.Names {
				if !id.IsExported() || name == "-" {
					continue
				}
				key := name
				if key == "" {
					key = id.Name
				}
				out[key] = goField{s.kind(f.Type, spec), strings.Contains(options, "omitempty") || strings.Contains(options, "omitzero")}
			}
		}
	default:
		if target := s.resolve(t, spec); target != nil {
			s.fields(target, out)
		}
	}
}

// resolve follows a named type within its package or into an imported one.
func (s *sources) resolve(expr ast.Expr, from *typeSpec) *typeSpec {
	switch t := expr.(type) {
	case *ast.StarExpr:
		return s.resolve(t.X, from)
	case *ast.IndexExpr:
		return s.resolve(t.X, from)
	case *ast.Ident:
		if token.IsExported(t.Name) || !basic[t.Name] {
			return s.load(from.pkg).types[t.Name]
		}
	case *ast.SelectorExpr:
		if id, ok := t.X.(*ast.Ident); ok && strings.Contains(from.imports[id.Name], ".") {
			return s.load(from.imports[id.Name]).types[t.Sel.Name]
		}
	}
	return nil
}

var basic = map[string]bool{
	"string": true, "bool": true, "int": true, "int32": true, "int64": true, "uint32": true, "uint64": true,
	"float32": true, "float64": true, "byte": true, "any": true, "error": true,
}

// kind is the JSON type of a Go type, or empty if its source does not tell.
func (s *sources) kind(expr ast.Expr, from *typeSpec) string {
	switch t := expr.(type) {
	case *ast.StarExpr:
		return s.kind(t.X, from)
	case *ast.MapType:
		return "object"
	case *ast.ArrayType:
		if id, ok := t.Elt.(*ast.Ident); ok && id.Name == "byte" {
			return "string"
		}
		return "array"
	case *ast.Ident:
		switch t.Name {
		case "string":
			return "string"
		case "bool":
			return "boolean"
		case "int", "int32", "int64", "uint32", "uint64":
			return "integer"
		case "float32", "float64":
			return "number"
		}
	case *ast.SelectorExpr:
		if id, ok := t.X.(*ast.Ident); ok && id.Name == "time" && t.Sel.Name == "Time" {
			return "string"
		}
	}
	if target := s.resolve(expr, from); target != nil && !s.load(target.pkg).marshals[target.Name.Name] {
		if id, ok := target.Type.(*ast.Ident); ok {
			return s.kind(id, target)
		}
	}
	return ""
}
