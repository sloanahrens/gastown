package templates_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
)

// TestNoPriorDoltServerVersion pins the squash lab to the town server's one
// Dolt version: no name images.go declares carries PriorVersion, the temporary
// exception that let an image not yet rebuilt run the lab (gt-ezgu33).
func TestNoPriorDoltServerVersion(t *testing.T) {
	t.Parallel()

	src, err := os.ReadFile("images.go")
	if err != nil {
		t.Fatalf("reading images.go: %v", err)
	}
	file, err := parser.ParseFile(token.NewFileSet(), "images.go", src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parsing images.go: %v", err)
	}
	var offenders []string
	ast.Inspect(file, func(n ast.Node) bool {
		switch d := n.(type) {
		case *ast.ValueSpec:
			for _, name := range d.Names {
				if strings.Contains(name.Name, "PriorVersion") {
					offenders = append(offenders, name.Name)
				}
			}
		case *ast.TypeSpec:
			if strings.Contains(d.Name.Name, "PriorVersion") {
				offenders = append(offenders, d.Name.Name)
			}
		case *ast.FuncDecl:
			if d.Recv == nil && strings.Contains(d.Name.Name, "PriorVersion") {
				offenders = append(offenders, d.Name.Name)
			}
		}
		return true
	})
	if len(offenders) > 0 {
		t.Fatalf("images.go declares prior-version names: %s", strings.Join(offenders, ", "))
	}
}
