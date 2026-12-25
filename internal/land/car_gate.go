package land

import (
	"context"
	"fmt"
	"time"
)

// reviewed is what the om review leaves for the gate: its verdict, how long om
// took and whether it was retried, whether the overseer waived the head, and
// the reuse suffix of the stage line.
type reviewed struct {
	verdict      Verdict
	omTime       time.Duration
	omRetried    bool
	waived       bool
	reusedSuffix string
}

// gated is what the candidate gate leaves for the finish: its result, the
// status context CI reported, and the candidate gate's run, whose pushed
// branch is discarded if the landing ends.
type gated struct {
	res       GateResult
	ciContext string
	cand      *CandidateResult
}

// gateCar runs the candidate gate for a car whose om review passed. A red gate
// refuses the landing unless the pin copy (tryPinCopy) lands a pin commit that
// the second gate on it passes; a gate that reaches no verdict refuses too
// (dv-2t4cs, option A2).
func (l *Lander) gateCar(ctx context.Context, c *car, r reviewed) (gated, error) {
	w, wt, dir, merged, base, issue := c.w, c.wt, c.dir, c.merged, c.base, c.issue
	// om passed, so the candidate is pushed and its CI waited on. A red gate
	// after an om pass is a gate refusal: the om verdict is already recorded
	// on the bead, and it counts no review round.
	l.stage(w, StageCI)
	gateCtx, gateDone := l.Slow.watch(ctx, l, w, dir, StageCI, merged)
	var (
		gateRes   GateResult
		gateErr   error
		ciContext string
		// candRes is the candidate gate's run: the branch it pushed is
		// discarded if the gate ends the landing.
		candRes *CandidateResult
	)
	if c.stored != nil {
		// A stored run is rendered, not gated: no candidate gate runs, so there
		// is no commit to announce as about to be gated (gt-kbzz2i).
		run := *c.stored
		candRes = &run
		gateRes, gateErr = l.renderCandidate(w, run, 0)
	} else {
		// The candidate is announced just before its gate runs, so the hook sees
		// the commit being gated ahead of the verdict (gt-49dh3n).
		if l.CandidateBuilt != nil {
			l.CandidateBuilt(w, merged)
		}
		run, ciVerdict, err := l.candidateGate(gateCtx, wt, dir, w, merged)
		candRes, gateRes, gateErr = &run, ciVerdict, err
		// A passed run at another sha adopted a remote candidate:
		// CandidateGate.Run adopts only when adoptableCandidate proved it has
		// the same parents and tree as the rebuilt merge (gt-ki68xf), so
		// merging that sha is the same change on the same base and needs no
		// new git call to prove it descends from base. c.merged and
		// CandidateHead move only for a passed run, so a red run's refusal
		// still names the sha handed to the gate. The sha becomes a merge head
		// and a git argument, so only a full lowercase hex object name is
		// taken; any other shape is refused.
		if err == nil && run.State == CandidatePassed && run.SHA != "" && run.SHA != c.merged {
			if (len(run.SHA) != 40 && len(run.SHA) != 64) || !isHexSHA(run.SHA) {
				gateErr = &InfraError{Stage: "gate", Err: fmt.Errorf("the candidate gate passed %q, which is not a full hex commit sha", run.SHA)}
			} else {
				rebuilt := c.merged
				c.merged = run.SHA
				c.w.CandidateHead = run.SHA
				l.logf("%s: merging the adopted candidate %s (rebuilt %s)", c.w.BeadID, shortSHA(run.SHA), shortSHA(rebuilt))
			}
		}
	}
	ciContext = ciGateContext(gateRes)
	gateDone()
	if gateErr != nil {
		// om ran and its time is logged even though the gate never reached a
		// verdict, as the red path logs it.
		l.logf("%s: %s", c.w.BeadID, stageTimes(gateRes, r.omTime, r.omRetried)+r.reusedSuffix)
		l.discardCandidate(ctx, c.w, candRes)
		return gated{}, gateErr
	}
	if gateRes.Err != nil {
		return gated{}, &InfraError{Stage: "gate", Err: gateRes.Err}
	}
	stageLine := stageTimes(gateRes, r.omTime, r.omRetried)
	if r.waived {
		stageLine += ", om skipped (overseer-reviewed)"
	}
	stageLine += r.reusedSuffix
	l.logf("%s: %s", c.w.BeadID, stageLine)
	if !gateRes.Passed {
		commit, refusal := l.tryPinCopy(c, *candRes)
		pinLine := ""
		if commit != "" {
			// A pin commit is the new merged commit: the gate runs once more on
			// it, and that one run alone decides the landing (dv-2t4cs, option
			// A2). w2 clears PendingGate so the second run reads its own status,
			// not a previous attempt's.
			l.stage(c.w, StageCI)
			w2 := c.w
			w2.PendingGate = ""
			gctx, gdone := l.Slow.watch(ctx, l, w2, dir, StageCI, commit)
			run, second, err := l.candidateGate(gctx, c.wt, c.dir, w2, commit)
			gdone()
			if err != nil {
				l.discardCandidate(ctx, c.w, &run)
				return gated{}, err
			}
			if !second.Passed {
				gateRes, candRes = second, &run
				pinLine = fmt.Sprintf("pin copy applied (%s to %s) and the second gate still failed", shortSHA(c.merged), shortSHA(commit))
			} else {
				// The second run pushed the same branch as the first, so
				// discarding its result cleans up both. c.merged moves only once
				// the patch-id read lands: a failed landing keeps the commit the
				// first gate judged.
				patchID, err := c.wt.PatchID(c.base, commit)
				if err != nil {
					l.discardCandidate(ctx, c.w, &run)
					return gated{}, &InfraError{Stage: "patch-id", Err: err}
				}
				c.merged = commit
				c.patchID = patchID
				l.logf("%s: %s", c.w.BeadID, stageTimes(second, r.omTime, r.omRetried)+r.reusedSuffix)
				if err := l.Beads.AppendNotes(c.w.BeadID, "pin copy: the gate's pin-check digests were copied into the pin by commit "+shortSHA(commit)); err != nil {
					l.logf("%s: could not append the pin copy note (%v)", c.w.BeadID, err)
				}
				return gated{res: second, ciContext: ciGateContext(second), cand: &run}, nil
			}
		}
		reason, tail := "gate failed on the merged tree: "+gateRes.Summary(), gateRes.FailureTail()
		if len(gateRes.Steps) > 0 {
			reason = fmt.Sprintf("the candidate gate %s failed on the merged tree", gateRes.Steps[0].Command)
		}
		switch {
		case pinLine != "":
			tail += "\n" + pinLine
		case refusal != "":
			if tail != "" {
				tail += "\n"
			}
			tail += refusal
		}
		l.discardCandidate(ctx, c.w, candRes)
		// The refusal carries the verdict it followed, though that verdict
		// approved: no block records an approval, so the next review reads the
		// findings here or runs cold on the unchanged diff (gt-g8otg). The
		// approval is marked too, so a clean approve still answers its round
		// and the walk does not reach an older review (gt-xal5q). A waived
		// head and a review that reached no verdict leave both empty.
		// base is the target tip the merged tree was built on: the gate judged
		// that tree, so a later target tip is what lifts a resubmission.
		rej := &Rejection{Kind: RejectGate, Rework: true, Reason: reason, GateTail: tail, GateLog: candRes.GateLog,
			Findings: r.verdict.Findings, Approved: r.verdict.Verdict == VerdictApprove, TargetTip: base}
		return gated{}, l.reject(ctx, issue, c.w, rej, nil)
	}
	return gated{res: gateRes, ciContext: ciContext, cand: candRes}, nil
}
