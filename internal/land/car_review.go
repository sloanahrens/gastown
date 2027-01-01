package land

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/git"
)

// reviewCar runs the om review for a car's merge candidate and refuses the
// landing when the review rejects it or reaches no verdict. It returns the
// verdict for the gate and the finish.
func (l *Lander) reviewCar(ctx context.Context, c *car) (reviewed, error) {
	w, issue, g, wt, dir, base, merged := c.w, c.issue, c.g, c.wt, c.dir, c.base, c.merged
	var (
		verdict   Verdict
		reviewErr error
		comments  []beads.Comment
		used      []AcceptedRisk
		omTime    time.Duration
		omRetried bool
		// deferRecords is set when a stacked member's reused verdict passes: its
		// review records are handed back for LandBatch to write once the batch merges.
		deferRecords bool
		// rekey re-keys a reused verdict's stored record on the rounds text
		// writeRecords leaves, so a retry after a rebuild race reuses the verdict
		// again; it is nil unless the verdict was reused, and runs only once the
		// landing passes.
		rekey func()
	)
	// reusedSuffix is the ", om reused (...)" stage suffix when the om stage
	// reused a stored review; it is empty when om ran or the head was waived.
	var reusedSuffix string
	// reusedRec is the stored record a reused om verdict came from; it is nil
	// when om ran or the head was waived. A record commentReused cannot use is
	// commented the way a nil one is.
	var reusedRec *AheadRecord
	// reviewStart opens the window the review leaves on the work bead: it
	// covers the overseer check and the om attempt alike, so a waiver is
	// timed like a review.
	reviewStart := time.Now()
	// A waiver counts only on a crew/ branch: a seat can write the label and
	// note straight to Dolt, but cannot push a crew/ branch.
	released := WaiverHonoured(issue, w.Branch, w.Head)
	// The overseer's verdict stands in for om for a workflow change or a diff
	// that touches only paths the base .om-overseer-paths lists; any other
	// reviewed head has its .om.json hold released, but om still reviews it. A
	// read that fails leaves the head unwaived and om runs.
	waived := false
	if released {
		ok, err := waiverCoversWorkflow(g, base, merged)
		if err != nil {
			l.logf("%s: reading the changed paths for the .forgejo/ waiver check: %v", w.BeadID, err)
		}
		waived = err == nil && ok
	}
	if (w.StoredOnly || c.reuseOnly) && (waived || l.Ahead == nil) {
		// A stored-only or reuse-only pass consumes a stored verdict and nothing
		// else: a waived head or no store ends it here, before the om config
		// refusal and the reuse lookup.
		return reviewed{}, ErrNoStoredVerdict
	}
	// A landing that changes a held .forgejo/ path waits for the overseer before
	// om runs or any candidate is pushed. It comes before the waiver
	// branch, so an OVERSEER REVIEWED note does not lift it.
	if rej := l.workflowHoldRejection(g, base, merged, w); rej != nil {
		return reviewed{}, l.reject(ctx, issue, w, rej, nil)
	}
	// An acceptance box that cites a Go test found in neither tree refuses the
	// landing before om runs, for a reviewed head and an overseer-waived one.
	if rej, err := namedTestRejection(g, issue, base, merged); err != nil {
		return reviewed{}, err
	} else if rej != nil {
		return reviewed{}, l.reject(ctx, issue, w, rej, nil)
	}
	if waived {
		// The overseer reviewed this exact head in place of om, which could
		// not return a verdict: record that and do not pay for om
		// again. The gate below still runs.
		verdict = Verdict{Verdict: VerdictOverseerPrefix + shortSHA(w.Head)}
	} else {
		// A landing that changes the gate's own recipe, or edits the root
		// .om.json, changes the bar om judges the head against, so its head
		// waits for the overseer before om runs; the overseer's review of this
		// head releases those holds, and om still reviews the head.
		if !released {
			if rej := l.gateRecipeRejection(g, base, merged, w.Head, w.BeadID); rej != nil {
				return reviewed{}, l.reject(ctx, issue, w, rej, nil)
			}
			if rej := l.omConfigRejection(g, base, merged, w.Head, w.BeadID); rej != nil {
				return reviewed{}, l.reject(ctx, issue, w, rej, nil)
			}
		}
		l.stage(w, StageOM)
		omCtx, omDone := l.Slow.watch(ctx, l, w, dir, StageOM, "")
		// The input is assembled by the helper ReviewAhead calls too, so the
		// pool's review is made for the input this stage would hand om.
		// A lenient read never fails: the read it could not make
		// is logged and the review still judges the diff.
		in, readComments, risks, err := l.reviewInputFor(issue, w, base, merged, dir, g, false)
		if err != nil {
			return reviewed{}, &InfraError{Stage: "review input", Err: err}
		}
		comments = readComments
		used = risks
		// A stored review may stand in for om. On a hit the verdict is
		// the record's, stamped with the om its key names, and no review runs. A
		// miss, or an answer reuseAhead could not give, runs om as it does with no
		// store; reuseAhead has logged why. An unknown answer is never a hit.
		rec, key, reused, reuseErr := l.reuseAhead(omCtx, g, wt, w, in, base, merged)
		if c.reuseOnly && (reuseErr != nil || !reused) {
			// A batch member stands only on a reusable stored verdict; any other
			// answer leaves it for its own landing and keeps the record.
			omDone()
			return reviewed{}, ErrNoStoredVerdict
		}
		if w.StoredOnly {
			// A stored-only pass runs nothing itself: it consumes a stored
			// rejection and nothing else, falling through to the reject path
			// below exactly as a fresh rejection would. An approve
			// waits for the bead's own turn; an unknown answer keeps the record
			// and a definite miss deletes it. Every case but the rejection ends
			// the pass with ErrNoStoredVerdict, so om never runs and no gate starts.
			switch {
			case reuseErr != nil:
				omDone()
				return reviewed{}, ErrNoStoredVerdict
			case !reused:
				if err := l.Ahead.Delete(w.BeadID); err != nil {
					omDone()
					return reviewed{}, &InfraError{Stage: "stored review", Err: err}
				}
				omDone()
				return reviewed{}, ErrNoStoredVerdict
			case !rec.rejecting():
				omDone()
				return reviewed{}, ErrNoStoredVerdict
			}
		}
		reused = reused && reuseErr == nil
		if reused {
			verdict = rec.Verdict
			verdict.Version = key.OMVersion
			reusedRec = &rec
			omDone()
			// Re-key the stored record on the rounds text writeRecords leaves so
			// a retry reuses it again; other inputs stay so a new comment misses.
			rekey = func() {
				again := in
				again.RoundsText = l.roundsText(w.BeadID)
				newKey, _, keyErr := l.reviewKey(ctx, g, wt, w, again, base, merged)
				if keyErr == nil {
					stored, ok, getErr := l.Ahead.Get(w.BeadID)
					// A record deleted since the reuse is a failed re-key.
					if getErr == nil && !ok {
						getErr = errors.New("no stored record")
					}
					if getErr == nil {
						stored.InputDigest = newKey.InputDigest
						getErr = l.Ahead.Put(stored)
					}
					keyErr = getErr
				}
				if keyErr != nil {
					l.logf("%s: the stored review could not be re-keyed (%v); a retry will run om", w.BeadID, keyErr)
				}
			}
			// A stacked member whose reused verdict passes writes nothing here: the
			// batch writes its records after the merge, so a batch that falls back
			// leaves the rounds text, and the review input it names, unchanged.
			deferRecords = c.reuseOnly && verdict.Verdict != VerdictRequestChanges && findingsRejection(verdict) == nil
			if !deferRecords {
				l.recordAcceptedRisks(w, used)
			}
			reusedSuffix = omReusedSuffix(time.Duration(rec.ReviewSecs*float64(time.Second)), l.now().Sub(rec.ReviewedAt))
		} else {
			// The usage window opens with the review it measures; it
			// is read from the landing's clock, so a test can fix it.
			usageStart := l.now()
			verdict, reviewErr = l.review(omCtx, in)
			// Each no-verdict attempt's reply goes on the bead, the first here and
			// the retry below, so it outlives the pod's temp files.
			l.commentNoVerdictReply(w, 1, reviewErr)
			// One flaky om run must not cost an escalation and a hand review:
			// an execution error on an ordinary tree is retried once,
			// inside this same om stage. A timeout, an infra error and a verdict
			// that arrived are final, and so is an execution error on a tree past
			// the size bound, which is deterministic and would fail the same way
			// again.
			omRetried = errors.Is(reviewErr, ErrOMExecution) && omCtx.Err() == nil && !l.omDiffPastBound(g, base, merged)
			if omRetried {
				l.logf("%s: om review returned no verdict (%s); retrying once", w.BeadID, reviewErrorReason(reviewErr))
				verdict, reviewErr = l.review(omCtx, in)
				l.commentNoVerdictReply(w, 2, reviewErr)
			}
			if reviewErr == nil {
				verdict = l.rescoreBorderline(omCtx, verdict, in)
			}
			omDone()
			omTime = time.Since(reviewStart)
			usageEnd := l.now()
			l.recordAcceptedRisks(w, used)
			if l.UsageSink != nil {
				l.UsageSink(ctx, ReviewUsage{BeadID: w.BeadID, Rig: w.Rig, Dir: dir, Start: usageStart, End: usageEnd})
			}
		}
	}
	if reviewErr == nil && verdict.Verdict != VerdictApprove && verdict.Verdict != VerdictRequestChanges && verdict.Verdict != VerdictSkipped && !strings.HasPrefix(verdict.Verdict, VerdictOverseerPrefix) {
		reviewErr = fmt.Errorf("reviewer returned no verdict (%q)", verdict.Verdict)
	}
	if reviewErr != nil && released && ctx.Err() == nil {
		// The overseer reviewed this head and om returned no verdict: the
		// overseer's verdict stands, recorded on the bead first.
		line := fmt.Sprintf("OM NO VERDICT: overseer verdict stands for head %s: %s",
			NoteField(w.Head), reviewErrorReason(reviewErr))
		if err := l.Beads.Update(w.BeadID, beads.UpdateOptions{AppendNotes: line}); err != nil {
			return reviewed{}, &InfraError{Stage: "record fallback", Err: err}
		}
		verdict = Verdict{Verdict: VerdictOverseerPrefix + shortSHA(w.Head)}
		reviewErr = nil
	}
	if reviewErr != nil {
		if ctx.Err() != nil || (!l.ReviewErrorLands && !l.ReviewErrorRejects) {
			l.logf("%s: %s", w.BeadID, stageTimesCISkipped(omNoVerdictStage, omTime, omRetried)+reusedSuffix)
			return reviewed{}, &InfraError{Stage: "review", Err: reviewErr}
		}
		if !l.ReviewErrorLands && !l.landsUnreviewed(issue) {
			l.logf("%s: %s", w.BeadID, stageTimesCISkipped(omRejectedStage, omTime, omRetried)+reusedSuffix)
			rej := &Rejection{Kind: RejectReview, Rework: false,
				Reason: l.reviewErrorRejectionReason(wt, base, merged, reviewErr)}
			return reviewed{}, l.reject(ctx, issue, w, rej, nil)
		}
		verdict = Verdict{Verdict: VerdictErrorPrefix + reviewErrorReason(reviewErr), Version: verdict.Version}
		l.logf("%s: WARNING om review did not run (%v); the candidate goes on to its gate with om_verdict %q", w.BeadID, reviewErr, verdict.Verdict)
	}
	// The review is over and this is its verdict, whatever the branches below
	// do with the landing: the work bead gets the one line that ties it to the
	// review, written before either the rejection or the merge. The
	// findings decide the approval's fate before the line is written, so an
	// approval they bounce is logged as the rejection it is.
	findingsRej := findingsRejection(verdict)
	reviewEnd := time.Now()
	writeRecords := func() {
		l.logReview(issue, w, comments, g, base, merged, verdict, findingsRej != nil)
		l.logRounds(issue, w, comments, verdict)
		// A reused verdict is commented in the form that names its stored review; a
		// record too incomplete for that form falls back to commentVerdict's rather
		// than going uncommented.
		if reusedRec == nil || !l.commentReused(w, verdict, *reusedRec) {
			l.commentVerdict(w, verdict, reviewStart, reviewEnd)
		}
	}
	if !deferRecords {
		writeRecords()
	}
	if verdict.Verdict == VerdictRequestChanges {
		l.logf("%s: %s", w.BeadID, stageTimesCISkipped(omRejectedStage, omTime, omRetried)+reusedSuffix)
		rej := &Rejection{Kind: RejectReview, Rework: true, Reason: fmt.Sprintf("om requested changes (score %.2f, %d finding(s))", verdict.Score, len(verdict.Findings))}
		return reviewed{}, l.reject(ctx, issue, w, rej, &verdict)
	}
	// An approving verdict is a score and a set of findings, and the findings
	// refuse the landing too: a major inside the approving band would otherwise
	// land on its score alone. The candidate is never pushed for
	// either refusal, so no gate run pays for it.
	if rej := findingsRej; rej != nil {
		l.logf("%s: %s", w.BeadID, stageTimesCISkipped(omRejectedStage, omTime, omRetried)+reusedSuffix)
		return reviewed{}, l.reject(ctx, issue, w, rej, &verdict)
	}
	if err := ctx.Err(); err != nil {
		return reviewed{}, &InfraError{Stage: "push", Err: err}
	}
	if deferRecords {
		records := func() {
			l.recordAcceptedRisks(w, used)
			writeRecords()
		}
		return reviewed{verdict: verdict, omTime: omTime, omRetried: omRetried, waived: waived, reusedSuffix: reusedSuffix, records: records}, nil
	}
	if rekey != nil {
		rekey()
	}
	return reviewed{verdict: verdict, omTime: omTime, omRetried: omRetried, waived: waived, reusedSuffix: reusedSuffix}, nil
}

// waiverCoversWorkflow reports whether the diff from from to to is one the
// overseer's verdict stands in for om on: it changes a path heldForgejoPaths
// returns, or only paths the root .om-overseer-paths names at from. The list
// is read at from, never at to, so a branch cannot widen its own list; a
// missing list is empty and any other read error is returned, leaving the head
// unwaived.
func waiverCoversWorkflow(g Repo, from, to string) (bool, error) {
	paths, err := g.DiffNameOnly(from, to)
	if err != nil {
		return false, err
	}
	if len(heldForgejoPaths(paths)) > 0 {
		return true, nil
	}
	list, err := g.ShowFileAtRev(from, overseerPathsFile)
	if errors.Is(err, git.ErrNotAtRef) {
		list = ""
	} else if err != nil {
		return false, err
	}
	return overseerOnlyPaths(paths, list), nil
}
