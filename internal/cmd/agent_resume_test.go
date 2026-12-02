package cmd

import (
	"go/ast"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/agentpause"
	"github.com/steveyegge/gastown/internal/testutil/gosrc"
	"github.com/steveyegge/gastown/internal/testutil/modroot"
)

// TestAgentBeadRetireResumeNoMarker: a seat with no pause marker is reported
// as not paused; no bead mirror is consulted (TestAgentBeadRetireResumeCallsNoBead
// pins the bead calls).
func TestAgentBeadRetireResumeNoMarker(t *testing.T) {
	t.Parallel()
	target, err := parseAgentAddr(cmdTestRegistry(), "gastown/crew/operator")
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := resumeAgent(&out, t.TempDir(), target); err != nil {
		t.Fatalf("resumeAgent: %v", err)
	}
	if !strings.Contains(out.String(), "is not paused") {
		t.Errorf("output = %q, want the not-paused notice", out.String())
	}
}

// TestAgentBeadRetireResumeNoBead: resume of a paused seat removes the marker
// and prints "resumed", even when the marker captured a prior state to restore.
// Its signature carries no agent-bead state; TestAgentBeadRetireResumeCallsNoBead
// pins that its body makes no agent-bead call.
func TestAgentBeadRetireResumeNoBead(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	target, err := parseAgentAddr(cmdTestRegistry(), "gastown/flint")
	if err != nil {
		t.Fatal(err)
	}
	role, name := target.roleAndName()
	if err := agentpause.Pause(town, target.Rig, role, name, "hold", "human", "working"); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := resumeAgent(&out, town, target); err != nil {
		t.Fatalf("resumeAgent: %v", err)
	}
	if paused, _, _ := agentpause.IsPaused(town, target.Rig, role, name); paused {
		t.Error("pause marker still present after resume")
	}
	if !strings.Contains(out.String(), "resumed") {
		t.Errorf("output = %q, want the resumed notice", out.String())
	}
}

// TestAgentBeadRetireResumeCallsNoBead scans resumeAgent's body and fails if
// it calls the beads package or an agent_state mirror. The behavioral tests
// above cannot see a call resume makes through the real client, so this guard
// pins that none can be re-added (the bead is display-only, gt-ahik).
func TestAgentBeadRetireResumeCallsNoBead(t *testing.T) {
	t.Parallel()
	repoRoot := modroot.Root(t)
	file, err := gosrc.For(repoRoot).Parse(filepath.Join(repoRoot, "internal", "cmd", "agent_pause.go"), 0)
	if err != nil {
		t.Fatalf("parse agent_pause.go: %v", err)
	}
	var resume *ast.FuncDecl
	ast.Inspect(file, func(n ast.Node) bool {
		if fn, ok := n.(*ast.FuncDecl); ok && fn.Name.Name == "resumeAgent" {
			resume = fn
		}
		return true
	})
	if resume == nil {
		t.Fatal("resumeAgent not found in agent_pause.go")
	}
	var calls []string
	ast.Inspect(resume.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if id, ok := sel.X.(*ast.Ident); ok && (id.Name == "beads" || id.Name == "states") {
			calls = append(calls, id.Name+"."+sel.Sel.Name)
		}
		return true
	})
	if len(calls) > 0 {
		t.Errorf("resumeAgent calls %s; resume must not touch the agent bead", strings.Join(calls, ", "))
	}
}
