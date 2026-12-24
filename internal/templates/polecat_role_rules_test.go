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
