package cmd

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
)

// TestPrimeNoBeadHookFound: work in another rig's database is found with no agent bead.
func TestPrimeNoBeadHookFound(t *testing.T) {
	t.Parallel()
	ctx := RoleContext{Role: RolePolecat, Rig: "gastown", Polecat: "dag", TownRoot: t.TempDir(), WorkDir: t.TempDir()}
	writeTestRigsConfig(t, ctx.TownRoot, "alpha", "beta")
	beta := beadsfake.New()
	beta.Seed(beads.Issue{ID: "bt-work", Assignee: getAgentIdentity(ctx), Status: beads.StatusHooked})
	open := func(dir string) beads.Client {
		if dir == filepath.Join(ctx.TownRoot, "beta") {
			return beta
		}
		return beadsfake.New()
	}
	got, err := findAgentWorkVia(ctx, getAgentIdentity(ctx), open)
	if err != nil || got == nil || got.ID != "bt-work" {
		t.Fatalf("findAgentWorkVia = (%v, %v), want the beta rig's bt-work", got, err)
	}
}

// TestPrimeNoBeadHookIgnoresBead: a hook naming work assigned to someone else is not used.
func TestPrimeNoBeadHookIgnoresBead(t *testing.T) {
	t.Parallel()
	ctx := RoleContext{Role: RolePolecat, Rig: "gastown", Polecat: "dag", TownRoot: t.TempDir(), WorkDir: t.TempDir()}
	writeTestRigsConfig(t, ctx.TownRoot, "gastown")
	db := beadsfake.New()
	db.Seed(beads.Issue{ID: buildAgentBeadID(getAgentIdentity(ctx), ctx.Role, ctx.TownRoot), HookBead: "hq-other"})
	db.Seed(beads.Issue{ID: "hq-other", Assignee: "someone/else", Status: beads.StatusHooked})
	got, err := findAgentWorkVia(ctx, getAgentIdentity(ctx), func(string) beads.Client { return db })
	if err != nil || got != nil {
		t.Fatalf("findAgentWorkVia = (%v, %v), want nil: the hook names work assigned to someone else", got, err)
	}
}

// TestPrimeNoBeadHookError: an unreadable database is a lookup error, never "no work assigned".
func TestPrimeNoBeadHookError(t *testing.T) {
	t.Parallel()
	ctx := RoleContext{Role: RolePolecat, Rig: "gastown", Polecat: "dag", TownRoot: t.TempDir(), WorkDir: t.TempDir()}
	writeTestRigsConfig(t, ctx.TownRoot, "alpha", "beta")
	down := errors.New("database unreadable")
	open := func(dir string) beads.Client {
		if dir == filepath.Join(ctx.TownRoot, "beta") {
			return assignedWorkListFailer{Client: beadsfake.New(), err: down}
		}
		return beadsfake.New()
	}
	got, err := findAgentWorkVia(ctx, getAgentIdentity(ctx), open)
	if got != nil || !errors.Is(err, down) {
		t.Fatalf("findAgentWorkVia = (%v, %v), want nil and the unreadable lookup's error", got, err)
	}
}
