package land

import (
	"context"
	"testing"

	"github.com/steveyegge/gastown/internal/testutil"
)

// roundsCapture records the rounds text the review is handed and answers with a verdict.
type roundsCapture struct {
	rounds  string
	verdict Verdict
}

// Review satisfies Reviewer; Land calls ReviewBead, which carries the rounds.
func (c *roundsCapture) Review(_ context.Context, _, _, _ string) (Verdict, error) {
	return c.verdict, nil
}

func (c *roundsCapture) ReviewBead(_ context.Context, in ReviewInput) (Verdict, error) {
	c.rounds = in.RoundsText
	return c.verdict, nil
}

// TestRoundsDegradeTheLandingOverARefusedLedger: an id-less finding makes the
// ledger one Render refuses (gt-2rvuze), and that refusal costs the landing its
// rounds, never the landing itself: the review is handed no rounds text
// (gt-3r76hl). The review running, the log line and the completed landing are
// TestRoundsOMRulesDegradesTheLanding's to assert.
func TestRoundsDegradeTheLandingOverARefusedLedger(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	l := f.lander()
	l.RoundsDir = testutil.PrivateTempDir(t)
	// A finding with no id: om's ParseRounds requires one, so Render refuses
	// the ledger that records it.
	if err := (&RoundsLedger{OutDir: l.RoundsDir, Bead: f.work.BeadID}).
		Append(1, "head0", []Finding{{Path: "a.go", Title: "first"}}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	capture := &roundsCapture{verdict: Verdict{Verdict: VerdictApprove, Score: 0.9}}
	l.Reviewer = capture
	if _, err := l.Land(context.Background(), f.work); err != nil {
		t.Fatalf("Land: %v", err)
	}
	if capture.rounds != "" {
		t.Errorf("review rounds text = %q, want empty: a refused ledger hands om no rounds", capture.rounds)
	}
}
