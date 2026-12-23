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

// tickerPatrolNames returns the sorted, de-duplicated literal names passed to
// patrolTicker in the non-test .go files of dir; computed names are skipped.
func tickerPatrolNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir %s: %v", dir, err)
	}
	fset, seen := token.NewFileSet(), map[string]bool{}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, e.Name()), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", e.Name(), err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			sel, isSel := call.Fun.(*ast.SelectorExpr)
			lit, isLit := call.Args[0].(*ast.BasicLit)
			if !isSel || sel.Sel.Name != "patrolTicker" || !isLit || lit.Kind != token.STRING {
				return true
			}
			v, err := strconv.Unquote(lit.Value)
			if err != nil {
				t.Fatalf("unquote %s: %v", lit.Value, err)
			}
			seen[v] = true
			return true
		})
	}
	return slices.Sorted(maps.Keys(seen))
}

// TestTickerPatrolNamesParse covers a probe dir, where a test-file call is
// skipped, and the daemon package, which names image_pins and patrol_scan.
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
	t.Run("daemon package names its patrols", func(t *testing.T) {
		t.Parallel()
		names := tickerPatrolNames(t, ".")
		if !slices.Contains(names, "image_pins") || !slices.Contains(names, "patrol_scan") || len(names) < 20 {
			t.Fatalf("got %d names %q, want image_pins and patrol_scan among at least 20", len(names), names)
		}
	})
}
