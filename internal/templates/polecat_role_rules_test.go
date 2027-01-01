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

// propulsionSection returns the rendered Startup Protocol section, from its
// heading to the next level-two heading, or "" when the heading is absent.
func propulsionSection(role string) string {
	start := strings.Index(role, "## Startup Protocol: Propulsion")
	if start < 0 {
		return ""
	}
	rest := role[start:]
	if end := strings.Index(rest, "\n## "); end >= 0 {
		return rest[:end]
	}
	return rest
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
			section := propulsionSection(role)
			if section == "" {
				t.Fatal("polecat role lacks the Startup Protocol: Propulsion section")
			}
			if tc.fork {
				if !strings.Contains(section, "PR/no-merge cleanup path") {
					t.Error("fork-backed startup lacks the PR/no-merge cleanup path")
				}
				if strings.Contains(section, "run `gt done`") {
					t.Error("fork-backed startup tells the seat to run `gt done`")
				}
			} else {
				if !strings.Contains(section, "run `gt done`") {
					t.Error("landing-rig startup lacks run `gt done`")
				}
				if strings.Contains(section, "PR/no-merge") {
					t.Error("landing-rig startup names the PR/no-merge path")
				}
			}
			if !strings.Contains(role, "TASK.md IS your assignment") {
				t.Error("polecat role lacks `TASK.md IS your assignment`, the task source in Theory of Operation")
			}
		})
	}
}
