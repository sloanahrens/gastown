package specdispatch

import (
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/revertwaiver"
)

// TestRemovalWarning runs Lint, the call site, so dropping the call reddens the rows that want a line.
func TestRemovalWarning(t *testing.T) {
	t.Parallel()
	mirror := targetOf("README.md", "deploy/daemon/town-state.yaml")
	tests := []struct {
		name, goal, missing string
		unlabeled           bool
		tree                *TargetTree
	}{
		{name: "none named", goal: "Remove README.md.", tree: mirror, missing: "test bod, pod-engine.md, town-state.yaml"},
		{name: "test body named", goal: "Remove README.md. An edited TEST BODY must fail without the change.", tree: mirror, missing: "pod-engine.md, town-state.yaml"},
		{name: "pod-engine named", goal: "Remove README.md. The runner leaves docs/design/pod-engine.md.", tree: mirror, missing: "test bod, town-state.yaml"},
		{name: "town-state named", goal: "Remove README.md. Manifest.go is mirrored in deploy/daemon/town-state.yaml.", tree: mirror, missing: "test bod, pod-engine.md"},
		{name: "all three named", goal: "Remove README.md. Test bodies must fail, docs/design/pod-engine.md loses its rows, deploy/daemon/town-state.yaml mirrors manifest.go.", tree: mirror},
		{name: "no deletes-by-spec label", goal: "Remove README.md.", unlabeled: true, tree: mirror},
		{name: "nil tree", goal: "Remove README.md."},
		{name: "tree without the mirror", goal: "Remove README.md.", tree: targetOf("README.md")},
	}
	for _, tc := range tests {
		s := specNaming(t, tc.goal, "Delete README.md.")
		s.Labels = []string{revertwaiver.Label}
		if tc.unlabeled {
			s.Labels = nil
		}
		s.Target = tc.tree
		warnings := strings.Join(Lint(s, defaultTemplate()).Warnings, "\n")
		if tc.missing == "" && strings.Contains(warnings, "a removal bead says nothing of ") {
			t.Errorf("%s: warnings = %q, want no removal line", tc.name, warnings)
		}
		if tc.missing != "" && !strings.Contains(warnings, "a removal bead says nothing of "+tc.missing+":") {
			t.Errorf("%s: warnings = %q, want a removal line naming exactly %q", tc.name, warnings, tc.missing)
		}
	}
}

// TestRemovalWarningLeavesTheRouteAlone pins that the warning is advice: same route, one line added.
func TestRemovalWarningLeavesTheRouteAlone(t *testing.T) {
	t.Parallel()
	s := specNaming(t, "Remove README.md.", "Delete README.md.")
	s.Labels = []string{revertwaiver.Label}
	s.Target = targetOf("README.md", "deploy/daemon/town-state.yaml")
	warned := Lint(s, defaultTemplate())
	s.Target = targetOf("README.md")
	plain := Lint(s, defaultTemplate())
	if warned.Route != plain.Route || len(warned.Warnings) != len(plain.Warnings)+1 {
		t.Fatalf("Route = %s, Warnings = %q; want route %s and the one removal line added to %q", warned.Route, warned.Warnings, plain.Route, plain.Warnings)
	}
}
