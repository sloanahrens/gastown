package cmd

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/testutil/modroot"
)

// Invariant: gt up starts its services and clears no agent's DND. Clearing goes
// through a package-local DND helper or the notification-level write, so package
// cmd names neither. The scan covers every non-test source of the package so a
// helper reintroduced in a sibling file cannot escape it.

const beadsPackagePath = "github.com/steveyegge/gastown/internal/beads"

// notificationWrite is the notification-level API that clears an agent's DND.
// The read (GetAgentNotificationLevel) is not flagged: plain gt status reads it
// to display DND.
const notificationWrite = "UpdateAgentNotificationLevel"

// scanDNDCalls parses one Go source and returns every reference to a retired DND
// helper or to the notification-level write, resolving a qualifier through the
// file's imports so an aliased call is found. A parse error is returned, never
// read as a clean file.
func scanDNDCalls(src []byte) ([]string, error) {
	file, err := parser.ParseFile(token.NewFileSet(), "source.go", src, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	// The package-local helpers that cleared an agent's DND.
	retired := []string{"disableCurrentAgentDND", "disableAgentDND", "reportDNDReset"}
	imports := map[string]string{}
	for _, imp := range file.Imports {
		p := strings.Trim(imp.Path.Value, "\"`")
		name := path.Base(p)
		if imp.Name != nil {
			name = imp.Name.Name
		}
		imports[name] = p
	}
	var found []string
	ast.Inspect(file, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.Ident:
			if slices.Contains(retired, x.Name) {
				found = append(found, x.Name)
			}
		case *ast.SelectorExpr:
			id, ok := x.X.(*ast.Ident)
			if x.Sel.Name != notificationWrite || !ok {
				return true
			}
			// Another package's identically named function is not the beads one; a
			// qualifier that is no import at all stays suspect.
			if p, isImport := imports[id.Name]; !isImport || p == beadsPackagePath {
				found = append(found, x.Sel.Name)
			}
		}
		return true
	})
	return found, nil
}

// TestAgentBeadRetireUpScanFindsDND drives every branch of scanDNDCalls with
// in-test sources: each retired helper, the notification write reached through a
// helper and an import alias, a clean read, and a parse error.
func TestAgentBeadRetireUpScanFindsDND(t *testing.T) {
	t.Parallel()
	const imp = "import b \"" + beadsPackagePath + "\"\n"
	cases := []struct {
		name    string
		src     string
		want    []string
		wantErr bool
	}{
		{
			name: "each retired helper",
			src: "package cmd\n\nfunc start() {\n\tdisableAgentDND()\n" +
				"\tdisableCurrentAgentDND()\n\treportDNDReset()\n}\n",
			want: []string{"disableAgentDND", "disableCurrentAgentDND", "reportDNDReset"},
		},
		{
			name: "notification write through a helper and an import alias",
			src: "package cmd\n\n" + imp + "\nfunc resetDND(c b.Client, id string) error {\n" +
				"\treturn b.UpdateAgentNotificationLevel(c, id, \"normal\")\n}\n",
			want: []string{notificationWrite},
		},
		{
			name: "clean source reads the level without a write",
			src: "package cmd\n\n" + imp + "\nfunc read(c b.Client, id string) (string, error) {\n" +
				"\treturn b.GetAgentNotificationLevel(c, id)\n}\n",
		},
		{name: "unparseable source is an error", src: "package cmd\n\nfunc broken( {\n", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := scanDNDCalls([]byte(tc.src))
			if tc.wantErr {
				if err == nil {
					t.Fatalf("scan accepted unparseable source and found %v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("scan: %v", err)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("scan found %v; want %v", got, tc.want)
			}
		})
	}
}

// TestAgentBeadRetireUpNoDND scans every non-test source of package cmd for a
// DND clear and pins gt up's service-start order.
func TestAgentBeadRetireUpNoDND(t *testing.T) {
	t.Parallel()
	cmdDir := filepath.Join(modroot.Root(t), "internal", "cmd")
	entries, err := os.ReadDir(cmdDir)
	if err != nil {
		t.Fatalf("read %s: %v", cmdDir, err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(filepath.Join(cmdDir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		found, err := scanDNDCalls(src)
		if err != nil {
			t.Fatalf("scan %s: %v", name, err)
		}
		if len(found) > 0 {
			t.Errorf("%s names %s; gt up must not clear an agent's DND", name, strings.Join(found, ", "))
		}
	}

	file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(cmdDir, "up.go"), nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse up.go: %v", err)
	}
	var runUp *ast.FuncDecl
	ast.Inspect(file, func(n ast.Node) bool {
		if fn, ok := n.(*ast.FuncDecl); ok && fn.Name.Name == "runUp" {
			runUp = fn
		}
		return true
	})
	if runUp == nil {
		t.Fatal("runUp not found in up.go")
	}
	want := []string{"syncUpFormulas", "doltserver.Start", "ensureDaemon", "startCrewFromSettings", "startPolecatsWithWork"}
	var got []string
	ast.Inspect(runUp.Body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			name := ""
			switch fn := call.Fun.(type) {
			case *ast.Ident:
				name = fn.Name
			case *ast.SelectorExpr:
				if id, ok := fn.X.(*ast.Ident); ok {
					name = id.Name + "." + fn.Sel.Name
				}
			}
			if slices.Contains(want, name) {
				got = append(got, name)
			}
		}
		return true
	})
	if !slices.Equal(got, want) {
		t.Errorf("runUp starts services in %v; want %v", got, want)
	}
}
