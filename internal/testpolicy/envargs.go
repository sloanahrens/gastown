package testpolicy

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// RuleEnvArgs is a test failure message that prints an environment.
const RuleEnvArgs = "env-args"

// envPrintMarker exempts the one call it trails on that call's line.
const envPrintMarker = "testpolicy:env-print-ok"

// failureMethods are the calls whose arguments reach a test's output.
var failureMethods = map[string]bool{"Fatal": true, "Fatalf": true, "Error": true,
	"Errorf": true, "Log": true, "Logf": true}

// envArgNames are the names a test conventionally binds an environment to.
var envArgNames = map[string]bool{"env": true, "environ": true, "cmdEnv": true, "gotEnv": true}

// ScanEnvArgs parses every *_test.go under root/internal and root/cmd, build tags
// included, and reports failure args that print an environment: a name, a selector
// whose last name is Env, or a call to Environ on any receiver. An unreadable file
// errors. A file that holds neither "env" nor "Env" is skipped unparsed, since
// every expression the scan flags holds one; a syntax error in such a file is left
// to the compile.
func ScanEnvArgs(root string) ([]Violation, error) {
	fset, vs := token.NewFileSet(), []Violation{}
	for _, sub := range []string{"cmd", "internal"} {
		if err := filepath.WalkDir(filepath.Join(root, sub), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, "_test.go") {
				return nil
			}
			src, err := os.ReadFile(path) //nolint:gosec // G122: read-only scan of the checkout; a swapped symlink changes what the guard reports, not what it does
			if err != nil {
				return err
			}
			if !bytes.Contains(src, []byte("env")) && !bytes.Contains(src, []byte("Env")) {
				return nil
			}
			f, err := parser.ParseFile(fset, path, src, parser.ParseComments)
			if err != nil {
				return err
			}
			vs = append(vs, envArgsFile(fset, f)...)
			return nil
		}); err != nil {
			return nil, err
		}
	}
	return vs, nil
}

// envArgsFile reports one test file's failure calls; a marker exempts the nearest
// call it trails on the same line.
func envArgsFile(fset *token.FileSet, f *ast.File) []Violation {
	var calls []*ast.CallExpr
	byCall := map[*ast.CallExpr][]Violation{}
	ast.Inspect(f, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := c.Fun.(*ast.SelectorExpr)
		if !ok || !failureMethods[sel.Sel.Name] {
			return true
		}
		calls = append(calls, c)
		for _, arg := range c.Args {
			if pos, bad := envArg(arg, imports(f)); bad {
				byCall[c] = append(byCall[c], Violation{Pos: fset.Position(pos), Rule: RuleEnvArgs,
					Msg: sel.Sel.Name + " prints an environment; name the key or its entry count"})
			}
		}
		return true
	})
	for _, g := range f.Comments {
		for _, c := range g.List {
			if !strings.Contains(c.Text, envPrintMarker) {
				continue
			}
			for pos, i := fset.Position(c.Slash), len(calls)-1; i >= 0; i-- {
				if end := fset.Position(calls[i].End()); end.Line == pos.Line && end.Offset <= pos.Offset {
					delete(byCall, calls[i])
					break
				}
			}
		}
	}
	var vs []Violation
	for _, c := range calls {
		vs = append(vs, byCall[c]...)
	}
	return vs
}

// envArg reports whether e names an environment directly: a call to Environ on
// any receiver, a plain identifier named for one, a selector whose last name is
// Env, or a fmt.Sprintf carrying one. Nothing else is.
func envArg(e ast.Expr, imp map[string]string) (token.Pos, bool) {
	switch e := e.(type) {
	case *ast.Ident:
		return e.Pos(), envArgNames[e.Name]
	case *ast.SelectorExpr:
		return e.Pos(), e.Sel.Name == "Env"
	case *ast.CallExpr:
		sel, ok := e.Fun.(*ast.SelectorExpr)
		if !ok {
			return token.NoPos, false
		}
		if sel.Sel.Name == "Environ" {
			return e.Pos(), true
		}
		x, ok := sel.X.(*ast.Ident)
		if !ok || x.Obj != nil || imp[x.Name] != "fmt" || sel.Sel.Name != "Sprintf" {
			return token.NoPos, false
		}
		for _, arg := range e.Args {
			if pos, bad := envArg(arg, imp); bad {
				return pos, true
			}
		}
	}
	return token.NoPos, false
}
