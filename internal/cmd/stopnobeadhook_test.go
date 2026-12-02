package cmd

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
)

// TestStopNoBeadHookFound: work in another rig's database is found with no agent bead.
func TestStopNoBeadHookFound(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	open, dbs := allRigsDBs(t, townRoot, "alpha", "beta")
	dbs["beta"].Seed(beads.Issue{ID: "bt-work", Title: "Fix the beta bug", Assignee: "gastown/polecats/nux", Status: beads.StatusHooked})
	if got := checkStopSlungWorkVia(townRoot, "gastown/polecats/nux", open); !strings.Contains(got, "bt-work") {
		t.Fatalf("checkStopSlungWorkVia() = %q, want the beta rig's bt-work announced", got)
	}
}

// TestStopNoBeadHookIgnoresBead: a hook naming work assigned to someone else is not used.
func TestStopNoBeadHookIgnoresBead(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	open, dbs := allRigsDBs(t, townRoot, "gastown")
	dbs[""].Seed(beads.Issue{ID: buildAgentBeadID("gastown/polecats/nux", RolePolecat, townRoot), HookBead: "gt-other"})
	dbs[""].Seed(beads.Issue{ID: "gt-other", Title: "Someone else's work", Assignee: "someone/else", Status: beads.StatusHooked})
	if got := checkStopSlungWorkVia(townRoot, "gastown/polecats/nux", open); got != "" {
		t.Fatalf("checkStopSlungWorkVia() = %q, want no message: the agent bead hook names work assigned to someone else", got)
	}
}

// TestStopNoBeadHookError: an unreadable database answers no message.
func TestStopNoBeadHookError(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	writeTestRigsConfig(t, townRoot, "alpha", "beta")
	open := func(_, dir string) beads.Client {
		if dir == filepath.Join(townRoot, "beta") {
			return assignedWorkListFailer{Client: beadsfake.New(), err: errors.New("database unreadable")}
		}
		return beadsfake.New()
	}
	if got := checkStopSlungWorkVia(townRoot, "gastown/polecats/nux", open); got != "" {
		t.Fatalf("checkStopSlungWorkVia() = %q, want no message: a lookup error answers no message", got)
	}
}

// TestStopNoBeadHookInProgress: in-progress work is not announced, only hooked work.
func TestStopNoBeadHookInProgress(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	open, dbs := allRigsDBs(t, townRoot, "alpha")
	dbs["alpha"].Seed(beads.Issue{ID: "al-progress", Assignee: "gastown/polecats/nux", Status: string(beads.StatusInProgress)})
	if got := checkStopSlungWorkVia(townRoot, "gastown/polecats/nux", open); got != "" {
		t.Fatalf("checkStopSlungWorkVia() = %q, want no message for in-progress work", got)
	}
}

// TestStopNoBeadHookEmptyIdentity: an empty assignee is never queried.
func TestStopNoBeadHookEmptyIdentity(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	writeTestRigsConfig(t, townRoot, "alpha")
	queried := false
	open := func(_, _ string) beads.Client { queried = true; return beadsfake.New() }
	if got := checkStopSlungWorkVia(townRoot, "", open); got != "" || queried {
		t.Fatalf("checkStopSlungWorkVia() = %q, queried = %v; want no message and no query", got, queried)
	}
}
