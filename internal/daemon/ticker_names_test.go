package daemon

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// tickerPatrolNames returns the sorted, de-duplicated names passed to
// patrolTicker in the non-test .go files of dir. A first argument is a string
// literal or a package-level string constant of dir; any other is skipped.
func tickerPatrolNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir %s: %v", dir, err)
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, e.Name()), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", e.Name(), err)
		}
		files = append(files, f)
	}
	unquote := func(lit *ast.BasicLit) string {
		v, err := strconv.Unquote(lit.Value)
		if err != nil {
			t.Fatalf("unquote %s: %v", lit.Value, err)
		}
		return v
	}
	// Constants are read from every file before any call is resolved, since a
	// constant may be declared in a different file from the call that names it.
	consts := map[string]string{}
	for _, f := range files {
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			for _, spec := range gd.Specs {
				vs := spec.(*ast.ValueSpec)
				for i := range min(len(vs.Names), len(vs.Values)) {
					if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						consts[vs.Names[i].Name] = unquote(lit)
					}
				}
			}
		}
	}
	seen := map[string]bool{}
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			sel, isSel := call.Fun.(*ast.SelectorExpr)
			if !isSel || sel.Sel.Name != "patrolTicker" {
				return true
			}
			switch arg := call.Args[0].(type) {
			case *ast.BasicLit:
				if arg.Kind == token.STRING {
					seen[unquote(arg)] = true
				}
			case *ast.Ident:
				if v, ok := consts[arg.Name]; ok {
					seen[v] = true
				}
			}
			return true
		})
	}
	return slices.Sorted(maps.Keys(seen))
}

// TestTickerPatrolNamesParse covers a probe dir, where a test-file call is
// skipped; a probe dir whose constant calls resolve across files and const
// blocks; and the daemon package, which names image_pins, patrol_scan and the
// five patrols whose ticker takes a constant.
func TestTickerPatrolNamesParse(t *testing.T) {
	t.Parallel()
	t.Run("probe dir skips test files", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		write := func(file, fn, name string) {
			src := fmt.Sprintf("package daemon\n\nimport \"time\"\n\nfunc (d *Daemon) %s(tick time.Duration) {\n\td.patrolTicker(%q, tick)\n}\n", fn, name)
			if err := os.WriteFile(filepath.Join(dir, file), []byte(src), 0o600); err != nil {
				t.Fatalf("write %s: %v", file, err)
			}
		}
		write("probe.go", "probe", "probe_patrol")
		write("probe_test.go", "probeTest", "test_only")
		if got, want := tickerPatrolNames(t, dir), []string{"probe_patrol"}; !slices.Equal(got, want) {
			t.Fatalf("names = %q, want %q", got, want)
		}
	})
	t.Run("probe dir resolves constants", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		files := map[string]string{
			"probe.go":      "package daemon\n\nconst probePatrol = \"probe_const\"\n\nfunc probe(d *Daemon) { d.patrolTicker(probePatrol, 0) }\n",
			"other.go":      "package daemon\n\nconst (\n\totherPatrol = \"other_const\"\n)\n\nfunc other(d *Daemon) { d.patrolTicker(otherPatrol, 0) }\n",
			"probe_test.go": "package daemon\n\nconst testPatrol = \"test_only\"\n\nfunc probeTest(d *Daemon) { d.patrolTicker(testPatrol, 0) }\n",
		}
		for file, src := range files {
			if err := os.WriteFile(filepath.Join(dir, file), []byte(src), 0o600); err != nil {
				t.Fatalf("write %s: %v", file, err)
			}
		}
		if got, want := tickerPatrolNames(t, dir), []string{"other_const", "probe_const"}; !slices.Equal(got, want) {
			t.Fatalf("names = %q, want %q", got, want)
		}
	})
	t.Run("probe dir skips values that are not string constants", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		src := "package daemon\n\nvar varPatrol = \"var_name\"\n\nconst countPatrol = 3\n\nfunc param(d *Daemon, name string) { d.patrolTicker(name, 0) }\n\nfunc variable(d *Daemon) { d.patrolTicker(varPatrol, 0) }\n\nfunc count(d *Daemon) { d.patrolTicker(countPatrol, 0); d.patrolTicker(42, 0) }\n"
		if err := os.WriteFile(filepath.Join(dir, "param.go"), []byte(src), 0o600); err != nil {
			t.Fatalf("write param.go: %v", err)
		}
		if got := tickerPatrolNames(t, dir); len(got) != 0 {
			t.Fatalf("names = %q, want none", got)
		}
	})
	t.Run("daemon package names its patrols", func(t *testing.T) {
		t.Parallel()
		names := tickerPatrolNames(t, ".")
		for _, want := range []string{"image_pins", "patrol_scan", "outbox_poll", "people_eater", "om_lessons", "deepseek_balance", "image_pin_layers"} {
			if !slices.Contains(names, want) {
				t.Errorf("got %d names %q, want %s among them", len(names), names, want)
			}
		}
		if slices.Contains(names, "rework_numbers") || len(names) < 25 {
			t.Fatalf("got %d names %q, want at least 25 without rework_numbers", len(names), names)
		}
	})
}
