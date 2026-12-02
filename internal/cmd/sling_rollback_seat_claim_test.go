package cmd

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/seatfacts"
)

// seedSeatHeldBead makes the seat rigName/polecatName's intent record name
// workBead as the bead it holds.
func (f *rollbackFixture) seedSeatHeldBead(t *testing.T, rigName, polecatName, workBead string) {
	t.Helper()
	f.r.readSeatFacts = func(_ string, s intent.Seat) (seatfacts.Facts, error) {
		if s.Rig != rigName || s.Name != polecatName {
			return seatfacts.Facts{}, nil
		}
		return seatfacts.Facts{WorkBead: workBead}, nil
	}
}

// TestSlingRollbackLeavesASeatAnotherSlingHolds: the intent record a spawn
// writes names the bead that spawn was for. When it names a different bead,
// another sling has claimed the seat since, so the deferred sling's rollback
// must not reset the slot or remove the sandbox and branch under it
// (gt-7izlwj). Its own seat claim still goes back: a claim belongs to one
// spawn, so releasing it cannot drop the sling that holds the seat (gt-tnoa6f).
func TestSlingRollbackLeavesASeatAnotherSlingHolds(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		hookBead string // the bead the spawn record says this sling spawned for
		beadID   string // the rollback's own bead, used when hookBead is unknown
	}{
		{name: "deferred bead known", hookBead: "gt-ug7zed", beadID: "gt-ug7zed"},
		{name: "deferred bead unknown", hookBead: "", beadID: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rel := &fakeWorkReleaser{beads: map[string][2]string{}}
			f := newRollbackFixture(t, nil, rel)
			f.seedSeatHeldBead(t, "gastown", "Toast", "gt-wlrgk8")
			var lines []string
			f.r.log = func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }

			f.r.cleanupSpawned(&SpawnedPolecatInfo{
				RigName: "gastown", PolecatName: "Toast", HookBead: tc.hookBead,
				Branch: "polecat/Toast/gt-ug7zed", FreshSpawn: true, BranchCreated: true,
			}, "gastown", tc.beadID, "")

			if f.seats != 1 {
				t.Errorf("seat claims released = %d, want 1 (this spawn's own claim)", f.seats)
			}
			if len(f.sb.removed) != 0 || len(f.sb.branches) != 0 {
				t.Errorf("removed the sandbox or branch of another sling's seat: sandbox %v, branches %v", f.sb.removed, f.sb.branches)
			}
			if len(rel.resets) != 0 {
				t.Errorf("reset the slot of another sling's seat: %v", rel.resets)
			}
			if slices.Contains(rel.released, "gt-ug7zed") {
				t.Errorf("released a bead from a seat another sling holds: %v", rel.released)
			}
			if !slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, "gt-wlrgk8") }) {
				t.Errorf("no line names the bead the seat now holds (gt-wlrgk8): %q", lines)
			}
		})
	}
}

// TestSlingRollbackUndoesTheSeatThisSlingHolds: the intent record naming the
// bead this sling spawned for is the seat this sling still holds, so the
// rollback undoes it as it always has: the claim is released, a fresh spawn's
// sandbox and created branch are removed, and a reused seat's slot is reset.
func TestSlingRollbackUndoesTheSeatThisSlingHolds(t *testing.T) {
	t.Parallel()
	const agent = "gastown/polecats/Toast"
	cases := []struct {
		name         string
		hookBead     string // the spawn record's bead; "" reads the rollback's own
		fresh        bool
		noRecord     bool // the seat has no intent record at all
		wantRemoved  bool
		wantBranchRm bool
		wantReset    bool
	}{
		{name: "fresh spawn: claim and created branch removed", hookBead: "", fresh: true, wantRemoved: true, wantBranchRm: true},
		{name: "reused seat: claim and slot reset", hookBead: "gt-ug7zed", fresh: false, wantReset: true},
		// A seat with no record names no other claimant, so the rollback keeps
		// none of the reserved steps (gt-7izlwj).
		{name: "no record: claim and created branch removed", fresh: true, noRecord: true, wantRemoved: true, wantBranchRm: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rel := &fakeWorkReleaser{beads: map[string][2]string{"gt-ug7zed": {"hooked", agent}}}
			f := newRollbackFixture(t, nil, rel)
			if !tc.noRecord {
				f.seedSeatHeldBead(t, "gastown", "Toast", "gt-ug7zed")
			}

			f.r.cleanupSpawned(&SpawnedPolecatInfo{
				RigName: "gastown", PolecatName: "Toast", HookBead: tc.hookBead,
				Branch: "polecat/Toast/gt-ug7zed", FreshSpawn: tc.fresh, BranchCreated: true,
			}, "gastown", "gt-ug7zed", "")

			if f.seats != 1 {
				t.Errorf("seat claims released = %d, want 1", f.seats)
			}
			if got := len(f.sb.removed) == 1; got != tc.wantRemoved {
				t.Errorf("sandbox removed = %v, want %v", f.sb.removed, tc.wantRemoved)
			}
			if got := len(f.sb.branches) == 1; got != tc.wantBranchRm {
				t.Errorf("branch delete = %v, want %v", f.sb.branches, tc.wantBranchRm)
			}
			if got := len(rel.resets) == 1; got != tc.wantReset {
				t.Errorf("slot reset = %v, want %v", rel.resets, tc.wantReset)
			}
			if !slices.Contains(rel.released, "gt-ug7zed") {
				t.Errorf("work bead released = %v, want gt-ug7zed", rel.released)
			}
		})
	}
}

// TestSlingRollbackKeepsTheSlotAndBranchWhenTheHolderIsUnknown: an intent
// record that cannot be read, or a rollback with no town root to read it in,
// does not say who holds the seat, so the rollback leaves the slot and the
// branch and warns (gt-7izlwj). The seat claim still goes back, because no
// session will ever exist for this spawn (gt-t8q5).
func TestSlingRollbackKeepsTheSlotAndBranchWhenTheHolderIsUnknown(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		setup    func(f *rollbackFixture)
		wantWarn string // the exact warning prefix the rollback logs for this failure
	}{
		{name: "the intent record cannot be read",
			wantWarn: "Could not read gastown/polecats/Toast's intent record to see who holds its seat",
			setup: func(f *rollbackFixture) {
				f.r.readSeatFacts = func(string, intent.Seat) (seatfacts.Facts, error) {
					return seatfacts.Facts{}, errors.New("dolt unreachable")
				}
			}},
		{name: "the town root cannot be found",
			wantWarn: "Could not read gastown/polecats/Toast's seat to see who holds it",
			setup: func(f *rollbackFixture) {
				f.r.townErr = errors.New("not in a town")
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rel := &fakeWorkReleaser{beads: map[string][2]string{}}
			f := newRollbackFixture(t, nil, rel)
			f.seedSeatHeldBead(t, "gastown", "Toast", "gt-ug7zed")
			tc.setup(f)
			var lines []string
			f.r.log = func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }

			f.r.cleanupSpawned(&SpawnedPolecatInfo{
				RigName: "gastown", PolecatName: "Toast", HookBead: "gt-ug7zed",
				Branch: "polecat/Toast/gt-ug7zed", FreshSpawn: true, BranchCreated: true,
			}, "gastown", "", "")

			if f.seats != 1 {
				t.Errorf("seat claims released = %d, want 1: no session will ever exist for this spawn (gt-t8q5)", f.seats)
			}
			if len(f.sb.removed) != 0 || len(f.sb.branches) != 0 {
				t.Errorf("removed the sandbox or branch without reading who holds the seat: sandbox %v, branches %v", f.sb.removed, f.sb.branches)
			}
			if len(rel.resets) != 0 {
				t.Errorf("reset the slot without reading who holds the seat: %v", rel.resets)
			}
			if !slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, tc.wantWarn) }) {
				t.Errorf("the unknown holder was not warned about: %q", lines)
			}
		})
	}
}
