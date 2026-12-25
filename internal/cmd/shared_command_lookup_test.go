package cmd

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

// sharedCmdLookups reports each call X.Find( or X.Traverse( in src where X
// is one of the package-level command names in names. It refuses an empty
// name set; a call on a local variable is not reported.
func sharedCmdLookups(name string, src []byte, names map[string]bool) ([]string, error) {
	if len(names) == 0 {
		return nil, errors.New("no package-level var ending in Cmd found")
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, src, 0)
	if err != nil {
		return nil, err
	}
	var reports []string
	ast.Inspect(file, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
				if id, ok := sel.X.(*ast.Ident); ok && names[id.Name] && (sel.Sel.Name == "Find" || sel.Sel.Name == "Traverse") {
					reports = append(reports, fset.Position(call.Pos()).String()+": "+id.Name+"."+sel.Sel.Name)
				}
			}
		}
		return true
	})
	return reports, nil
}

// TestNoTestLooksUpASharedCommandWithFind fails when a test calls Find or
// Traverse on a package-level command var the whole package shares: cobra
// records the name on that command, a write parallel tests race on (gt-06ysvi).
func TestNoTestLooksUpASharedCommandWithFind(t *testing.T) {
	t.Parallel()
	pkgs, err := parser.ParseDir(token.NewFileSet(), ".", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	var tests []string
	for _, pkg := range pkgs {
		for name, f := range pkg.Files {
			if strings.HasSuffix(name, "_test.go") {
				tests = append(tests, name)
			}
			for n, obj := range f.Scope.Objects {
				if obj.Kind == ast.Var && strings.HasSuffix(n, "Cmd") {
					names[n] = true
				}
			}
		}
	}
	for _, name := range tests {
		reports, err := sharedCmdLookups(name, nil, names)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, r := range reports {
			t.Errorf("%s calls Find or Traverse on a shared command; use lookupCommand", r)
		}
	}
}

// TestNoTestLooksUpASharedCommandSynthetic feeds the scan synthetic source.
func TestNoTestLooksUpASharedCommandSynthetic(t *testing.T) {
	t.Parallel()
	const src = "package cmd\nfunc f() {\n\tsharedCmd.Find(nil)\n\tsharedCmd.Traverse(nil)\n\tlocalCmd := newLocal()\n\tlocalCmd.Find(nil)\n}\n"
	reports, err := sharedCmdLookups("x_test.go", []byte(src), map[string]bool{"sharedCmd": true})
	if err != nil {
		t.Fatal(err)
	}
	if len(reports) != 2 || !strings.Contains(reports[0], "sharedCmd.Find") || !strings.Contains(reports[1], "sharedCmd.Traverse") {
		t.Errorf("reports = %v, want only sharedCmd Find and Traverse", reports)
	}
	if _, err := sharedCmdLookups("bad.go", []byte("package cmd\nfunc ("), map[string]bool{"sharedCmd": true}); err == nil {
		t.Error("unparseable file was accepted")
	}
	if _, err := sharedCmdLookups("x_test.go", []byte("package cmd\nfunc f() {}\n"), nil); err == nil {
		t.Error("empty package-level command set was accepted")
	}
}
