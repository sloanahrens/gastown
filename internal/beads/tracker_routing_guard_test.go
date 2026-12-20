package beads

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
)

// trackerRouters are the names a *Beads method body uses to ask whether its
// rig is on the tracker.
var trackerRouters = map[string]bool{
	"trackerStore": true, "idTrackerStore": true, "openRouteStore": true,
	"onTrackerRoute": true, "RigOnTracker": true,
}

// bdRunners are the methods that start a bd subprocess.
var bdRunners = map[string]bool{
	"run": true, "runWithStdin": true, "runWithStdinCtx": true, "runOnce": true,
	"runOnceCtx": true, "runMachine": true, "runText": true, "runPlain": true,
	"runPlainOut": true, "runReadyCLI": true, "runBdWithRetry": true,
	"runBdOnce": true, "runWithRouting": true,
}

// unroutedMethods checks the exported *Beads methods in files (path to source)
// that reach bd without naming a tracker router. A method reaches bd when it is
// a runner or calls one that does. It is routed when its body names a router,
// or when every callee that reaches bd is routed; a runner is routed only by its
// own body. allow holds the reviewed exceptions, keyed by method name. Each
// problem is an unrouted method that is not in allow, or an allow key that is
// not an unrouted method (it names a routed method, a method that does not reach
// bd, or no method at all).
func unroutedMethods(files map[string]string, allow map[string]string) (problems []string, err error) {
	fset := token.NewFileSet()
	callees := map[string]map[string]bool{} // method to receiver selectors used
	routed := map[string]bool{}
	exported := map[string]bool{}
	for _, path := range slices.Sorted(maps.Keys(files)) {
		f, err := parser.ParseFile(fset, path, files[path], 0)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", path, err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || fn.Recv == nil || types.ExprString(fn.Recv.List[0].Type) != "*Beads" {
				continue
			}
			name, recv := fn.Name.Name, ""
			if names := fn.Recv.List[0].Names; len(names) > 0 {
				recv = names[0].Name
			}
			callees[name], exported[name] = map[string]bool{}, ast.IsExported(name)
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.Ident:
					routed[name] = routed[name] || trackerRouters[x.Name]
				case *ast.SelectorExpr:
					if id, ok := x.X.(*ast.Ident); ok && id.Name == recv {
						callees[name][x.Sel.Name] = true
					}
				}
				return true
			})
		}
	}

	reaches := map[string]bool{}
	for name := range callees {
		reaches[name] = bdRunners[name]
	}
	for changed := true; changed; {
		changed = false
		for name, cs := range callees {
			if reaches[name] {
				continue
			}
			for callee := range cs {
				if bdRunners[callee] || reaches[callee] {
					reaches[name], changed = true, true
					break
				}
			}
		}
	}

	for changed := true; changed; {
		changed = false
		for name, cs := range callees {
			if routed[name] || bdRunners[name] || !reaches[name] {
				continue
			}
			ok := true
			for callee := range cs {
				if (bdRunners[callee] || reaches[callee]) && !routed[callee] {
					ok = false
				}
			}
			if ok {
				routed[name], changed = true, true
			}
		}
	}

	var out []string
	for name := range callees {
		if exported[name] && reaches[name] && !routed[name] {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	for _, name := range out {
		if _, ok := allow[name]; !ok {
			problems = append(problems, fmt.Sprintf("%s reaches bd without a tracker router and is not allowlisted", name))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(allow)) {
		if _, ok := callees[name]; !ok {
			problems = append(problems, fmt.Sprintf("allowlist entry %s names no *Beads method", name))
		} else if !slices.Contains(out, name) {
			problems = append(problems, fmt.Sprintf("allowlist entry %s names a method that is routed or does not reach bd unrouted", name))
		}
	}
	return problems, nil
}

// maxGapMethods caps allowlist entries with reason gap: an exported *Beads method that reaches bd
// with no tracker check and that a tracker rig can call, so a flipped rig's call reaches the shim.
// It may only go down: a fix removes the line from testdata/bd-unrouted.txt and lowers this constant in the same change.
const maxGapMethods = 12

func parseUnrouted(raw string) (allow map[string]string, gaps int, problems []string) {
	allow = map[string]string{}
	for _, line := range strings.Split(raw, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if len(f) != 2 || (f[1] != "town-store" && f[1] != "dolt-admin" && f[1] != "formula" && f[1] != "gap") {
			problems = append(problems, fmt.Sprintf("allowlist line %q is not <Method> <reason>", line))
			continue
		}
		allow[f[0]] = f[1]
		if f[1] == "gap" {
			gaps++
		}
	}
	return allow, gaps, problems
}

func gapRatchet(gaps, limit int) []string {
	if gaps > limit {
		return []string{fmt.Sprintf("%d gap methods, above the limit of %d", gaps, limit)}
	}
	return nil
}

func checkRoutingGuard(files map[string]string, raw string, limit int) ([]string, error) {
	allow, gaps, problems := parseUnrouted(raw)
	routed, err := unroutedMethods(files, allow)
	return append(append(problems, routed...), gapRatchet(gaps, limit)...), err
}

func TestEveryBdCallRoutesToTheTracker(t *testing.T) {
	t.Parallel()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read package directory: %v", err)
	}
	files := map[string]string{}
	for _, e := range entries {
		if n := e.Name(); strings.HasSuffix(n, ".go") && !strings.HasSuffix(n, "_test.go") {
			src, err := os.ReadFile(n)
			if err != nil {
				t.Fatalf("read %s: %v", n, err)
			}
			files[n] = string(src)
		}
	}
	raw, err := os.ReadFile("testdata/bd-unrouted.txt")
	if err != nil {
		t.Fatalf("read allowlist: %v", err)
	}
	problems, err := checkRoutingGuard(files, string(raw), maxGapMethods)
	for _, p := range problems {
		t.Error(p)
	}
	if err != nil {
		t.Fatalf("checkRoutingGuard: %v", err)
	}
}

func TestParseUnrouted(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name, raw, want string
	}{
		{"valid entries", "List gap\nClose town-store\n", "map[Close:town-store List:gap] 1 []"},
		{"one field is refused", "List\n", `map[] 0 [allowlist line "List" is not <Method> <reason>]`},
		{"three fields refused and not counted as a gap", "List gap extra\n", `map[] 0 [allowlist line "List gap extra" is not <Method> <reason>]`},
		{"unknown reason is refused", "List maybe\n", `map[] 0 [allowlist line "List maybe" is not <Method> <reason>]`},
		{"blank lines are skipped", "\n\nList gap\n\nClose town-store\n\n", "map[Close:town-store List:gap] 1 []"},
	}
	for _, tc := range rows {
		if got := fmt.Sprint(parseUnrouted(tc.raw)); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestGapRatchet(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		gaps, limit int
		want        []string
	}{{12, 12, nil}, {13, 12, []string{"13 gap methods, above the limit of 12"}}} {
		if got := gapRatchet(tc.gaps, tc.limit); !slices.Equal(got, tc.want) {
			t.Errorf("gapRatchet(%d, %d) = %q, want %q", tc.gaps, tc.limit, got, tc.want)
		}
	}
}

func TestCheckRoutingGuard(t *testing.T) {
	t.Parallel()
	const src = "package beads\n\ntype Beads struct{}\n" +
		"func (b *Beads) List() ([]byte, error) { return b.run(\"list\") }\n" +
		"func (b *Beads) Close() error { return b.run(\"close\") }"
	rows := []struct {
		name, raw string
		want      []string
	}{
		{"allowlisted unrouted methods pass", "List gap\nClose town-store\n", nil},
		{"malformed line is reported", "List gap\nClose town-store\nBroken\n", []string{`allowlist line "Broken" is not <Method> <reason>`}},
		{"two gap entries above limit", "List gap\nClose gap\n", []string{"2 gap methods, above the limit of 1"}},
	}
	for _, tc := range rows {
		if got, err := checkRoutingGuard(map[string]string{"methods.go": src}, tc.raw, 1); err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %q, err %v; want %q, nil error", tc.name, got, err, tc.want)
		}
	}
	if _, err := checkRoutingGuard(map[string]string{"methods.go": src + "func ("}, "List gap\n", 1); err == nil || !strings.Contains(err.Error(), "methods.go") {
		t.Error("unparseable source: want an error naming methods.go")
	}
}

func TestUnroutedMethodsChecker(t *testing.T) {
	t.Parallel()
	const header = "package beads\n\ntype Beads struct{}\n"
	tests := []struct {
		name    string
		src     string
		want    []string
		wantErr string
	}{
		{
			name: "exported method reaching run without a router is returned",
			src:  header + `func (b *Beads) List() ([]byte, error) { return b.run("list") }`,
			want: []string{"List reaches bd without a tracker router and is not allowlisted"},
		},
		{
			name: "exported method naming trackerStore is not returned",
			src: header + `func (b *Beads) List() ([]byte, error) {
	if _, err := b.trackerStore(); err != nil { return nil, err }
	return b.run("list")
}`,
		},
		{
			name: "exported method reaching run through an unrouted helper is returned",
			src: header + `func (b *Beads) List() ([]byte, error) { return b.readAll() }
func (b *Beads) readAll() ([]byte, error) { return b.run("list") }`,
			want: []string{"List reaches bd without a tracker router and is not allowlisted"},
		},
		{
			name: "exported method whose bd callee is routed is not returned",
			src: header + `func (b *Beads) List() ([]byte, error) { return b.readAll() }
func (b *Beads) readAll() ([]byte, error) {
	if _, err := b.onTrackerRoute(); err != nil { return nil, err }
	return b.run("list")
}`,
		},
		{
			name:    "file that does not parse returns an error naming it",
			src:     header + `func (b *Beads) List( {`,
			wantErr: "methods.go",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := unroutedMethods(map[string]string{"methods.go": tc.src}, map[string]string{})
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("unroutedMethods error = %v, want one naming %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unroutedMethods error = %v, want nil", err)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("unroutedMethods = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestUnroutedMethodsAllowlist(t *testing.T) {
	t.Parallel()
	const header = "package beads\n\ntype Beads struct{}\n"
	const unrouted = `func (b *Beads) List() ([]byte, error) { return b.run("list") }`
	const routed = `func (b *Beads) List() ([]byte, error) {
	if _, err := b.trackerStore(); err != nil { return nil, err }
	return b.run("list")
}`
	tests := []struct {
		name  string
		src   string
		allow map[string]string
		want  []string
	}{
		{
			name:  "allowlisted unrouted method is not returned",
			src:   header + unrouted,
			allow: map[string]string{"List": "reviewed: reads only"},
		},
		{
			name: "unrouted method missing from the allowlist is returned",
			src:  header + unrouted,
			want: []string{"List reaches bd without a tracker router and is not allowlisted"},
		},
		{
			name:  "allowlist key naming a routed method is returned as stale",
			src:   header + routed,
			allow: map[string]string{"List": "reviewed: reads only"},
			want:  []string{"allowlist entry List names a method that is routed or does not reach bd unrouted"},
		},
		{
			name:  "allowlist key naming a missing method is returned as stale",
			src:   header + unrouted,
			allow: map[string]string{"List": "reviewed", "Gone": "removed"},
			want:  []string{"allowlist entry Gone names no *Beads method"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := unroutedMethods(map[string]string{"methods.go": tc.src}, tc.allow)
			if err != nil {
				t.Fatalf("unroutedMethods error = %v, want nil", err)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("unroutedMethods = %q, want %q", got, tc.want)
			}
		})
	}
}
