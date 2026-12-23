package daemon

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// persistedDueNames returns the patrol names passed as the second argument of
// evaluatePatrolDue in the non-test files of dir. A name is a string literal or
// a string const of the package; a computed name is not resolved and is absent.
func persistedDueNames(t *testing.T, dir string) map[string]bool {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir %s: %v", dir, err)
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		files = append(files, f)
	}
	unquote := func(e ast.Expr) (string, bool) {
		lit, ok := e.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return "", false
		}
		v, err := strconv.Unquote(lit.Value)
		if err != nil {
			t.Fatalf("unquote %s: %v", lit.Value, err)
		}
		return v, true
	}
	consts := map[string]string{}
	for _, f := range files {
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			for _, spec := range gd.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, id := range vs.Names {
					if i < len(vs.Values) {
						if v, ok := unquote(vs.Values[i]); ok {
							consts[id.Name] = v
						}
					}
				}
			}
		}
	}
	names := map[string]bool{}
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) < 2 {
				return true
			}
			if fn, ok := call.Fun.(*ast.Ident); !ok || fn.Name != "evaluatePatrolDue" {
				return true
			}
			if id, ok := call.Args[1].(*ast.Ident); ok {
				if v, ok := consts[id.Name]; ok {
					names[v] = true
				}
				return true
			}
			if v, ok := unquote(call.Args[1]); ok {
				names[v] = true
			}
			return true
		})
	}
	return names
}

func TestPersistedDueNamesParse(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	files := map[string]string{
		"literal.go":      "package daemon\nfunc f(d *Daemon) { evaluatePatrolDue(d.config.TownRoot, \"literal_patrol\", time.Time{}, now, every) }\n",
		"constant.go":     "package daemon\nconst namedPatrol = \"named_patrol\"\nfunc g(d *Daemon) { evaluatePatrolDue(d.config.TownRoot, namedPatrol, time.Time{}, now, every) }\n",
		"skipped_test.go": "package daemon\nfunc h(d *Daemon) { evaluatePatrolDue(d.config.TownRoot, \"test_only_patrol\", time.Time{}, now, every) }\n",
	}
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	got := persistedDueNames(t, dir)
	for _, want := range []string{"literal_patrol", "named_patrol"} {
		if !got[want] {
			t.Errorf("persistedDueNames(temp dir) missing %q; got %v", want, got)
		}
	}
	if got["test_only_patrol"] {
		t.Errorf("persistedDueNames(temp dir) read a _test.go file; got %v", got)
	}

	pkg := persistedDueNames(t, ".")
	for _, want := range []string{"compactor_dog", "jsonl_git_backup", "wisp_reaper", diskMaintenancePatrol, omLessonsPatrol} {
		if !pkg[want] {
			t.Errorf("persistedDueNames(package) missing %q", want)
		}
	}
}
