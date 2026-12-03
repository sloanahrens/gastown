package done

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/testutil/gosrc"
	"github.com/steveyegge/gastown/internal/testutil/modroot"
)

// forbiddenAgentBeadRefs returns every forbidden name src mentions: a call, a selector, or an alias.
// the guard sees no raw bd.Create of an agent-typed issue; see the ACCEPTED-RISK comment on gt-pb64nj
func forbiddenAgentBeadRefs(src string, forbidden map[string]bool) ([]string, error) {
	file, err := parser.ParseFile(token.NewFileSet(), "scanned.go", src, 0)
	if err != nil {
		return nil, err
	}
	var found []string
	ast.Inspect(file, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && forbidden[id.Name] {
			found = append(found, id.Name)
		}
		return true
	})
	return found, nil
}

// scanNonTestGo calls visit on each non-test Go source under dir, failing when there are none.
func scanNonTestGo(t *testing.T, tree *gosrc.Tree, dir string, visit func(path string, src []byte)) {
	t.Helper()
	entries, err := tree.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	visited := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		path := filepath.Join(dir, name)
		src, err := tree.Source(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		visited++
		visit(path, src)
	}
	if visited == 0 {
		t.Fatalf("no non-test Go files under %s: the guard would pass vacuously", dir)
	}
}

// fixedAgentBeadCreators stay forbidden after their API is deleted (gt-pxhg8u).
var fixedAgentBeadCreators = []string{
	"CreateAgentBead",
	"CreateOrReopenAgentBead",
	"ResetAgentBeadForReuse",
	"DeleteLegacyAgentBead",
}

// agentBeadCreators builds the forbidden set from every AgentBead creator the scan finds in dir,
// plus the fixed names that outlive the API (gt-pxhg8u).
func agentBeadCreators(t *testing.T, tree *gosrc.Tree, dir string) map[string]bool {
	t.Helper()
	forbidden := map[string]bool{}
	for _, name := range fixedAgentBeadCreators {
		forbidden[name] = true
	}
	scanNonTestGo(t, tree, dir, func(path string, src []byte) {
		file, err := parser.ParseFile(token.NewFileSet(), path, src, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || !fn.Name.IsExported() {
				continue
			}
			n := fn.Name.Name
			if strings.Contains(n, "AgentBead") && (strings.Contains(n, "Create") || strings.Contains(n, "Reopen") || strings.Contains(n, "Recreate") || strings.Contains(n, "Ensure")) {
				forbidden[n] = true
			}
		}
	})
	return forbidden
}

// TestAgentBeadRetireFixedCreatorNamesStayForbidden: the fixed creators are forbidden even when no scanned package declares them (gt-pxhg8u).
func TestAgentBeadRetireFixedCreatorNamesStayForbidden(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "fixture.go"), []byte("package fixture\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	forbidden := agentBeadCreators(t, gosrc.For(dir), dir)
	for _, name := range fixedAgentBeadCreators {
		if !forbidden[name] {
			t.Errorf("forbidden set omits %s; deleting the API would let it back in", name)
		}
	}
}

// TestAgentBeadRetireScanFindsDeclaredCreators: the scan still finds an exported creator a package declares, beside the fixed names (gt-pxhg8u).
func TestAgentBeadRetireScanFindsDeclaredCreators(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	src := "package fixture\n\nfunc CreateWidgetAgentBead() {}\n"
	if err := os.WriteFile(filepath.Join(dir, "fixture.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	forbidden := agentBeadCreators(t, gosrc.For(dir), dir)
	for _, name := range append([]string{"CreateWidgetAgentBead"}, fixedAgentBeadCreators...) {
		if !forbidden[name] {
			t.Errorf("forbidden set omits %s; the scan no longer finds declared creators", name)
		}
	}
}

// TestAgentBeadRetireNoRecreate scans internal/done so a call that creates or reopens an agent bead fails (gt-pb64nj).
func TestAgentBeadRetireNoRecreate(t *testing.T) {
	t.Parallel()
	repoRoot := modroot.Root(t)
	tree := gosrc.For(repoRoot)
	forbidden := agentBeadCreators(t, tree, filepath.Join(repoRoot, "internal", "beads"))
	forbidden["ensureAgentBeadExists"] = true
	check := func(name, src, want string, wantErr bool) {
		got, err := forbiddenAgentBeadRefs(src, forbidden)
		switch {
		case wantErr && err != nil:
		case wantErr:
			t.Errorf("%s: accepted unparseable source; want an error", name)
		case err != nil:
			t.Errorf("%s: %v", name, err)
		case strings.Join(got, ",") != want:
			t.Errorf("%s: found %q, want %q", name, strings.Join(got, ","), want)
		}
	}
	check("direct call", "package done\nfunc f(bd beads.Client, ctx Agent) { ensureAgentBeadExists(bd, \"gt-x\", ctx) }\n", "ensureAgentBeadExists", false)
	check("alias of a selector", "package done\nvar create = beads.CreateOrReopenAgentBead\nfunc f() { create(nil, \"gt-x\", \"\", nil) }\n", "CreateOrReopenAgentBead", false)
	for _, name := range fixedAgentBeadCreators {
		check("call to "+name, "package done\nfunc f() { "+name+"(nil, \"gt-x\") }\n", name, false)
	}
	check("clean source", "package done\nfunc f(bd beads.Client) { _ = beads.ForAgentBead(bd) }\n", "", false)
	check("unparseable source", "package done\nfunc (", "", true)
	var violations []string
	scanNonTestGo(t, tree, filepath.Join(repoRoot, "internal", "done"), func(path string, src []byte) {
		found, err := forbiddenAgentBeadRefs(string(src), forbidden)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, n := range found {
			violations = append(violations, n+" in "+filepath.Base(path))
		}
	})
	if len(violations) > 0 {
		t.Fatalf("internal/done still reaches an agent-bead creator (%s); gt done must leave a deleted agent bead deleted", strings.Join(violations, ", "))
	}
}
