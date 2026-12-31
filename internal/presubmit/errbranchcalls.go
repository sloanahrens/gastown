package presubmit

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"strings"
)

// CallSite is an added return of a call that errorReturn does not judge, and whether the cover profile drives it.
type CallSite struct {
	Path   string // repo-relative path in the branch's tree
	Line   int    // line number in the branch's version of the file
	Text   string // the added line, trimmed
	Driven bool   // the profile records an executed block covering the return
}

// CallReturns lists the added return statements errorReturn leaves unjudged: a line of a
// non-test Go file starting a return in a function whose last result is error and whose
// last returned expression is a call. read supplies the branch's source for each file;
// nested and excluded files are skipped, and Driven comes from the cover profile.
func CallReturns(diff, cover io.Reader, module string, read func(path string) ([]byte, error), nested, excluded func(path string) bool) ([]CallSite, error) {
	added, err := addedLines(diff)
	if err != nil {
		return nil, err
	}
	blocks, err := parseCover(cover)
	if err != nil {
		return nil, err
	}
	files := map[string]map[[2]int]bool{}
	var out []CallSite
	for _, line := range added {
		if line.path == "" || !isGoSource(line.path) || (nested != nil && nested(line.path)) || (excluded != nil && excluded(line.path)) {
			continue
		}
		if errorReturn(line.text) || !startsReturn(line.text) {
			continue
		}
		sites, ok := files[line.path]
		if !ok {
			if sites, err = returnCallSites(line.path, read); err != nil {
				return nil, err
			}
			files[line.path] = sites
		}
		col := returnColumn(line.text)
		if !sites[[2]int{line.line, col}] {
			continue
		}
		_, driven := driveStatus(blocks, module+"/"+line.path, line.line, col)
		out = append(out, CallSite{Path: line.path, Line: line.line, Text: strings.TrimSpace(line.text), Driven: driven})
	}
	return out, nil
}

// startsReturn reports whether text's first token is the return keyword, so a line that
// only holds a return inside another statement is not a site.
func startsReturn(text string) bool {
	s := strings.TrimSpace(text)
	if !strings.HasPrefix(s, "return") {
		return false
	}
	if len(s) == len("return") {
		return true
	}
	c := s[len("return")]
	return !(isLetter(c) || c == '_' || (c >= '0' && c <= '9'))
}

// returnCallSites parses path's source and records the line and column of each return
// statement directly inside a function whose last result is error and whose last
// returned expression is a call.
func returnCallSites(path string, read func(string) ([]byte, error)) (map[[2]int]bool, error) {
	src, err := read(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	out := map[[2]int]bool{}
	var funcs []bool
	var pushed []bool
	ast.Inspect(file, func(n ast.Node) bool {
		if n == nil {
			if pushed[len(pushed)-1] {
				funcs = funcs[:len(funcs)-1]
			}
			pushed = pushed[:len(pushed)-1]
			return true
		}
		isFunc := false
		switch x := n.(type) {
		case *ast.FuncDecl:
			isFunc = true
			funcs = append(funcs, errorLastResult(x.Type))
		case *ast.FuncLit:
			isFunc = true
			funcs = append(funcs, errorLastResult(x.Type))
		case *ast.ReturnStmt:
			if len(funcs) > 0 && funcs[len(funcs)-1] && lastReturnIsCall(x) {
				p := fset.Position(x.Pos())
				out[[2]int{p.Line, p.Column}] = true
			}
		}
		pushed = append(pushed, isFunc)
		return true
	})
	return out, nil
}

// errorLastResult reports whether ft's last result type is the predeclared error type.
func errorLastResult(ft *ast.FuncType) bool {
	if ft == nil || ft.Results == nil || len(ft.Results.List) == 0 {
		return false
	}
	id, ok := unparen(ft.Results.List[len(ft.Results.List)-1].Type).(*ast.Ident)
	return ok && id.Name == "error"
}

// lastReturnIsCall reports whether r's last returned expression is a call.
func lastReturnIsCall(r *ast.ReturnStmt) bool {
	if len(r.Results) == 0 {
		return false
	}
	_, ok := unparen(r.Results[len(r.Results)-1]).(*ast.CallExpr)
	return ok
}

func unparen(e ast.Expr) ast.Expr {
	for {
		p, ok := e.(*ast.ParenExpr)
		if !ok {
			return e
		}
		e = p.X
	}
}
