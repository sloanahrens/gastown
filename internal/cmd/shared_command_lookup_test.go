package cmd

import (
	"bytes"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/testutil"
	"github.com/steveyegge/gastown/internal/testutil/gosrc"
)

// sharedCmdLookups reports each call X.Find( or X.Traverse( in src where X
// is an identifier spelled like a name in names, so it matches by name and a
// local variable sharing a name in names is reported too. It refuses an empty
// name set. A nil src reads the file named name; non-nil src is parsed as source.
func sharedCmdLookups(name string, src []byte, names map[string]bool) ([]string, error) {
	if len(names) == 0 {
		return nil, errors.New("no package-level var ending in Cmd found")
	}
	fset := token.NewFileSet()
	// A nil []byte boxed in any is not a nil any: the parser would parse an
	// empty source instead of reading name.
	var source any
	if src != nil {
		source = src
	}
	file, err := parser.ParseFile(fset, name, source, 0)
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

// sharedCmdNames returns the package-level vars whose names end in Cmd, across
// files. It is an error when there are none: the scan would then match nothing
// and pass.
func sharedCmdNames(files []*ast.File) (map[string]bool, error) {
	names := map[string]bool{}
	for _, file := range files {
		for n, obj := range file.Scope.Objects {
			if obj.Kind == ast.Var && strings.HasSuffix(n, "Cmd") {
				names[n] = true
			}
		}
	}
	if len(names) == 0 {
		return nil, errors.New("no package-level var ending in Cmd found")
	}
	return names, nil
}

// TestNoTestLooksUpASharedCommandWithFind fails when a test calls Find or
// Traverse on a package-level command var the whole package shares: cobra
// records the name on that command, a write parallel tests race on (gt-06ysvi).
func TestNoTestLooksUpASharedCommandWithFind(t *testing.T) {
	t.Parallel()
	tree := gosrc.For(".")
	entries, err := tree.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var files []*ast.File
	var tests []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") {
			continue
		}
		file, err := tree.Parse(name, 0)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if strings.HasSuffix(name, "_test.go") {
			tests = append(tests, name)
		}
		files = append(files, file)
	}
	names, err := sharedCmdNames(files)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range tests {
		src, err := tree.Source(name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		// A file that never names either lookup cannot hold a report. A file
		// holding one is parsed again by sharedCmdLookups, which keeps its own
		// signature.
		if !bytes.Contains(src, []byte("Find(")) && !bytes.Contains(src, []byte("Traverse(")) {
			continue
		}
		reports, err := sharedCmdLookups(name, src, names)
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

// TestSharedCmdNames checks the refusal of sharedCmdNames: a package with no
// command var name is an error, so the lookup scan cannot pass by matching
// nothing.
func TestSharedCmdNames(t *testing.T) {
	t.Parallel()
	parse := func(t *testing.T, src string) *ast.File {
		t.Helper()
		file, err := parser.ParseFile(token.NewFileSet(), "x.go", src, 0)
		if err != nil {
			t.Fatal(err)
		}
		return file
	}
	tests := []struct {
		name    string
		files   []*ast.File
		want    map[string]bool
		wantErr bool
	}{
		{name: "no files", wantErr: true},
		{name: "no var ending in Cmd", files: []*ast.File{parse(t, "package cmd\nvar sharedName = 1\n")}, wantErr: true},
		{name: "a var ending in Cmd", files: []*ast.File{parse(t, "package cmd\nvar sharedCmd = newCmd()\n")}, want: map[string]bool{"sharedCmd": true}},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := sharedCmdNames(tt.files)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, want error %v", err, tt.wantErr)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("names = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestSharedCmdLookupsReadsTheFileWhenSrcIsNil checks the nil-src contract:
// the named file is read, not parsed as empty source.
func TestSharedCmdLookupsReadsTheFileWhenSrcIsNil(t *testing.T) {
	t.Parallel()
	path := filepath.Join(testutil.PrivateTempDir(t), "x_test.go")
	if err := os.WriteFile(path, []byte("package cmd\nfunc f() {\n\tsharedCmd.Find(nil)\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	reports, err := sharedCmdLookups(path, nil, map[string]bool{"sharedCmd": true})
	if err != nil {
		t.Fatal(err)
	}
	if len(reports) != 1 || !strings.Contains(reports[0], "sharedCmd.Find") {
		t.Errorf("reports = %v, want one sharedCmd.Find", reports)
	}
}
