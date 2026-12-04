package beads_test

import (
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/testutil/gosrc"
	"github.com/steveyegge/gastown/internal/testutil/modroot"
)

// These tests run the agent-bead helpers over beadsfake, the way any Client
// runs them now that they are free functions over beads.Client (gt-7iwy0.4.6).
// The helpers are exported from package beads, so the tests live in the
// external test package to import the fake without an import cycle.

// findAgentBeads creates the durable agent bead id and returns it.
func findAgentBeads(t *testing.T, c beads.Client, id string, fields *beads.AgentFields) *beads.Issue {
	t.Helper()
	issue, err := c.Create(beads.CreateOptions{
		ID:          id,
		Title:       id,
		Description: beads.FormatAgentDescription(id, fields),
		Labels:      []string{"gt:agent"},
		Priority:    -1,
	})
	if err != nil {
		t.Fatalf("creating agent bead %s: %v", id, err)
	}
	return issue
}

// TestAgentNotificationLevelOverClient covers the DND level read: the default
// a bead with no level answers, and a missing bead answering the same default.
func TestAgentNotificationLevelOverClient(t *testing.T) {
	t.Parallel()
	c := beadsfake.New()

	const id = "gt-gastown-polecat-toast"
	findAgentBeads(t, c, id, &beads.AgentFields{RoleType: "polecat", Rig: "gastown", AgentState: "working"})

	// Unset reads as the normal default.
	if level, err := beads.GetAgentNotificationLevel(c, id); err != nil || level != beads.NotifyNormal {
		t.Errorf("GetAgentNotificationLevel with no level = %q, %v; want %q, nil", level, err, beads.NotifyNormal)
	}

	// A missing agent bead reads as the default; it is not an error.
	if level, err := beads.GetAgentNotificationLevel(c, "gt-gastown-polecat-absent"); err != nil || level != beads.NotifyNormal {
		t.Errorf("GetAgentNotificationLevel of a missing bead = %q, %v; want %q, nil", level, err, beads.NotifyNormal)
	}
}

// TestAgentBeadRetireClientStillListsAndShows: retiring the create family must
// leave the client able to list and show a bead that is not an agent bead.
func TestAgentBeadRetireClientStillListsAndShows(t *testing.T) {
	t.Parallel()
	c := beadsfake.New()
	const id = "gt-gastown-task-ordinary"
	if _, err := c.Create(beads.CreateOptions{ID: id, Title: "ordinary work", Priority: -1}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	shown, err := c.Show(id)
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	if shown == nil || shown.ID != id {
		t.Fatalf("Show = %#v, want %s", shown, id)
	}
	if beads.IsAgentBead(shown) {
		t.Errorf("ordinary bead %s reads as an agent bead", id)
	}
	listed, err := c.List(beads.ListOptions{Status: "all", Priority: -1})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	for _, issue := range listed {
		if issue.ID == id {
			return
		}
	}
	t.Errorf("List did not return %s", id)
}

// retiredAgentBeadNames are the helpers this series retired: the create family
// (gt-mqrvpu), the update family (gt-lnobre) and the read family (gt-g80pqi).
var retiredAgentBeadNames = []string{
	"CreateAgentBead", "CreateOrReopenAgentBead",
	"ResetAgentBeadForReuse", "DeleteLegacyAgentBead",
	"UpdateAgentDescriptionFields", "UpdateAgentState",
	"UpdateAgentCleanupStatus", "ClearAgentActiveMRIfMatches",
	"UpdateAgentActiveMR", "UpdateAgentNotificationLevel",
	"UpdateAgentCompletion", "ClearAgentCompletion",
	"GetAgentBead", "GetAgentBeadInStoreOnly",
	"ListAgentBeads", "ListAgentBeadsFromWisps",
}

// agentBeadRetireNames returns the retired names src mentions (comments included).
func agentBeadRetireNames(src []byte) []string {
	var found []string
	for _, name := range retiredAgentBeadNames {
		if strings.Contains(string(src), name) {
			found = append(found, name)
		}
	}
	return found
}

// TestAgentBeadRetireAPIIsGoneFromProduction runs the acceptance grep's check over
// the non-test Go files under internal and cmd, outside the fakes and tracker client.
func TestAgentBeadRetireAPIIsGoneFromProduction(t *testing.T) {
	t.Parallel()
	repoRoot := modroot.Root(t)
	tree := gosrc.For(repoRoot)
	skip := map[string]bool{
		filepath.Join(repoRoot, "internal", "beads", "beadsfake"):     true,
		filepath.Join(repoRoot, "internal", "beads", "trackerclient"): true,
	}
	var violations []string
	for _, top := range []string{"internal", "cmd"} {
		start := filepath.Join(repoRoot, top)
		err := tree.Walk(start, func(path string, d fs.DirEntry, err error) error {
			switch {
			case err != nil:
				return err
			case d.IsDir() && skip[path]:
				return fs.SkipDir
			case d.IsDir(), !strings.HasSuffix(path, ".go"), strings.HasSuffix(path, "_test.go"):
				return nil
			}
			src, err := tree.Source(path)
			if err != nil {
				return err
			}
			for _, name := range agentBeadRetireNames(src) {
				violations = append(violations, name+" in "+path)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", start, err)
		}
	}
	if len(violations) > 0 {
		t.Fatalf("retired helpers still named in production code:\n%s", strings.Join(violations, "\n"))
	}
}

// TestAgentBeadRetireScanDetectsName proves the scan above is not vacuous.
func TestAgentBeadRetireScanDetectsName(t *testing.T) {
	t.Parallel()
	got := agentBeadRetireNames([]byte("package x\nvar f = CreateOrReopenAgentBead\n"))
	if len(got) != 1 || got[0] != "CreateOrReopenAgentBead" {
		t.Errorf("scan found %v, want [CreateOrReopenAgentBead]", got)
	}
}
