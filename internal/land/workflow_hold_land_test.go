package land

import (
	"context"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

// heldGateWorkflow is a .forgejo/ path a landing from a polecat/ branch may not
// change without the overseer (gt-zjvcka).
const heldGateWorkflow = ".forgejo/workflows/gate.yml"

// assertHeldRefusal: the landing was refused as policy, the bead waits for the
// overseer, the reason names the held path, and the reviewer and the candidate's
// gate never ran (gt-bfz2g3).
func assertHeldRefusal(t *testing.T, f *landFixture, err error) {
	t.Helper()
	rej := f.assertRejected(t, err, RejectPolicy, LabelNeedsOverseer)
	if rej.Rework {
		t.Error("a held .forgejo/ change is not rework: the author's branch is not what is wrong")
	}
	if !strings.Contains(rej.Reason, heldGateWorkflow) {
		t.Errorf("reason %q does not name %s", rej.Reason, heldGateWorkflow)
	}
	if n := len(f.review.calls); n != 0 {
		t.Errorf("reviewer called %d time(s) on a held .forgejo/ change", n)
	}
	if n := len(f.gate.dirs); n != 0 {
		t.Errorf("candidate reached its gate %d time(s) on a held .forgejo/ change", n)
	}
}

// TestLandWorkflowHoldRefusesPolecatBranch: a polecat/ branch that changes a
// held .forgejo/ path is refused as policy before om runs and before its
// candidate reaches the gate, and the bead waits for the overseer (gt-bfz2g3).
// Mutant: without the hold call in reviewCar the reviewer runs on the head and
// the candidate reaches its gate, so the assertions fail.
func TestLandWorkflowHoldRefusesPolecatBranch(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.branchEditing(heldGateWorkflow, "on: push\n")

	_, err := f.lander().Land(context.Background(), f.work)
	assertHeldRefusal(t, f, err)
}

// TestLandWorkflowHoldIgnoresOverseerWaiver: the same held change with an
// OVERSEER REVIEWED note and label for its head is refused the same way. The
// waiver lifts om's review on a crew/ branch; it never lifts this hold
// (gt-bfz2g3). Mutant: honoring the waiver on any branch, with the hold only on
// the om path, lets this row through to the gate.
func TestLandWorkflowHoldIgnoresOverseerWaiver(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.branchEditing(heldGateWorkflow, "on: push\n")
	if err := f.bd.AppendNotes("gt-abc", OverseerReviewedMarker+" "+f.work.Head); err != nil {
		t.Fatal(err)
	}
	if err := f.bd.Update("gt-abc", beads.UpdateOptions{AddLabels: []string{LabelOverseerReviewed}}); err != nil {
		t.Fatal(err)
	}

	_, err := f.lander().Land(context.Background(), f.work)
	assertHeldRefusal(t, f, err)
}

// TestLandWorkflowHoldLetsCrewBranchReachReview: the same held .forgejo/ change
// on a crew/ branch is not refused by the hold, since a crew member may push it
// there, so the landing reaches the review and lands (gt-bfz2g3). Mutant: a hold
// that ignores the branch refuses this row before the reviewer runs.
func TestLandWorkflowHoldLetsCrewBranchReachReview(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.branchEditing(heldGateWorkflow, "on: push\n")
	f.onCrewBranch()
	reviewed := false
	f.review.fn = func(string) (Verdict, error) {
		reviewed = true
		return Verdict{Verdict: VerdictApprove, Score: 0.9}, nil
	}

	res, err := f.lander().Land(context.Background(), f.work)
	if err != nil {
		t.Fatalf("Land: %v; a crew/ branch is not held", err)
	}
	if !reviewed {
		t.Error("om did not run on a crew/ branch with a .forgejo/ change")
	}
	if f.originMain() != res.LandedCommit {
		t.Errorf("origin/main = %s, want the landing %s", f.originMain(), res.LandedCommit)
	}
}
