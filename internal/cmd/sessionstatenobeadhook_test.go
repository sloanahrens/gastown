package cmd

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
)

// sessionStateSeamTown is a polecat's session-state read over a temp town of
// fake rig databases, so no read leaves the process.
func sessionStateSeamTown(t *testing.T, rigs ...string) (RoleContext, sessionStateSeam, map[string]*beadsfake.Fake) {
	t.Helper()
	townRoot := t.TempDir()
	open, dbs := allRigsDBs(t, townRoot, rigs...)
	ctx := RoleContext{Role: RolePolecat, Rig: rigs[0], Polecat: "toast", WorkDir: t.TempDir(), TownRoot: townRoot}
	return ctx, sessionStateSeam{open: open}, dbs
}

// wantSessionState fails unless detectSessionState answers wantState/wantBead.
func wantSessionState(t *testing.T, ctx RoleContext, seam sessionStateSeam, wantState, wantBead string) {
	t.Helper()
	if got := detectSessionState(ctx, seam); got.State != wantState || got.HookedBead != wantBead {
		t.Fatalf("detectSessionState() = %+v, want state %q and bead %q", got, wantState, wantBead)
	}
}

// Work assigned in another rig's database is found with no agent bead at all.
func TestSessionStateNoBeadHookFound(t *testing.T) {
	t.Parallel()
	ctx, seam, dbs := sessionStateSeamTown(t, "alpha", "beta")
	dbs["beta"].Seed(beads.Issue{ID: "be-work", Assignee: "alpha/polecats/toast", Status: beads.StatusHooked})
	wantSessionState(t, ctx, seam, "autonomous", "be-work")
}

// An agent bead's hook naming work assigned to no one is not used.
func TestSessionStateNoBeadHookIgnoresBead(t *testing.T) {
	t.Parallel()
	ctx, seam, dbs := sessionStateSeamTown(t, "alpha")
	agentID := buildAgentBeadID("alpha/polecats/toast", RolePolecat, ctx.TownRoot)
	if agentID == "" {
		t.Fatal("buildAgentBeadID() = \"\", want the alpha polecat's agent bead id")
	}
	dbs["alpha"].Seed(
		beads.Issue{ID: agentID, HookBead: "al-unassigned", Status: beads.StatusHooked},
		beads.Issue{ID: "al-unassigned", Status: string(beads.StatusInProgress)},
	)
	wantSessionState(t, ctx, seam, "normal", "")
}

// A seat with no town root finds its own work in its own database only.
func TestSessionStateNoBeadHookNoTownRoot(t *testing.T) {
	t.Parallel()
	workDir := t.TempDir()
	db := beadsfake.New()
	db.Seed(beads.Issue{ID: "own-work", Assignee: "alpha/polecats/toast", Status: beads.StatusHooked})
	calls := 0
	seam := sessionStateSeam{open: func(townRoot, dir string) beads.Client {
		calls++
		if townRoot != "" || dir != workDir {
			t.Fatalf("open(%q, %q), want (\"\", %q): no town root reads only the seat's own database", townRoot, dir, workDir)
		}
		return db
	}}
	ctx := RoleContext{Role: RolePolecat, Rig: "alpha", Polecat: "toast", WorkDir: workDir}
	wantSessionState(t, ctx, seam, "autonomous", "own-work")
	if calls != 1 {
		t.Fatalf("open called %d times, want 1", calls)
	}
}

// A lookup error leaves the state normal, never the work an earlier rig holds.
func TestSessionStateNoBeadHookError(t *testing.T) {
	t.Parallel()
	ctx, seam, dbs := sessionStateSeamTown(t, "alpha", "beta")
	dbs["alpha"].Seed(beads.Issue{ID: "al-work", Assignee: "alpha/polecats/toast", Status: beads.StatusHooked})
	dbs["beta"].Seed(beads.Issue{ID: "be-work", Assignee: "alpha/polecats/toast", Status: beads.StatusHooked})
	base := seam.open
	seam.open = func(townRoot, dir string) beads.Client {
		if dir == filepath.Join(ctx.TownRoot, "beta") {
			return assignedWorkListFailer{Client: beadsfake.New(), err: errors.New("database unreadable")}
		}
		return base(townRoot, dir)
	}
	wantSessionState(t, ctx, seam, "normal", "")
}
