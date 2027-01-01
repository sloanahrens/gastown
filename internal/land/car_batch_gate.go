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
	l.stage(c.w, StageCI)
	gctx, gateDone := l.Slow.watch(ctx, l, c.w, c.dir, StageCI, c.merged)
	run = l.Candidate.Run(gctx, c.wt, c.dir, c.w, c.merged)
	gateDone()
	if run.Err != nil {
		return fail(gateFailReason(run.Err.Error(), run.Tail))
	}
	switch {
	case run.State != CandidatePassed:
		return fail(gateFailReason(fmt.Sprintf("candidate gate did not pass (state %d)", run.State), run.Tail))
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
	ids := make([]string, len(members))
	for i, m := range members {
		ids[i] = m.car.w.BeadID
	}
	l.logf("%s: batch: gate passed in %s for %s", c.w.BeadID, time.Since(start).Round(time.Second), strings.Join(ids, ","))
	gate = GateResult{Passed: true, Steps: []StepResult{{Name: StageCI, Command: run.Context, Elapsed: time.Since(start), Tail: run.Tail}}}
	return run, gate, true
}

// maxGateFailNames caps the failed tests a batch gate failure names.
const maxGateFailNames = 5

// gateFailReason appends up to maxGateFailNames tests ParseTestFailures reads
// in tail to reason, as names only; the tail itself is never logged.
func gateFailReason(reason, tail string) string {
	fails := ParseTestFailures(tail)
	if len(fails) == 0 {
		return reason
	}
	names := make([]string, 0, min(len(fails), maxGateFailNames))
	for _, f := range fails[:min(len(fails), maxGateFailNames)] {
		names = append(names, f.Package+"."+f.Test)
	}
	return reason + "; failed: " + strings.Join(names, ", ")
}
