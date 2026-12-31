package jev

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestNoClientShadowCheckOrLedgerWriterIsDeclared holds that this package keeps
// only the readers of Jev's records: no non-test file declares the retired
// client constructor, shadow check or ledger writer option. It reads the sources
// with go/parser, so the check does not depend on the package compiling.
func TestNoClientShadowCheckOrLedgerWriterIsDeclared(t *testing.T) {
	t.Parallel()
	retired := []string{"NewClient", "WaitShadowChecks", "WithLedger"}

	entries, err := os.ReadDir(".")
	require.NoError(t, err)
	fset := token.NewFileSet()
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		require.NoError(t, err, name)
		for _, decl := range f.Decls {
			for _, declared := range declaredNames(decl) {
				assert.NotContains(t, retired, declared, "%s declares %s", name, declared)
			}
		}
	}
}

// declaredNames lists the package-level names a declaration introduces. A
// method is not one: its name is scoped to its receiver type.
func declaredNames(decl ast.Decl) []string {
	switch d := decl.(type) {
	case *ast.FuncDecl:
		if d.Recv == nil {
			return []string{d.Name.Name}
		}
	case *ast.GenDecl:
		var names []string
		for _, spec := range d.Specs {
			switch s := spec.(type) {
			case *ast.TypeSpec:
				names = append(names, s.Name.Name)
			case *ast.ValueSpec:
				for _, n := range s.Names {
					names = append(names, n.Name)
				}
			}
		}
		return names
	}
	return nil
}
