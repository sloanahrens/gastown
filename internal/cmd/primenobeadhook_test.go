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

// TestPrimeNoBeadHookNoTownRoot: with no town root the seat's own database is
// the only one read, and its lookup error is returned rather than a free seat.
func TestPrimeNoBeadHookNoTownRoot(t *testing.T) {
	t.Parallel()
	ctx := RoleContext{Role: RolePolecat, Rig: "gastown", Polecat: "dag", WorkDir: t.TempDir()}
	down := errors.New("database unreadable")
	var opened []string
	open := func(dir string) beads.Client {
		opened = append(opened, dir)
		return assignedWorkListFailer{Client: beadsfake.New(), err: down}
	}
	got, err := findAgentWorkVia(ctx, getAgentIdentity(ctx), open)
	if got != nil || !errors.Is(err, down) {
		t.Fatalf("findAgentWorkVia = (%v, %v), want nil and the seat database's error", got, err)
	}
	if len(opened) != 1 || opened[0] != ctx.WorkDir {
		t.Fatalf("findAgentWorkVia opened %q, want only the seat's own database %q", opened, ctx.WorkDir)
	}
}

// TestPrimeNoBeadHookTownDBFails: when the town database cannot be read the
// error is returned and the rig's work is not used.
func TestPrimeNoBeadHookTownDBFails(t *testing.T) {
	t.Parallel()
	ctx := RoleContext{Role: RolePolecat, Rig: "gastown", Polecat: "dag", TownRoot: t.TempDir(), WorkDir: t.TempDir()}
	writeTestRigsConfig(t, ctx.TownRoot, "alpha")
	boom := errors.New("town database unreadable")
	alpha := beadsfake.New()
	alpha.Seed(beads.Issue{ID: "al-work", Assignee: getAgentIdentity(ctx), Status: beads.StatusHooked})
	rigOpened := false
	open := func(dir string) beads.Client {
		if dir == ctx.TownRoot {
			return assignedWorkListFailer{Client: beadsfake.New(), err: boom}
		}
		rigOpened = true
		return alpha
	}
	got, err := findAgentWorkVia(ctx, getAgentIdentity(ctx), open)
	if got != nil || !errors.Is(err, boom) {
		t.Fatalf("findAgentWorkVia = (%v, %v), want nil and the town database's error", got, err)
	}
	if rigOpened {
		t.Fatal("findAgentWorkVia read a rig database after the town lookup failed; it must return the error")
	}
}
