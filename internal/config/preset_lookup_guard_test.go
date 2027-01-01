package config

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// allowedPresetLookups names the only call sites outside internal/config that
// may look a preset up by name — GetAgentPresetByName, or Preset on an
// AgentRegistry from LoadAgentRegistryFor: each passes a built-in/registry or
// already-resolved harness name, never a custom agent name. Key: file
// (relative to the repository root) + "#" + enclosing function. Anything else
// must use ResolveAgentPreset.
var allowedPresetLookups = map[string]bool{
	"internal/cmd/config.go#configAgentList": true,
	// configAgentGet checks town custom agents before this built-in lookup.
	"internal/cmd/config.go#configAgentGet":    true,
	"internal/crew/manager.go#buildResumeArgs": true,
	"internal/crew/manager.go#launchSession":   true,
	// ensureAgentReady wants the readiness settings of a registry preset; an
	// agent defined only in settings/config.json deliberately falls back to a
	// fixed delay.
	"internal/cmd/sling_helpers.go#ensureAgentReady": true,
	// Looks up the built-in claude preset by its constant.
	"internal/cmd/sling_helpers.go#shouldAcceptPermissionWarning": true,
}

// presetLookupFuncs are the selector names TestNoAgentNamePresetLookups
// treats as a lookup by agent name.
var presetLookupFuncs = map[string]bool{
	"GetAgentPresetByName": true,
	"GetAgentPreset":       true,
	"Preset":               true,
}

func TestNoAgentNamePresetLookups(t *testing.T) {
	t.Parallel()
	sites, err := presetLookupSites(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	var bad []string
	for _, s := range sites {
		seen[s.key] = true
		if !allowedPresetLookups[s.key] {
			bad = append(bad, s.key+" ("+s.pos+")")
		}
	}
	for key := range allowedPresetLookups {
		if !seen[key] {
			t.Errorf("allowedPresetLookups entry %q matches no call; remove it so it cannot silently allow a future lookup", key)
		}
	}
	for _, b := range bad {
		t.Errorf("preset looked up by name with a possibly custom agent name at %s; use ResolveAgentPreset (claude-9a8), or add to allowedPresetLookups if the name is always a harness name", b)
	}
}

// presetLookupSite is one preset lookup call site: its file relative to the
// repository root plus the enclosing function, and the call's position.
type presetLookupSite struct {
	key string
	pos string
}

// walkInternalAndCmd calls visit for each non-test Go file under root's internal
// and cmd trees, skipping internal/config when set. A missing directory is an error.
func walkInternalAndCmd(root string, skipConfig bool, visit func(path, rel string) error) error {
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if d.IsDir() {
				if skipConfig && rel == "internal/config" {
					return fs.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			return visit(path, rel)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// presetLookupSites returns every preset lookup call under root's internal and cmd trees.
func presetLookupSites(root string) ([]presetLookupSite, error) {
	var sites []presetLookupSite
	fset := token.NewFileSet()
	err := walkInternalAndCmd(root, true, func(path, rel string) error {
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			ast.Inspect(fn, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || !presetLookupFuncs[sel.Sel.Name] {
					return true
				}
				sites = append(sites, presetLookupSite{
					key: rel + "#" + fn.Name.Name,
					pos: fset.Position(call.Pos()).String(),
				})
				return true
			})
		}
		return nil
	})
	return sites, err
}

// guardTree returns a temp tree with internal/ and, when cmdSource is set, cmd/x/main.go.
func guardTree(t *testing.T, cmdSource string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "internal"), 0o755); err != nil {
		t.Fatal(err)
	}
	if cmdSource != "" {
		path := filepath.Join(root, "cmd", "x", "main.go")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(cmdSource), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// TestPresetLookupScanReportsAPlantedCallUnderCmd: a cmd/ lookup is reported, and a tree without cmd is an error.
func TestPresetLookupScanReportsAPlantedCallUnderCmd(t *testing.T) {
	t.Parallel()
	sites, err := presetLookupSites(guardTree(t, "package main\n\nfunc run(r Registry) { r.GetAgentPresetByName(\"claude\") }\n"))
	if err != nil {
		t.Fatalf("presetLookupSites: %v", err)
	}
	if len(sites) != 1 || sites[0].key != "cmd/x/main.go#run" {
		t.Errorf("sites = %v, want one at cmd/x/main.go#run", sites)
	}
	if _, err := presetLookupSites(guardTree(t, "")); err == nil {
		t.Fatal("presetLookupSites returned no error for a tree without cmd")
	}
}
