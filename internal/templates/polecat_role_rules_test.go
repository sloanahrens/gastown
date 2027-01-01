package templates

import (
	"strings"
	"testing"
)

// gt-mxd3gd: the polecat role must match the seat rules: discovered work is
// reported with `gt done --finding` (never filed as a bead), a seat never
// pushes main, and nothing hooks mail.
func TestPolecatRoleTextMatchesSeatRules(t *testing.T) {
	t.Parallel()
	tmpl, err := New()
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	role, err := tmpl.RenderRole("polecat", RoleData{
		Role: "polecat", RigName: "myrig", TownRoot: "/test/town", TownName: "town",
		WorkDir: "/test/town/myrig/polecats/TestCat", DefaultBranch: "main", Polecat: "TestCat",
	})
	if err != nil {
		t.Fatalf("RenderRole() error = %v", err)
	}
	for _, forbidden := range []string{
		"push directly to main",
		"file discovered issues",
		"desire-path",
		"Hookable Mail",
	} {
		if strings.Contains(role, forbidden) {
			t.Errorf("polecat role still contains %q", forbidden)
		}
	}
	for _, want := range []string{"Discovered work is reported with", "done --finding"} {
		if !strings.Contains(role, want) {
			t.Errorf("polecat role lacks %q; discovered work must be reported with gt done --finding", want)
		}
	}
}

// gt-0ct860: a seat is not sent to a formula checklist it never gets. Its steps
// are not in TASK.md, so the role must name neither the formula nor a checklist
// to follow, on the landing path or the fork-backed path.
func TestPolecatRoleSendsNoSeatToAFormulaChecklist(t *testing.T) {
	t.Parallel()
	tmpl, err := New()
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	for _, tc := range []struct {
		name string
		fork bool
	}{{"landing rig", false}, {"fork-backed rig", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			role, err := tmpl.RenderRole("polecat", RoleData{
				Role: "polecat", RigName: "myrig", TownRoot: "/test/town", TownName: "town",
				WorkDir: "/test/town/myrig/polecats/TestCat", DefaultBranch: "main", Polecat: "TestCat",
				IsForkRig: tc.fork, UpstreamURL: "https://example.com/upstream/repo.git",
			})
			if err != nil {
				t.Fatalf("RenderRole() error = %v", err)
			}
			for _, forbidden := range []string{"mol-polecat-work", "formula checklist", "Formula", "shown inline"} {
				if strings.Contains(role, forbidden) {
					t.Errorf("polecat role holds %q; a seat's task is in TASK.md, not a formula checklist", forbidden)
				}
			}
			if !strings.Contains(role, "TASK.md") {
				t.Error("polecat role lacks TASK.md, the seat's task source")
			}
		})
	}
}
