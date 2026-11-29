package polecat

import (
	"errors"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
)

// TestReuseRefusesAClaimWrittenAfterTheListing pins gt-8pks9o: a sling's seat
// listing reads each agent bead into the memo before the per-seat lock is
// taken. When another sling claims that seat in that gap, the reuse's re-check
// must read the bead from bd rather than return the memo's pre-claim copy, and
// refuse the seat with ErrPolecatNeedsRecovery without detaching or resetting
// its worktree.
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
	end := mgr.ShareAgentBeadReads()
	defer end()
	if _, _, err := mgr.ReadAgentBead(mgr.agentBeadID(seat)); err != nil {
		t.Fatalf("ReadAgentBead(%s): %v", seat, err)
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
