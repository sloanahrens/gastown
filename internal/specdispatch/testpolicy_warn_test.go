package specdispatch

import (
	"strings"
	"testing"
)

// testPolicyWarnings warns once for a Go file in an excused package, and for nothing else.
func TestTestPolicyWarnings(t *testing.T) {
	t.Parallel()
	const dir = "internal/devops/units"
	exempt := &TargetTree{ExemptByName: map[string]bool{dir: true}}
	tests := []struct {
		name, constraints string
		tree              *TargetTree
		warns             bool
	}{
		{"warns", "Edit " + dir + "/a_test.go and " + dir + "/b_test.go.", exempt, true},
		{"path outside ExemptByName", "Edit internal/other/a_test.go.", exempt, false},
		{"non-Go path", "Edit " + dir + "/fixture.json.", exempt, false},
		{"reference-only path", "See " + dir + "/a_test.go for the shape.", exempt, false},
		{"Constraints holding excused", "Edit " + dir + "/a_test.go. Older tests are excused.", exempt, false},
		{"nil tree", "Edit " + dir + "/a_test.go.", nil, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := testPolicyWarnings(tc.constraints, tc.tree)
			if tc.warns && (len(got) != 1 || strings.Count(got[0], dir) != 1) || !tc.warns && got != nil {
				t.Errorf("testPolicyWarnings = %q, want warns=%t", got, tc.warns)
			}
		})
	}
}

// A bead that edits a Go file in an excused package keeps its route and gains the one line.
func TestTestPolicyLintRowLeavesTheRouteAlone(t *testing.T) {
	t.Parallel()
	const file = "internal/devops/units/a_test.go"
	s := gateCoversSpec("Edit "+file+".", "make gate", file)
	plain := Lint(s, defaultTemplate())
	s.Target.ExemptByName = map[string]bool{"internal/devops/units": true}
	excused := Lint(s, defaultTemplate())
	if excused.Route != plain.Route || len(excused.Warnings) != len(plain.Warnings)+1 || !strings.Contains(strings.Join(excused.Warnings, "\n"), "tests here are excused by name") {
		t.Errorf("Route = %s, Warnings = %q; want route %s and one excused-tests line added to %q", excused.Route, excused.Warnings, plain.Route, plain.Warnings)
	}
}
