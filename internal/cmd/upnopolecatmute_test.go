package cmd

import (
	"go/ast"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/testutil/gosrc"
	"github.com/steveyegge/gastown/internal/testutil/modroot"
)

// This file held TestUpNoPolecatMute and TestUpNoPolecatMuteOtherRole for the
// polecat-mute ruling (gt-osmzv7). The overseer ruling of 2026-12-02 retires
// the DND reset from gt up for every role, so the functions those tests drove
// are gone; TestAgentBeadRetireUpNoDND pins the replacement.

// TestAgentBeadRetireUpNoDND: gt up calls no notification-level method and
// starts its services in the same order. runUp has no seam for such a call, so
// the pin is a source scan of up.go, which found disableCurrentAgentDND and
// disableAgentDND before this bead (overseer ruling 2026-12-02: gt up clears no
// DND for any role).
func TestAgentBeadRetireUpNoDND(t *testing.T) {
	t.Parallel()
	repoRoot := modroot.Root(t)
	file, err := gosrc.For(repoRoot).Parse(filepath.Join(repoRoot, "internal", "cmd", "up.go"), 0)
	if err != nil {
		t.Fatalf("parse up.go: %v", err)
	}
	retired := []string{"disableCurrentAgentDND", "disableAgentDND", "GetAgentNotificationLevel", "UpdateAgentNotificationLevel", "NotificationLevel", "reportDNDReset"}
	var found []string
	ast.Inspect(file, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && slices.Contains(retired, id.Name) {
			found = append(found, id.Name)
		}
		return true
	})
	if len(found) > 0 {
		t.Errorf("up.go still names %s; gt up must reach no notification-level method", strings.Join(found, ", "))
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
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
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
		return true
	})
	if !slices.Equal(got, want) {
		t.Errorf("runUp starts services in %v; want %v", got, want)
	}
}
