package cmd

import (
	"fmt"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

// mockBeadsForStep is a beads.Client for readiness tests. It filters by
// parent and simulates the real bd behavior where:
// - List() returns issues with DependsOn empty (bd list doesn't return deps)
// - Show()/ShowMultiple() returns issues with Dependencies populated (bd show does)
type mockBeadsForStep struct {
	// beads.Client is embedded only so the mock satisfies the interface the
	// readiness readers take. Methods a test does not implement panic on the nil
	// embed, which is loud enough.
	beads.Client
	issues map[string]*beads.Issue
}

func newMockBeadsForStep() *mockBeadsForStep {
	return &mockBeadsForStep{
		issues: make(map[string]*beads.Issue),
	}
}

func (m *mockBeadsForStep) addIssue(issue *beads.Issue) {
	m.issues[issue.ID] = issue
}

func (m *mockBeadsForStep) Show(id string) (*beads.Issue, error) {
	if issue, ok := m.issues[id]; ok {
		return issue, nil
	}
	return nil, beads.ErrNotFound
}

// ShowMultiple simulates bd show: each dependency entry carries its target's
// current status, so a Close changes what the readiness scan sees.
func (m *mockBeadsForStep) ShowMultiple(ids []string) (map[string]*beads.Issue, error) {
	result := make(map[string]*beads.Issue)
	for _, id := range ids {
		issue, ok := m.issues[id]
		if !ok {
			continue
		}
		shown := *issue
		shown.Dependencies = make([]beads.IssueDep, len(issue.Dependencies))
		for i, dep := range issue.Dependencies {
			if target, found := m.issues[dep.ID]; found {
				dep.Status = target.Status
			}
			shown.Dependencies[i] = dep
		}
		result[id] = &shown
	}
	return result, nil
}

// List simulates bd list behavior - returns issues but with DependsOn EMPTY.
// This is the key behavior that caused the bug: bd list doesn't return dependency info.
func (m *mockBeadsForStep) List(opts beads.ListOptions) ([]*beads.Issue, error) {
	var result []*beads.Issue
	for _, issue := range m.issues {
		// Filter by parent
		if opts.Parent != "" && issue.Parent != opts.Parent {
			continue
		}
		// Filter by status (unless "all")
		if opts.Status != "" && opts.Status != "all" && issue.Status != opts.Status {
			continue
		}
		// CRITICAL: Simulate bd list behavior - DependsOn is NOT populated
		// Create a copy with empty DependsOn to simulate real bd list output
		issueCopy := *issue
		issueCopy.DependsOn = nil // bd list doesn't return this
		result = append(result, &issueCopy)
	}
	return result, nil
}

func (m *mockBeadsForStep) Close(ids ...string) error {
	for _, id := range ids {
		if issue, ok := m.issues[id]; ok {
			issue.Status = "closed"
		} else {
			return beads.ErrNotFound
		}
	}
	return nil
}

// makeStepIssueWithDepType creates a test step issue where the dependency type
// can be explicitly set (not just "blocks"). This simulates scenarios where
// bd mol wisp or other code paths create dependencies with non-"blocks" types.
func makeStepIssueWithDepType(id, title, parent, status string, deps []beads.IssueDep) *beads.Issue {
	return &beads.Issue{
		ID:           id,
		Title:        title,
		Type:         "task",
		Status:       status,
		Priority:     2,
		Parent:       parent,
		CreatedAt:    "2025-01-01T12:00:00Z",
		UpdatedAt:    "2025-01-01T12:00:00Z",
		Dependencies: deps,
	}
}

// TestIsBlockingDepType_MatchesBeads: the molecule scans ask the blocking-type
// question once, through beads, so a merge-blocks edge and a capitalised type
// gate a step exactly as they do in bd's ready query (gt-03mac).
func TestIsBlockingDepType_MatchesBeads(t *testing.T) {
	t.Parallel()

	for _, depType := range []string{"merge-blocks", "Blocks"} {
		if !isBlockingDepType(depType) {
			t.Errorf("isBlockingDepType(%q) = false, want true", depType)
		}
	}

	for _, depType := range []string{
		"blocks", "Blocks", " blocks ", "conditional-blocks", "waits-for",
		"merge-blocks", "Merge-Blocks", "parent-child", "tracks", "related",
		"discovered-from", "thread", "", "needs",
	} {
		if got, want := isBlockingDepType(depType), beads.IsBlockingDependencyType(depType); got != want {
			t.Errorf("isBlockingDepType(%q) = %t, beads.IsBlockingDependencyType = %t", depType, got, want)
		}
	}
}

// TestMoleculeStepReady covers the one readiness rule the progress, current and
// DAG views share. An unresolved blocker is one beads has not seen close: a
// merge-blocks edge resolves only on a "Merged in " close reason, and a
// dependency with no status from bd show stays unresolved.
func TestMoleculeStepReady(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		deps      []beads.IssueDep
		wantReady bool
	}{
		{name: "no dependencies", deps: nil, wantReady: true},
		{name: "parent-child is not a gate", deps: []beads.IssueDep{
			{ID: "gt-mol", DependencyType: "parent-child", Status: "open"},
		}, wantReady: true},
		{name: "closed blocks edge", deps: []beads.IssueDep{
			{ID: "gt-mol.1", DependencyType: "blocks", Status: "closed"},
		}, wantReady: true},
		{name: "open blocks edge", deps: []beads.IssueDep{
			{ID: "gt-mol.1", DependencyType: "blocks", Status: "open"},
		}, wantReady: false},
		{name: "capitalised type still gates", deps: []beads.IssueDep{
			{ID: "gt-mol.1", DependencyType: "Blocks", Status: "open"},
		}, wantReady: false},
		{name: "merge-blocks closed without merge reason", deps: []beads.IssueDep{
			{ID: "gt-mol.1", DependencyType: "merge-blocks", Status: "closed", CloseReason: "done"},
		}, wantReady: false},
		{name: "merge-blocks closed as merged", deps: []beads.IssueDep{
			{ID: "gt-mol.1", DependencyType: "merge-blocks", Status: "closed", CloseReason: "Merged in abc123"},
		}, wantReady: true},
		{name: "blocks edge with no status from bd show", deps: []beads.IssueDep{
			{ID: "gt-mol.1", DependencyType: "blocks"},
		}, wantReady: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			step := makeStepIssueWithDepType("gt-mol.2", "Split and file", "gt-mol", "open", tt.deps)
			if got := moleculeStepReady(step); got != tt.wantReady {
				t.Errorf("moleculeStepReady() = %t, want %t", got, tt.wantReady)
			}
		})
	}
}

// TestReadyStepOrderReversed verifies that readySteps are sorted by sequence
// number even when bd list returns children in reverse creation order.
func TestReadyStepOrderReversed(t *testing.T) {
	t.Parallel()
	m := newMockBeadsForStep()

	// Add issues in REVERSE order to simulate bd list's reverse-creation ordering.
	m.addIssue(makeStepIssueWithDepType("gt-mol.5", "Finalize", "gt-mol", "open", nil))
	m.addIssue(makeStepIssueWithDepType("gt-mol.4", "Queue validity", "gt-mol", "open", nil))
	m.addIssue(makeStepIssueWithDepType("gt-mol.3", "Dedup", "gt-mol", "open", nil))
	m.addIssue(makeStepIssueWithDepType("gt-mol.2", "Split and file", "gt-mol", "open", nil))
	m.addIssue(makeStepIssueWithDepType("gt-mol.1", "Ensure labels", "gt-mol", "open", nil))

	// Run the algorithm - all steps have no deps so all are "ready"
	children, _ := m.List(beads.ListOptions{Parent: "gt-mol", Status: "all"})
	var openStepIDs []string
	for _, child := range children {
		if child.Status == "open" {
			openStepIDs = append(openStepIDs, child.ID)
		}
	}
	openStepsMap, _ := m.ShowMultiple(openStepIDs)

	var readySteps []*beads.Issue
	for _, stepID := range openStepIDs {
		step := openStepsMap[stepID]
		if step == nil {
			continue
		}
		if len(beads.UnresolvedBlockerIDs(step.Dependencies)) == 0 {
			readySteps = append(readySteps, step)
		}
	}

	// Sort by sequence number
	sortStepsBySequence(readySteps)

	if len(readySteps) != 5 {
		t.Fatalf("expected 5 ready steps (no deps), got %d", len(readySteps))
	}

	// Verify first ready step is step 1, not step 5
	if readySteps[0].ID != "gt-mol.1" {
		t.Errorf("first ready step is %s, want gt-mol.1", readySteps[0].ID)
	}

	// Verify full sequential ordering
	for i, step := range readySteps {
		expectedID := fmt.Sprintf("gt-mol.%d", i+1)
		if step.ID != expectedID {
			t.Errorf("readySteps[%d] = %s, want %s", i, step.ID, expectedID)
		}
	}
}
