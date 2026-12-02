package cmd

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
)

// allRigsDBs writes a rig registry under townRoot and returns an opener over
// one fake database per registered rig, keyed by rig name; "" is the town.
func allRigsDBs(t *testing.T, townRoot string, rigs ...string) (rigBeadsOpener, map[string]*beadsfake.Fake) {
	t.Helper()
	writeTestRigsConfig(t, townRoot, rigs...)
	dbs := map[string]*beadsfake.Fake{"": beadsfake.New()}
	for _, name := range rigs {
		dbs[name] = beadsfake.New()
	}
	open := func(_, dir string) beads.Client {
		return dbs[strings.TrimPrefix(strings.TrimPrefix(dir, townRoot), "/")]
	}
	return open, dbs
}

func TestAssignedWorkAllRigsFound(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	open, dbs := allRigsDBs(t, townRoot, "alpha", "beta", "third")
	dbs[""].Seed(beads.Issue{ID: "hq-town", Assignee: "gastown/toast", Status: string(beads.StatusInProgress)})
	dbs["third"].Seed(beads.Issue{ID: "th-work", Assignee: "gastown/toast", Status: string(beads.StatusInProgress)})

	got, err := listAssignedActiveWorkAllRigs(open, townRoot, "gastown/toast")
	if err != nil {
		t.Fatalf("listAssignedActiveWorkAllRigs() error = %v", err)
	}
	ids := issueIDs(got)
	if !slices.Contains(ids, "hq-town") || !slices.Contains(ids, "th-work") {
		t.Fatalf("listAssignedActiveWorkAllRigs() = %v, want the town's hq-town and the third rig's th-work", got)
	}
}

func TestAssignedWorkAllRigsPreference(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	open, dbs := allRigsDBs(t, townRoot, "alpha")
	dbs[""].Seed(beads.Issue{ID: "gt-run", Assignee: "gastown/toast", Status: string(beads.StatusInProgress)})
	dbs["alpha"].Seed(beads.Issue{ID: "al-hook", Assignee: "gastown/toast", Status: beads.StatusHooked})

	got, err := listAssignedActiveWorkAllRigs(open, townRoot, "gastown/toast")
	if err != nil {
		t.Fatalf("listAssignedActiveWorkAllRigs() error = %v", err)
	}
	if len(got) != 1 || got[0].ID != "al-hook" {
		t.Fatalf("listAssignedActiveWorkAllRigs() = %v, want only the hooked al-hook", got)
	}
}

type assignedWorkListFailer struct {
	beads.Client
	err error
}

func (f assignedWorkListFailer) ListAssignedIssueStatuses(string, ...beads.IssueStatus) ([]*beads.Issue, error) {
	return nil, f.err
}

func TestAssignedWorkAllRigsError(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	writeTestRigsConfig(t, townRoot, "alpha", "beta")
	boom := errors.New("database unreadable")
	open := func(_, dir string) beads.Client {
		if dir == filepath.Join(townRoot, "beta") {
			return assignedWorkListFailer{Client: beadsfake.New(), err: boom}
		}
		return beadsfake.New()
	}

	got, err := listAssignedActiveWorkAllRigs(open, townRoot, "gastown/toast")
	if got != nil || !errors.Is(err, boom) || !strings.Contains(err.Error(), "beta") {
		t.Fatalf("listAssignedActiveWorkAllRigs() = %v, %v; want nil work and the error naming rig beta", got, err)
	}
}

func TestAssignedWorkAllRigsRegistryError(t *testing.T) {
	t.Parallel()
	_, err := listAssignedActiveWorkAllRigs(func(_, _ string) beads.Client { return beadsfake.New() }, t.TempDir(), "gastown/toast")
	if err == nil || !strings.Contains(err.Error(), "rig registry") {
		t.Fatalf("listAssignedActiveWorkAllRigs() error = %v, want the unreadable rig registry refusal", err)
	}
}
