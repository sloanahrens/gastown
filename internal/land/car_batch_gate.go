package land

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
)

// gateBatch gates a stacked batch once, on its top member's merge commit, which
// carries every lower member's change. It runs the candidate gate directly and
// never reports a red stack as a member's CI failure: the CI-failure hook writes
// repair beads, and a red stack is no one member's fault. Anything short of a
// pass discards the candidate and leaves every bead untouched, so the batch
// leaves nothing behind.
func (l *Lander) gateBatch(ctx context.Context, members []batchMember) (run CandidateResult, gate GateResult, pass bool) {
	if len(members) == 0 {
		l.logf("batch: gate: no members to gate")
		return run, gate, false
	}
	c := members[len(members)-1].car
	fail := func(reason string) (CandidateResult, GateResult, bool) {
		l.discardCandidate(ctx, c.w, &run)
		l.logf("%s: batch: gate failed: %s", c.w.BeadID, reason)
		return run, gate, false
	}
	start := time.Now()
	run = l.Candidate.Run(ctx, c.wt, c.dir, c.w, c.merged)
	if run.Err != nil {
		return fail(run.Err.Error())
	}
	switch {
	case run.State != CandidatePassed:
		return fail(fmt.Sprintf("candidate gate did not pass (state %d)", run.State))
	case run.SHA != "" && run.SHA != c.merged:
		return fail(fmt.Sprintf("candidate gate passed %s, not the stacked merge %s", shortSHA(run.SHA), shortSHA(c.merged)))
	}
	// A member withdrawn while the stack was gated must not land with it: the
	// re-read is the check finishCar makes on its single bead.
	for _, m := range members {
		id := m.car.w.BeadID
		cur, showErr := l.Beads.Show(id)
		if showErr != nil {
			return fail(fmt.Sprintf("reading member bead %s: %v", id, showErr))
		}
		if !beads.IssueStatus(strings.TrimSpace(cur.Status)).IsActionable() || !beads.HasLabel(cur, LabelReadyToLand) {
			return fail(fmt.Sprintf("member bead %s is not ready to land (status %s, %s present=%v)",
				id, cur.Status, LabelReadyToLand, beads.HasLabel(cur, LabelReadyToLand)))
		}
	}
	gate = GateResult{Passed: true, Steps: []StepResult{{Name: StageCI, Command: run.Context, Elapsed: time.Since(start), Tail: run.Tail}}}
	return run, gate, true
}
