package presubmit

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"slices"
	"strconv"
	"strings"
)

// FileReader reads one path as the branch commits it; tests answer from a map, so unit tests run no process.
type FileReader func(path string) ([]byte, error)

// TestWaitFinding is an added test line that waits with no bound. TestContextDone is set when the wait sits in a select
// that holds a receive from the test's context Done, or from a context derived from it: that arm ends only when the
// test does, so it is not a bound.
type TestWaitFinding struct {
	Path            string
	Line            int
	Text            string
	TestContextDone bool
}

// TestWaitResult is what the check judged on one branch: the lines it adds to _test.go files and those that wait with no bound.
type TestWaitResult struct {
	Judged   int
	Findings []TestWaitFinding
}

// ReadDiff reads base...HEAD as a context-free, rename-blind Go diff with the prefixes and quotePath
// pinned, so the operator's git config cannot hide a path (gt-4ndz7z). It refuses an empty base,
// which git would read as HEAD...HEAD and diff clean (gt-whjd81).
func ReadDiff(run Runner, base string) ([]byte, error) {
	if base == "" {
		return nil, fmt.Errorf("read diff: empty base")
	}
	revs := base + "...HEAD"
	out, err := run([]string{"-c", "core.quotePath=false", "diff", "--no-color", "--no-ext-diff",
		"--unified=0", "--src-prefix=a/", "--dst-prefix=b/", "--no-renames", "--end-of-options", revs, "--", "*.go"})
	if err != nil {
		return nil, fmt.Errorf("git diff %s: %w", revs, err)
	}
	return out, nil
}

// JudgeTestWaits reports the lines base...HEAD adds to _test.go files that wait with no bound: a channel receive,
// a call to a method named Wait on any receiver, a `for` loop with no condition, or a `for range x` loop that names
// no key or value other than an integer literal or counted field, each outside a bounding select (selectBounds); a line
// already on the base is not judged (gt-4ndz7z, gt-whjd81). In a file that imports testing/synctest as synctest,
// synctest.Wait is the bubble barrier and is not a wait (gt-10cacr), and a Wait on any receiver inside the func
// literal of a synctest.Test call, at any nesting depth, is bounded too: a wait that never returns there is a deadlock
// in the bubble, which panics. The bubble exemption covers Wait calls only; a channel receive or a loop inside the
// literal is judged exactly as outside it. A variable-less `for range x` that the file shows is bounded is not a finding:
// an integer literal (gt-20kl5n), a slice, array or map composite literal, an identifier declared from one, from
// make of a slice or map, with a written slice, array or map type (a parameter included) or from an integer
// literal, or `x.f` whose table element struct, written there or declared in the same function, has f as a slice,
// array, map or built-in integer via the parser's identifier links (gt-uq8wrt, gt-ce4kjw). A named type, channel or
// func type, call result, unresolved receiver, channel field or outside struct is not.
func JudgeTestWaits(diff io.Reader, read FileReader) (TestWaitResult, error) {
	var res TestWaitResult
	added, err := addedLines(diff)
	if err != nil {
		return res, err
	}
	byFile := map[string][]addedLine{}
	var files []string
	for _, a := range added {
		if a.path == "" {
			return res, fmt.Errorf("git quoted a changed path in the diff; its added test lines cannot be judged")
		}
		if !strings.HasSuffix(a.path, "_test.go") {
			continue
		}
		if _, seen := byFile[a.path]; !seen {
			files = append(files, a.path)
		}
		byFile[a.path] = append(byFile[a.path], a)
		res.Judged++
	}
	for _, p := range files {
		src, err := read(p)
		if err != nil {
			return res, fmt.Errorf("reading %s: %w", p, err)
		}
		findings, err := judgeTestFile(src, p, byFile[p])
		if err != nil {
			return res, fmt.Errorf("%s: %w", p, err)
		}
		res.Findings = append(res.Findings, findings...)
	}
	return res, nil
}

// judgeTestFile parses one branch test file and reports the added lines that hold a wait with no bound.
func judgeTestFile(src []byte, path string, added []addedLine) ([]TestWaitFinding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, 0)
	if err != nil {
		return nil, err
	}
	text := make(map[int]string, len(added))
	for _, a := range added {
		text[a.line] = a.text
	}
	var out []TestWaitFinding
	reported := map[int]bool{}
	synctestBounded := importsSynctest(file)
	// derivedAt maps each select to the contexts its top-level declaration derives from the test (derivedContexts).
	derivedAt := map[*ast.SelectStmt]map[string]bool{}
	// boundedRanges holds the variable-less range loops the file shows are bounded (addBoundedRanges).
	boundedRanges := map[*ast.RangeStmt]bool{}
	for _, decl := range file.Decls {
		derived := derivedContexts(decl)
		ast.Inspect(decl, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectStmt); ok {
				derivedAt[sel] = derived
			}
			return true
		})
		addBoundedRanges(decl, boundedRanges)
	}
	// stack says, for each node being walked, whether it is a select that bounds the waits inside it.
	var stack []bool
	// testCtxStack says, for each node being walked, whether it is a select that holds a test-context Done arm (gt-13rkmi).
	var testCtxStack []bool
	// bubble says, for each node being walked, whether it is inside the func literal of a synctest.Test call, where a
	// Wait that never returns is a deadlock the bubble panics on rather than a hang.
	var bubble []bool
	bubbleLits := map[*ast.FuncLit]bool{}
	bounded := func() bool { return slices.Contains(stack, true) }
	ast.Inspect(file, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			testCtxStack = testCtxStack[:len(testCtxStack)-1]
			bubble = bubble[:len(bubble)-1]
			return false
		}
		inBubble := len(bubble) > 0 && bubble[len(bubble)-1]
		if lit, ok := n.(*ast.FuncLit); ok && bubbleLits[lit] {
			inBubble = true
		}
		if call, ok := n.(*ast.CallExpr); ok && isSynctestTest(call) {
			for _, arg := range call.Args {
				if lit, ok := arg.(*ast.FuncLit); ok {
					bubbleLits[lit] = true
				}
			}
		}
		if !bounded() {
			if line, ok := waitNodeLine(fset, n, synctestBounded, inBubble, boundedRanges); ok {
				if lineText, wanted := text[line]; wanted && !reported[line] {
					reported[line] = true
					out = append(out, TestWaitFinding{Path: path, Line: line, Text: strings.TrimSpace(lineText),
						TestContextDone: slices.Contains(testCtxStack, true)})
				}
			}
		}
		sel, isSelect := n.(*ast.SelectStmt)
		stack = append(stack, isSelect && selectBounds(sel, derivedAt[sel]))
		testCtxStack = append(testCtxStack, isSelect && selectHoldsTestContextDone(sel, derivedAt[sel]))
		bubble = append(bubble, inBubble)
		return true
	})
	slices.SortFunc(out, func(a, b TestWaitFinding) int { return a.Line - b.Line })
	return out, nil
}

// importsSynctest reports whether file imports testing/synctest as synctest, the name that makes synctest.Wait the
// bubble barrier and marks the func literal of a synctest.Test call as a bubble. An import under another name is not
// the package this file calls, so it does not count.
func importsSynctest(file *ast.File) bool {
	for _, imp := range file.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil || path != "testing/synctest" {
			continue
		}
		return imp.Name == nil || imp.Name.Name == "synctest"
	}
	return false
}

// isSynctestTest reports whether call is a call to synctest.Test, recognized by syntax alone as a selector named Test
// on the identifier synctest; the func literals among its arguments are the bubble.
func isSynctestTest(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Test" {
		return false
	}
	ident, ok := sel.X.(*ast.Ident)
	return ok && ident.Name == "synctest"
}

// waitNodeLine reports the line of n when n waits with no bound: a channel receive, a call to a method named Wait,
// a `for` loop with no condition, or a `for range x` loop that names no key or value and ranges over something the
// file cannot show is bounded. The judge reads syntax alone, so it judges any method named Wait whatever its
// receiver, since it cannot tell a sync.WaitGroup or exec.Cmd from a type with a Wait that never returns. A range
// loop that binds the element is left alone: syntax cannot tell a channel, which ends only on close, from a table,
// which ends on its own, and table loops are the common case. A variable-less range over a bounded x the file can
// name (addBoundedRanges) runs a fixed count or ends with its entries, so it is left alone (gt-20kl5n, gt-uq8wrt,
// gt-ce4kjw); a channel, a func and anything unresolved stay findings.
// In a file that imports the package, synctest.Wait is the exception: that barrier returns once every goroutine in
// the bubble is blocked, or panics on deadlock, so it is always bounded (gt-10cacr). A Wait on any receiver inside
// the func literal of a synctest.Test call is bounded the same way: a wait that never returns there is a deadlock the
// bubble panics on, whatever its type (gt-nhbeeb). A channel receive and a loop inside that literal are still judged:
// the exemption names Wait calls only.
func waitNodeLine(fset *token.FileSet, n ast.Node, synctestBounded, inBubble bool, boundedRanges map[*ast.RangeStmt]bool) (int, bool) {
	switch n := n.(type) {
	case *ast.UnaryExpr:
		if n.Op == token.ARROW {
			return fset.Position(n.OpPos).Line, true
		}
	case *ast.CallExpr:
		if sel, ok := n.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Wait" {
			if ident, ok := sel.X.(*ast.Ident); ok && ident.Name == "synctest" && synctestBounded {
				return 0, false
			}
			if inBubble && synctestBounded {
				return 0, false
			}
			return fset.Position(sel.Sel.Pos()).Line, true
		}
	case *ast.ForStmt:
		if n.Cond == nil {
			return fset.Position(n.For).Line, true
		}
	case *ast.RangeStmt:
		if n.Key == nil && n.Value == nil && !isIntLiteral(n.X) && !boundedRanges[n] {
			return fset.Position(n.For).Line, true
		}
	}
	return 0, false
}

// isIntLiteral reports whether x is an integer literal such as 3, the bound of a count loop.
func isIntLiteral(x ast.Expr) bool {
	lit, ok := x.(*ast.BasicLit)
	return ok && lit.Kind == token.INT
}

// builtinIntegers are the predeclared integer types; byte and rune are the aliases of uint8 and int32.
var builtinIntegers = []string{
	"int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64", "uintptr", "byte", "rune",
}

// addBoundedRanges marks in out each variable-less `for range x` loop in decl whose x the file shows is bounded;
// a named type, channel or func type, call result and unresolved name stay out. It reads the parser's identifier
// links alone (ast.Ident.Obj, no type checking).
func addBoundedRanges(decl ast.Decl, out map[*ast.RangeStmt]bool) {
	ast.Inspect(decl, func(n ast.Node) bool {
		rs, ok := n.(*ast.RangeStmt)
		if !ok || rs.Key != nil || rs.Value != nil {
			return true
		}
		switch x := rs.X.(type) {
		case *ast.SelectorExpr:
			if id, ok := x.X.(*ast.Ident); ok && countedField(id, x.Sel.Name, decl) {
				out[rs] = true
			}
		case *ast.CompositeLit:
			out[rs] = boundedType(x.Type)
		case *ast.Ident:
			out[rs] = boundedIdent(x)
		}
		return true
	})
}

// boundedType reports whether t is written as a slice, array or map type, not a named, channel or func type.
func boundedType(t ast.Expr) bool {
	switch t.(type) {
	case *ast.ArrayType, *ast.MapType:
		return true
	}
	return false
}

// boundedIdent reports whether id is declared in the file as bounded: from a slice, array or map composite literal
// or make of a slice or map, with a written slice, array or map type (a parameter included), or from an integer
// literal.
func boundedIdent(id *ast.Ident) bool {
	if id.Obj == nil {
		return false
	}
	switch d := id.Obj.Decl.(type) {
	case *ast.AssignStmt:
		if d.Tok != token.DEFINE || len(d.Rhs) != len(d.Lhs) {
			return false
		}
		for i, l := range d.Lhs {
			if lid, ok := l.(*ast.Ident); ok && lid.Obj == id.Obj {
				return valueBounded(d.Rhs[i])
			}
		}
	case *ast.ValueSpec:
		if boundedType(d.Type) {
			return true
		}
		if len(d.Values) != len(d.Names) {
			return false
		}
		for i, name := range d.Names {
			if name.Obj == id.Obj {
				return valueBounded(d.Values[i])
			}
		}
	case *ast.Field:
		return boundedType(d.Type)
	}
	return false
}

// valueBounded reports whether x is a slice, array or map composite literal, make of a slice or map type, or an
// integer literal.
func valueBounded(x ast.Expr) bool {
	switch x := x.(type) {
	case *ast.CompositeLit:
		return boundedType(x.Type)
	case *ast.CallExpr:
		fn, ok := x.Fun.(*ast.Ident)
		return ok && fn.Name == "make" && len(x.Args) > 0 && boundedType(x.Args[0])
	}
	return isIntLiteral(x)
}

// countedField reports whether id in `for _, id := range table` ranges a composite literal in decl whose slice,
// array or map element struct declares f as a slice, array, map or built-in integer.
func countedField(id *ast.Ident, f string, decl ast.Decl) bool {
	if id.Obj == nil {
		return false
	}
	as, ok := id.Obj.Decl.(*ast.AssignStmt)
	if !ok || len(as.Lhs) < 2 || len(as.Rhs) != 1 {
		return false
	}
	val, isIdent := as.Lhs[1].(*ast.Ident)
	un, isRange := as.Rhs[0].(*ast.UnaryExpr)
	if !isIdent || val.Obj != id.Obj || !isRange || un.Op != token.RANGE {
		return false
	}
	x := un.X
	if tid, ok := x.(*ast.Ident); ok {
		if tid.Obj == nil {
			return false
		}
		switch d := tid.Obj.Decl.(type) {
		case *ast.AssignStmt:
			if len(d.Rhs) != 1 {
				return false
			}
			x = d.Rhs[0]
		case *ast.ValueSpec:
			if len(d.Values) != len(d.Names) {
				return false
			}
			x = nil
			for i, name := range d.Names {
				if name.Obj == tid.Obj {
					x = d.Values[i]
				}
			}
		default:
			return false
		}
	}
	lit, ok := x.(*ast.CompositeLit)
	return ok && lit != nil && tableDeclaresBounded(lit, decl, f)
}

// tableDeclaresBounded reports whether lit is a slice, array or map composite literal whose element struct, written
// there or a type name declared in decl, declares f as a slice, array, map or built-in integer.
func tableDeclaresBounded(lit *ast.CompositeLit, decl ast.Decl, f string) bool {
	var elem ast.Expr
	switch t := lit.Type.(type) {
	case *ast.ArrayType:
		elem = t.Elt
	case *ast.MapType:
		elem = t.Value
	default:
		return false
	}
	st, ok := elem.(*ast.StructType)
	if !ok {
		id, isIdent := elem.(*ast.Ident)
		if !isIdent || id.Obj == nil {
			return false
		}
		ts, isSpec := id.Obj.Decl.(*ast.TypeSpec)
		if !isSpec || ts.Pos() < decl.Pos() || ts.End() > decl.End() {
			return false
		}
		if st, ok = ts.Type.(*ast.StructType); !ok {
			return false
		}
	}
	for _, field := range st.Fields.List {
		if !boundedType(field.Type) {
			if id, ok := field.Type.(*ast.Ident); !ok || !slices.Contains(builtinIntegers, id.Name) {
				continue
			}
		}
		for _, name := range field.Names {
			if name.Name == f {
				return true
			}
		}
	}
	return false
}

// selectBounds reports whether sel bounds the waits inside it: two or more clauses, one of them a bound (boundClause).
func selectBounds(sel *ast.SelectStmt, derived map[string]bool) bool {
	if sel == nil || sel.Body == nil || len(sel.Body.List) < 2 {
		return false
	}
	return slices.ContainsFunc(sel.Body.List, func(s ast.Stmt) bool {
		return boundClause(s.(*ast.CommClause).Comm, derived)
	})
}

// selectHoldsTestContextDone reports whether sel has a clause that receives from the test's context Done, or from a
// context derived from it (isTestContextDone). Such a select is not a bound, so a wait in it is named as one (gt-13rkmi).
func selectHoldsTestContextDone(sel *ast.SelectStmt, derived map[string]bool) bool {
	if sel == nil || sel.Body == nil {
		return false
	}
	return slices.ContainsFunc(sel.Body.List, func(s ast.Stmt) bool {
		return isTestContextDone(s.(*ast.CommClause).Comm, derived)
	})
}

// boundClause reports whether a clause ends a wait on its own: a default, a send, a receive from a call other than the
// test's context Done (a timer, a clock, or a context with a deadline), or from a selector named C. A receive from the
// test's context Done, or a derived one, ends only when the test does; a data channel ends only if something feeds it,
// which syntax cannot tell. Neither is a bound.
func boundClause(comm ast.Stmt, derived map[string]bool) bool {
	if _, send := comm.(*ast.SendStmt); send || comm == nil {
		return true
	}
	switch ch := receiveChan(comm).(type) {
	case *ast.CallExpr:
		return !isTestContextDone(comm, derived)
	case *ast.SelectorExpr:
		return ch.Sel.Name == "C"
	}
	return false
}

// isTestContextDone reports whether comm receives from `<recv>.Context().Done()`, or from `<id>.Done()` for an id in derived.
func isTestContextDone(comm ast.Stmt, derived map[string]bool) bool {
	call, ok := receiveChan(comm).(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Done" {
		return false
	}
	if id, ok := sel.X.(*ast.Ident); ok {
		return derived[id.Name]
	}
	return isCallNamed(sel.X, "Context")
}

// isCallNamed reports whether x is a call of a selector named name, such as `<recv>.Context()`.
func isCallNamed(x ast.Expr, name string) bool {
	call, ok := x.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == name
}

// derivedContexts collects the identifiers in decl that hold a context derived from the test's: `id := <recv>.Context()`,
// or `id, cancel := context.WithCancel(arg)` (WithCancelCause and WithoutCancel too) with arg a Context call or a
// collected identifier. WithTimeout and WithDeadline end on their own, so they are not derived. A context passed in as
// a parameter or stored in a field is not recognized.
func derivedContexts(decl ast.Decl) map[string]bool {
	derived := map[string]bool{}
	ast.Inspect(decl, func(n ast.Node) bool {
		as, ok := n.(*ast.AssignStmt)
		if !ok || len(as.Rhs) != 1 {
			return true
		}
		if id, ok := as.Lhs[0].(*ast.Ident); ok && (isCallNamed(as.Rhs[0], "Context") || derivesFromTest(as.Rhs[0], derived)) {
			derived[id.Name] = true
		}
		return true
	})
	return derived
}

// derivesFromTest reports whether x is context.WithCancel, WithCancelCause or WithoutCancel of the test's context or of
// a collected identifier.
func derivesFromTest(x ast.Expr, derived map[string]bool) bool {
	call, ok := x.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || pkg.Name != "context" || !slices.Contains([]string{"WithCancel", "WithCancelCause", "WithoutCancel"}, sel.Sel.Name) {
		return false
	}
	if id, ok := call.Args[0].(*ast.Ident); ok {
		return derived[id.Name]
	}
	return isCallNamed(call.Args[0], "Context")
}

// receiveChan returns the channel a receive clause reads (`<-ch`, `x := <-ch`, `x, ok := <-ch`), or nil for a send.
func receiveChan(comm ast.Stmt) ast.Expr {
	var x ast.Expr
	switch s := comm.(type) {
	case *ast.ExprStmt:
		x = s.X
	case *ast.AssignStmt:
		x = s.Rhs[0]
	}
	if un, ok := x.(*ast.UnaryExpr); ok && un.Op == token.ARROW {
		return un.X
	}
	return nil
}
