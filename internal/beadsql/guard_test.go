package beadsql

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// bdTableRead matches SQL text that reads a table bd owns.
var bdTableRead = regexp.MustCompile("(?i)\\b(FROM|JOIN)\\s+(`?[%\\w]+`?\\.)?`?" +
	`(issues|wisps|labels|wisp_labels|comments|wisp_comments|events|wisp_events|dependencies|wisp_dependencies|config|schema_migrations|bd_events_journal|bd_events_seq)` +
	"`?(\\s|$|\\)|,)")

// guardExempt are the trees that open their own connections on purpose:
// this package, and the test harness that creates and drops databases.
var guardExempt = []string{"beadsql", "testutil"}

// TestNoDirectSQLReadsOfBdTablesOutsideBeadsql fails when a non-test Go file
// under internal/ both opens a database/sql connection itself and carries
// SQL that reads a bd table. Such a read skips the schema-level check and the
// read-only guard; it must take a *DB from this package instead.
func TestNoDirectSQLReadsOfBdTablesOutsideBeadsql(t *testing.T) {
	t.Parallel()
	root := ".."
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			for _, ex := range guardExempt {
				if path == filepath.Join(root, ex) {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !bytes.Contains(src, []byte(`"database/sql"`)) {
			return nil
		}
		if opens, reads := directBdRead(t, path, src); opens && reads != "" {
			t.Errorf("%s opens its own SQL connection and reads a bd table (%s); read through beadsql.Open instead", path, reads)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// directBdRead reports whether src calls database/sql's Open or OpenDB, and
// the first string literal in it that reads a bd table.
func directBdRead(t *testing.T, path string, src []byte) (opens bool, reads string) {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), path, src, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	sqlName := ""
	for _, imp := range f.Imports {
		if imp.Path.Value == `"database/sql"` {
			sqlName = "sql"
			if imp.Name != nil {
				sqlName = imp.Name.Name
			}
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			if x, ok := n.X.(*ast.Ident); ok && x.Name == sqlName && (n.Sel.Name == "Open" || n.Sel.Name == "OpenDB") {
				opens = true
			}
		case *ast.BasicLit:
			if n.Kind == token.STRING && reads == "" {
				if s, err := strconv.Unquote(n.Value); err == nil {
					reads = bdTableRead.FindString(s)
				}
			}
		}
		return true
	})
	return opens, strings.TrimSpace(reads)
}

// TestBdSQLStatementsComeFromBeadsql fails when a non-test Go file under
// internal/ outside this package builds a `bd sql` argv itself, or reads a
// bd table by SQL text it passes to a `dolt sql` argv. Every statement
// gastown sends through either CLI must be a Query from this package, so
// ReadOnly vets it and it is written against SchemaVersion: a bd argv comes
// from Query.BdArgs and a dolt -q statement from Query.Inline.
func TestBdSQLStatementsComeFromBeadsql(t *testing.T) {
	t.Parallel()
	root := ".."
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path == filepath.Join(root, "beadsql") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !bytes.Contains(src, []byte(`"sql"`)) {
			return nil
		}
		for _, v := range sqlArgvViolations(t, path, src) {
			t.Errorf("%s: %s", path, v)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// sqlArgvViolations parses src and returns its sql argv problems: an argv
// list (call arguments or a composite literal) holding the literal "sql" is
// a dolt argv when it also holds "dolt" or "--no-tls", and a bd argv
// otherwise. A bd argv is a violation; a dolt argv is one when the file also
// carries SQL text that reads a bd table.
func sqlArgvViolations(t *testing.T, path string, src []byte) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), path, src, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	var out []string
	doltArgv := false
	reads := ""
	ast.Inspect(f, func(n ast.Node) bool {
		var elems []ast.Expr
		switch n := n.(type) {
		case *ast.CallExpr:
			elems = n.Args
		case *ast.CompositeLit:
			elems = n.Elts
		case *ast.BasicLit:
			if n.Kind == token.STRING && reads == "" {
				if s, err := strconv.Unquote(n.Value); err == nil {
					reads = strings.TrimSpace(bdTableRead.FindString(s))
				}
			}
			return true
		default:
			return true
		}
		words := map[string]bool{}
		for _, e := range elems {
			if lit, ok := e.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if s, err := strconv.Unquote(lit.Value); err == nil {
					words[s] = true
				}
			}
		}
		switch {
		case !words["sql"]:
		case words["dolt"] || words["--no-tls"]:
			doltArgv = true
		default:
			out = append(out, "builds a bd sql argv; take it from a beadsql Query's BdArgs")
		}
		return true
	})
	if doltArgv && reads != "" {
		out = append(out, fmt.Sprintf("sends dolt sql and carries SQL reading a bd table (%s); declare the read in beadsql and pass Query.Inline", reads))
	}
	return out
}

func TestSqlArgvViolations(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, src string
		want      int
	}{
		{"bd argv", `package p; func f(run func(...string)) { run("sql", "--json", "SELECT 1") }`, 1},
		{"bd argv slice", `package p; var args = []string{"sql", "--json", q}`, 1},
		{"dolt argv", `package p; var args = []string{"--host", h, "--no-tls", "sql"}`, 0},
		{"dolt bd read", "package p; var q = \"SELECT COUNT(*) FROM issues\"; func f() { exec.Command(\"dolt\", \"sql\", \"-q\", q) }", 1},
		{"not argv", `package p; func f(a string) bool { switch a { case "sql": return true }; return a == "sql" }`, 0},
	} {
		if got := sqlArgvViolations(t, tc.name+".go", []byte(tc.src)); len(got) != tc.want {
			t.Errorf("%s: violations = %q, want %d", tc.name, got, tc.want)
		}
	}
}

func TestBdTableReadPattern(t *testing.T) {
	t.Parallel()
	for _, q := range []string{
		"SELECT COUNT(*) FROM issues",
		"SELECT id FROM wisps w LEFT JOIN wisp_labels l ON w.id = l.issue_id",
		"SELECT seq FROM bd_events_journal WHERE seq > 5",
		"SELECT next_seq FROM bd_events_seq WHERE id = 0",
		"SELECT created_at FROM `%s`.issues WHERE id = ?",
		"SELECT issue_id FROM dependencies WHERE issue_id = ?",
		"(SELECT issue_id FROM labels)",
	} {
		if !bdTableRead.MatchString(q) {
			t.Errorf("pattern misses %q", q)
		}
	}
	for _, q := range []string{
		"SELECT commit_hash FROM `hq`.dolt_log",
		"SHOW DATABASES",
		"read from issues_cache",
		"SELECT * FROM wl_wanted",
	} {
		if bdTableRead.MatchString(q) {
			t.Errorf("pattern flags %q", q)
		}
	}
}

// queryConstructorFiles hold the exported constructors that return a Query.
var queryConstructorFiles = []string{"statements.go", "events.go"}

// catalogFile holds catalogExemplars, the one place a constructor is cataloged.
const catalogFile = "catalog.go"

// TestEveryQueryConstructorHasACatalogExemplar fails when an exported function
// in statements.go or events.go returns a Query and no call in catalogExemplars
// builds it, so a constructor added later cannot reach the gateway until it is
// cataloged.
func TestEveryQueryConstructorHasACatalogExemplar(t *testing.T) {
	t.Parallel()
	exemplared := map[string]bool{}
	for _, decl := range parseFuncDecls(t, catalogFile) {
		if decl.Name.Name != "catalogExemplars" {
			continue
		}
		ast.Inspect(decl.Body, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok {
					exemplared[id.Name] = true
				}
			}
			return true
		})
	}
	constructors := 0
	for _, path := range queryConstructorFiles {
		for _, decl := range parseFuncDecls(t, path) {
			if decl.Recv != nil || !decl.Name.IsExported() || !returnsQuery(decl) {
				continue
			}
			constructors++
			if !exemplared[decl.Name.Name] {
				t.Errorf("%s: %s returns a Query and has no exemplar in catalogExemplars (%s)", path, decl.Name.Name, catalogFile)
			}
		}
	}
	if constructors == 0 {
		t.Fatal("found no exported Query constructor in statements.go or events.go; the guard would pass with nothing to check")
	}
}

// TestNoCutSizePageRead: statements.go no longer declares the cut-size events
// page read, BackupEventsPageCutSizes (gt-xx3wqq), while BackupEventsPageSizes
// stays. It fails on the tree that still declares the cut-size read.
func TestNoCutSizePageRead(t *testing.T) {
	t.Parallel()
	foundSizes := false
	for _, decl := range parseFuncDecls(t, "statements.go") {
		switch decl.Name.Name {
		case "BackupEventsPageCutSizes":
			t.Error("statements.go still declares BackupEventsPageCutSizes")
		case "BackupEventsPageSizes":
			foundSizes = true
		}
	}
	if !foundSizes {
		t.Error("statements.go declares no BackupEventsPageSizes; the guard checked nothing")
	}
}

// parseFuncDecls returns the top-level function declarations of the Go file at path.
func parseFuncDecls(t *testing.T, path string) []*ast.FuncDecl {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	var decls []*ast.FuncDecl
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok {
			decls = append(decls, fd)
		}
	}
	return decls
}

// returnsQuery reports whether decl's only result is the type Query.
func returnsQuery(decl *ast.FuncDecl) bool {
	if decl.Type.Results == nil || len(decl.Type.Results.List) != 1 {
		return false
	}
	id, ok := decl.Type.Results.List[0].Type.(*ast.Ident)
	return ok && id.Name == "Query"
}
