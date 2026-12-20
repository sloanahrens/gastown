package templates

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The bd shim answers tracker rigs in JSON only, so every bd read a role
// template or the done body teaches must carry --json (gt-o2thmo).
func TestAgentTemplatesTeachJSONForBeadReads(t *testing.T) {
	t.Parallel()
	tmpl, err := New()
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	data := RoleData{
		Role: "polecat", RigName: "myrig", TownRoot: "/test/town", TownName: "town",
		WorkDir: "/test/town/myrig/polecats/TestCat", DefaultBranch: "main", Polecat: "TestCat",
	}
	polecat, err := tmpl.RenderRole("polecat", data)
	if err != nil {
		t.Fatalf("RenderRole(polecat) error = %v", err)
	}
	crewData := data
	crewData.Role = "crew"
	crew, err := tmpl.RenderRole("crew", crewData)
	if err != nil {
		t.Fatalf("RenderRole(crew) error = %v", err)
	}
	doneBody, err := os.ReadFile(filepath.Join("commands", "bodies", "done.md"))
	if err != nil {
		t.Fatalf("ReadFile(done.md) error = %v", err)
	}
	for _, tc := range []struct{ name, text string }{
		{"polecat role template", polecat},
		{"crew role template", crew},
		{"done command body", string(doneBody)},
	} {
		for i, line := range strings.Split(tc.text, "\n") {
			for _, cmd := range []string{"bd show", "bd list", "bd ready"} {
				if strings.Contains(line, cmd) && !strings.Contains(line, "--json") {
					t.Errorf("%s line %d has %q without --json: %s", tc.name, i+1, cmd, line)
				}
			}
		}
	}
}
