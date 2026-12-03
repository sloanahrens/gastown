package polecat

import (
	"errors"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
)

// TestReuseRefusesAClaimWrittenAfterTheListing pins gt-8pks9o: another sling
// can claim a seat between this sling's seat listing and the per-seat lock.
// With no memo open, the reuse's claim check reads the agent bead from bd under
// the lock and refuses the seat with ErrPolecatNeedsRecovery, without detaching
// or resetting its worktree.
func TestReuseRefusesAClaimWrittenAfterTheListing(t *testing.T) {
	t.Parallel()
	const (
		seat = "alpha"
		work = "gt-claimed-first"
	)
	mgr, _, bd, added, w := canonicalWithPolecats(t, true, seat)
	mgr.spawnGraceWindow = 5 * time.Minute
	bd.Seed(beads.Issue{ID: work, Title: "the other sling's bead", Status: string(beads.StatusOpen)})
	clonePath := added[seat].ClonePath

	// This sling's seat listing reads the seat before it takes the lock.
	if seats := idleSeatNames(t, mgr); len(seats) != 1 || seats[0] != seat {
		t.Fatalf("idle seats = %v, want [%s]", seats, seat)
	}

	// Another sling claims the seat in that gap: spawning, hook_bead set, and
	// stamped seconds ago so the claim sits inside the spawn grace.
	claim, err := bd.Show(mgr.agentBeadID(seat))
	if err != nil {
		t.Fatalf("read %s's agent bead: %v", seat, err)
	}
	fields := beads.ParseAgentFields(claim.Description)
	fields.AgentState = "spawning"
	fields.HookBead = work
	claim.Description = beads.FormatAgentDescription(claim.Title, fields)
	claim.UpdatedAt = time.Now().UTC().Add(-30 * time.Second).Format(time.RFC3339)
	bd.Seed(*claim)

	headBefore := w.rev(t, clonePath, "HEAD")
	branchBefore := w.branch(t, clonePath)

	_, err = mgr.ReuseIdlePolecat(seat, AddOptions{HookBead: "gt-next"})
	if !errors.Is(err, ErrPolecatNeedsRecovery) {
		t.Fatalf("ReuseIdlePolecat(%s) err = %v, want ErrPolecatNeedsRecovery: the seat is claimed for %s", seat, err, work)
	}
	if got := w.branch(t, clonePath); got != branchBefore {
		t.Errorf("reuse moved %s's worktree from branch %q to %q", seat, branchBefore, got)
	}
	if got := w.rev(t, clonePath, "HEAD"); got != headBefore {
		t.Errorf("reuse reset %s's worktree from %s to %s", seat, headBefore, got)
	}
}

// TestAgentBeadRetireSlingReadsEachBeadFromTheStore: with no memo open, two
// asks for the same agent bead through the Manager are two store reads. The
// sling opens no memo, so this is what production does: every read goes to bd
// (gt-mthvj7).
func TestAgentBeadRetireSlingReadsEachBeadFromTheStore(t *testing.T) {
	t.Parallel()
	mgr, _, db, _, _ := canonicalWithPolecats(t, true, "p1")
	counter := installShowCounter(mgr, db)
	id := mgr.agentBeadID("p1")

	for i := 0; i < 2; i++ {
		if _, _, err := mgr.ReadAgentBead(id); err != nil {
			t.Fatalf("ask %d: ReadAgentBead(%s): %v", i+1, "p1", err)
		}
	}
	if got := counter.count(id); got != 2 {
		t.Errorf("two asks for %s read the store %d times, want 2: a read was served by a memo", "p1", got)
	}
}

// TestAgentBeadRetireReuseLeavesAnOpenMemoAlone: a reuse no longer touches the
// agent-bead memo. With a memo open and the seat's bead already read through it,
// ReuseIdlePolecat's own read of that bead and a later read both come from the
// memo, so the store saw exactly one read in all. Before gt-mthvj7 the reuse
// forgot the seat's entry when it started and again when it returned, so the
// same sequence read the store three times; that is what makes this test fail on
// the merge base.
func TestAgentBeadRetireReuseLeavesAnOpenMemoAlone(t *testing.T) {
	t.Parallel()
	mgr, _, db, _, _ := canonicalWithPolecats(t, true, "p1")
	counter := installShowCounter(mgr, db)
	id := mgr.agentBeadID("p1")
	end := mgr.ShareAgentBeadReads()
	defer end()

	if _, _, err := mgr.ReadAgentBead(id); err != nil {
		t.Fatalf("first ReadAgentBead(%s): %v", id, err)
	}
	if _, err := mgr.ReuseIdlePolecat("p1", AddOptions{HookBead: "gt-next"}); err != nil {
		t.Fatalf("ReuseIdlePolecat(p1): %v", err)
	}
	if _, _, err := mgr.ReadAgentBead(id); err != nil {
		t.Fatalf("second ReadAgentBead(%s): %v", id, err)
	}
	if got := counter.count(id); got != 1 {
		t.Errorf("the store read %s %d times across read, reuse and read, want 1: the reuse dropped the open memo's entry", id, got)
	}
}
