package cmd

import (
	"slices"
	"testing"
)

// TestSlingRollbackReleasesItsOwnBead: when another sling has claimed the
// seat, the failed sling's own bead is still hooked to it. The rollback gives
// that bead back — released, with no slot reset and no sandbox or branch
// removal — and leaves the bead the seat now holds alone (gt-t04zom).
func TestSlingRollbackReleasesItsOwnBead(t *testing.T) {
	t.Parallel()
	const toast = "gastown/polecats/Toast"
	const pearl = "gastown/polecats/pearl"
	rel := &fakeWorkReleaser{beads: map[string][2]string{
		"gt-own":   {"hooked", toast},
		"gt-other": {"hooked", pearl},
	}}
	f := newRollbackFixture(t, nil, rel)
	f.seedSeatAgentBead(t, "gastown", "Toast", "gt-other", "spawning")

	f.r.cleanupSpawned(&SpawnedPolecatInfo{
		RigName: "gastown", PolecatName: "Toast", HookBead: "gt-own",
		Branch: "polecat/Toast/gt-own", FreshSpawn: true, BranchCreated: true,
	}, "gastown", "gt-own", "")

	if !slices.Contains(rel.released, "gt-own") {
		t.Errorf("own bead not released: released %v", rel.released)
	}
	if slices.Contains(rel.released, "gt-other") || rel.beads["gt-other"] != [2]string{"hooked", pearl} {
		t.Errorf("touched the bead the seat now holds: released %v, bead %v", rel.released, rel.beads["gt-other"])
	}
	if len(rel.resets) != 0 {
		t.Errorf("reset the slot: %v", rel.resets)
	}
	if len(f.sb.removed) != 0 || len(f.sb.branches) != 0 {
		t.Errorf("removed the sandbox or branch: %v %v", f.sb.removed, f.sb.branches)
	}
	if f.seats != 1 {
		t.Errorf("seat claims released = %d, want 1", f.seats)
	}
}

// TestSlingRollbackRestoresItsOwnBead: when work survives on a branch, the
// failed sling's own bead returns to its original holder instead of being
// released, while the seat is still left to the sling that holds it
// (gt-t04zom).
func TestSlingRollbackRestoresItsOwnBead(t *testing.T) {
	t.Parallel()
	const toast = "gastown/polecats/Toast"
	const pearl = "gastown/polecats/pearl"
	rel := &fakeWorkReleaser{beads: map[string][2]string{"gt-own": {"hooked", toast}}}
	f := newRollbackFixture(t, nil, rel)
	f.seedSeatAgentBead(t, "gastown", "Toast", "gt-other", "spawning")
	f.r.survivingWork = func(string, string) (string, error) { return "polecat/pearl/gt-own+mu5wzd6q", nil }

	f.r.cleanupSpawned(&SpawnedPolecatInfo{
		RigName: "gastown", PolecatName: "Toast", HookBead: "gt-own",
		Branch:       "polecat/pearl/gt-own+mu5wzd6q",
		originalHold: &beadHold{Status: "hooked", Assignee: pearl},
	}, "gastown", "gt-own", "")

	if !slices.Contains(rel.restored, "gt-own") {
		t.Errorf("own bead not restored: restored %v", rel.restored)
	}
	if got := rel.beads["gt-own"]; got != [2]string{"hooked", pearl} {
		t.Errorf("own bead = %v, want restored to %s", got, pearl)
	}
	if slices.Contains(rel.released, "gt-own") {
		t.Errorf("restored bead was also released: %v", rel.released)
	}
	if len(rel.resets) != 0 || len(f.sb.removed) != 0 || len(f.sb.branches) != 0 {
		t.Errorf("undid the seat: resets %v, removed %v, branches %v", rel.resets, f.sb.removed, f.sb.branches)
	}
}

// TestSlingRollbackLeavesAMovedBead: an own bead another agent now holds is
// neither released nor restored — both writes are guarded on this seat still
// holding it (gt-t04zom).
func TestSlingRollbackLeavesAMovedBead(t *testing.T) {
	t.Parallel()
	const granite = "gastown/polecats/granite"
	rel := &fakeWorkReleaser{beads: map[string][2]string{"gt-own": {"hooked", granite}}}
	f := newRollbackFixture(t, nil, rel)
	f.seedSeatAgentBead(t, "gastown", "Toast", "gt-other", "spawning")
	f.r.survivingWork = func(string, string) (string, error) { return "polecat/granite/gt-own+mu5wzd6q", nil }

	f.r.cleanupSpawned(&SpawnedPolecatInfo{
		RigName: "gastown", PolecatName: "Toast", HookBead: "gt-own",
		originalHold: &beadHold{Status: "hooked", Assignee: "gastown/polecats/pearl"},
	}, "gastown", "gt-own", "")

	if len(rel.released) != 0 || len(rel.restored) != 0 {
		t.Errorf("touched a bead another agent holds: released %v, restored %v", rel.released, rel.restored)
	}
	if got := rel.beads["gt-own"]; got != [2]string{"hooked", granite} {
		t.Errorf("own bead = %v, want unchanged", got)
	}
}
