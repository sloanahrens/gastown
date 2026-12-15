package land

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

// refusedTakeover runs one refused landing on a bead gt land takeover left
// unassigned, with the overseer's waiver when waived and prior gate refusals.
func refusedTakeover(t *testing.T, branch string, waived, conflict bool, prior int) (*landFixture, []string) {
	t.Helper()
	f := newLandFixture(t)
	f.git.SetRef(t, f.origin, "refs/heads/"+branch, f.work.Head)
	f.work.Branch, f.work.Worker = branch, crewOwner
	notes, labels := FormatReadyNote(f.work), []string{LabelReadyToLand}
	if waived {
		notes += "\n" + FormatOverseerReviewedNote(f.work.Head)
		labels = append(labels, LabelOverseerReviewed)
	}
	for i := 0; i < prior; i++ {
		notes += "\n" + FormatRejectionNote(RejectionNote{Attempt: i + 1, Kind: string(RejectGate),
			Reason: "earlier", Branch: branch, Target: "main", MR: "gt-abc", Head: strings.Repeat("0", 40)})
	}
	f.bd.Seed(beads.Issue{ID: "gt-abc", Title: "add b", Status: string(beads.StatusOpen), Type: "task", Labels: labels, Notes: notes})
	wantKind := RejectGate
	f.gate.fn = func(string) GateResult { return GateResult{Steps: []StepResult{{Name: "test", ExitCode: 1}}} }
	if conflict {
		f.base = f.pushMain("b.txt", "main's b\n")
		wantKind = RejectConflict
	}
	var alerts []string
	l := f.lander()
	l.BirdOwned = func(assignee string) bool { return assignee == crewOwner }
	l.RejectionAlert = func(key, message string) error {
		alerts = append(alerts, key+": "+message)
		return nil
	}
	_, err := l.Land(context.Background(), f.work)
	var rej *Rejection
	if !errors.As(err, &rej) || rej.Kind != wantKind || rej.RecordErr != nil {
		t.Fatalf("Land = %T %v, want a recorded %s rejection", err, err, wantKind)
	}
	return f, alerts
}

// TestTakeoverRejectionStaysWithItsCrewOwner: a refused takeover head stays
// with the crew member who took it over, never dispatch or a seat (gt-9kromh).
// A refusal without the waiver for this head stays on the release path.
func TestTakeoverRejectionStaysWithItsCrewOwner(t *testing.T) {
	t.Parallel()
	const takeoverBranch = "crew/overseer/gt-abc"
	for _, tc := range []struct {
		name             string
		branch           string
		waived, conflict bool
		prior            int
		owner, label     string
	}{
		{"gate rejection stays with the takeover worker", takeoverBranch, true, false, 0, crewOwner, LabelRework},
		{"conflict rejection stays with the takeover worker", takeoverBranch, true, true, 0, crewOwner, LabelRework},
		{"capped rejection stays with the takeover worker", takeoverBranch, true, false, MaxReworkAttempts - 1, crewOwner, LabelNeedsOverseer},
		{"crew branch without the waiver note is released", takeoverBranch, false, false, 0, "", LabelRework},
		{"polecat branch with the label is released", fixtureBranch, true, false, 0, "", LabelRework},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, alerts := refusedTakeover(t, tc.branch, tc.waived, tc.conflict, tc.prior)
			b := f.bead()
			if RejectionBlocks(b.Notes) != tc.prior+1 {
				t.Errorf("rejection blocks = %d, want %d", RejectionBlocks(b.Notes), tc.prior+1)
			}
			if tc.owner == "" {
				if b.Status != string(beads.StatusOpen) || b.Assignee != "" || !beads.HasLabel(b, tc.label) || beads.HasLabel(b, LabelReadyToLand) {
					t.Errorf("bead after rejection: status=%s assignee=%q labels=%v, want it released to dispatch", b.Status, b.Assignee, b.Labels)
				}
				if len(alerts) != 0 {
					t.Errorf("raised %v attention item(s), want none", alerts)
				}
				return
			}
			if b.Status != string(beads.StatusInProgress) || b.Assignee != tc.owner || !beads.HasLabel(b, tc.label) || beads.HasLabel(b, LabelReadyToLand) {
				t.Errorf("bead after rejection: status=%s assignee=%q labels=%v, want %s in_progress with %s",
					b.Status, b.Assignee, b.Labels, tc.owner, tc.label)
			}
			if len(alerts) != 1 || !strings.HasPrefix(alerts[0], "rejected:gt-abc:") || !strings.Contains(alerts[0], tc.owner) {
				t.Errorf("attention items = %v, want one keyed rejected:gt-abc naming %s", alerts, tc.owner)
			}
		})
	}
}
