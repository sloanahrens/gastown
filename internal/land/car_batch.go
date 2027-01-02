package land

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/steveyegge/gastown/internal/beads"
)

// batchRevertLabel is the red-main owner's revert marker: a revert lands in
// its own turn so an om outage never keeps main red.
const batchRevertLabel = "gt:revert"

// batchMember is one stacked member: its merge car and its stored review.
type batchMember struct {
	car      *car
	reviewed reviewed
}

// sourceDeleter is a Merger that deletes a landed member's source branch.
type sourceDeleter interface{ DeleteSource(context.Context, Work) }

var _ sourceDeleter = (*ForgejoMerger)(nil)

// BatchOutcome is a work that did not join a stack: Left means nothing was
// written and it lands in its own turn; otherwise Result and Err are what a
// normal landing would have returned.
type BatchOutcome struct {
	Work   Work
	Result Result
	Err    error
	Left   bool
}

// LandBatch lands every work it can stack in one landing; see LandBatchUpTo.
func (l *Lander) LandBatch(ctx context.Context, works []Work) ([]BatchOutcome, error) {
	return l.LandBatchUpTo(ctx, works, len(works))
}

// LandBatchUpTo lands a stack of works with one gate run: it stacks up to
// maxStack of the works, gates the top member's merge commit with gateBatch,
// merges that commit once through Merger, writes each member's review records,
// reads the commit back and records each member with recordLanded. The records
// wait for the merge, so a batch that does not merge leaves each stored review
// for its own landing. It returns one outcome per input work in works order: a
// work that did not join keeps stackUpTo's outcome, and every member of a batch
// that did not land is Left to land in its own turn. A merge error discards the
// candidate and returns the error; a forged status also rejects the top member
// and puts that rejection in its outcome. A failed read-back returns an
// *InfraError and puts it in every member's outcome. A failed record is a
// *RecordError in that member's outcome while the others record. DeleteSource
// then runs for every member but the top one when the Merger is a
// sourceDeleter.
func (l *Lander) LandBatchUpTo(ctx context.Context, works []Work, maxStack int) ([]BatchOutcome, error) {
	out := make([]BatchOutcome, len(works))
	slots := make(map[string][]int, len(works))
	for i, w := range works {
		out[i] = BatchOutcome{Work: w, Left: true}
		slots[w.BeadID] = append(slots[w.BeadID], i)
	}
	take := func(id string) int {
		q := slots[id]
		slots[id] = q[1:]
		return q[0]
	}
	members, outcomes, cleanup := l.stackUpTo(ctx, works, maxStack)
	defer cleanup()
	for _, o := range outcomes {
		out[take(o.Work.BeadID)] = o
	}
	if len(members) < 2 {
		if len(members) == 1 {
			l.batchLeft(members[0].car.w, "no other work stacked")
		}
		return out, nil
	}
	top := members[len(members)-1]
	run, gate, pass := l.gateBatch(ctx, members)
	if !pass {
		return out, nil
	}
	ciContext := ciGateContext(gate)
	if ciContext == "" {
		return out, &InfraError{Stage: "merge pull request",
			Err: errors.New("the batch gate reported no status context, so the merge's creator check has nothing to verify")}
	}
	if err := l.Merger.Merge(ctx, MergeRequest{Work: top.car.w, Head: top.car.merged,
		Verdict: top.reviewed.verdict, GateContext: ciContext,
		TargetHasCommit: l.targetHasCommit(top.car.g, top.car.w.Target)}); err != nil {
		l.discardCandidate(ctx, top.car.w, &run)
		var forged *ForgedStatusError
		if errors.As(err, &forged) {
			rej := &Rejection{Kind: RejectForgedStatus, Rework: false, Reason: forged.Reason}
			err = l.reject(ctx, top.car.issue, top.car.w, rej, nil)
			out[take(top.car.w.BeadID)] = BatchOutcome{Work: top.car.w, Err: err}
		}
		return out, err
	}
	for _, m := range members {
		if m.reviewed.records != nil {
			m.reviewed.records()
		}
	}
	if err := top.car.wt.VerifyPushedCommitReachableFromPushTarget(l.remote(), top.car.w.Target, top.car.merged); err != nil {
		rbErr := &InfraError{Stage: "read-back", Err: fmt.Errorf("%w: %v", ErrReadBack, err)}
		for _, m := range members {
			out[take(m.car.w.BeadID)] = BatchOutcome{Work: m.car.w, Err: rbErr}
		}
		return out, rbErr
	}
	batch := make([]string, len(members))
	for i, m := range members {
		batch[i] = m.car.w.BeadID
	}
	for _, m := range members {
		res := Result{LandedCommit: m.car.merged, PatchID: m.car.patchID, Base: m.car.base,
			Verdict: m.reviewed.verdict, Gate: gate, BatchBeads: batch}
		res, err := l.recordLanded(m.car.g, m.car.w, m.car.base, res)
		out[take(m.car.w.BeadID)] = BatchOutcome{Work: m.car.w, Result: res, Err: err}
	}
	if d, ok := l.Merger.(sourceDeleter); ok {
		for _, m := range members[:len(members)-1] {
			d.DeleteSource(ctx, m.car.w)
		}
	}
	return out, nil
}

// stackBatch stacks every work that can join; see stackUpTo.
func (l *Lander) stackBatch(ctx context.Context, works []Work) (members []batchMember, outcomes []BatchOutcome, cleanup func()) {
	return l.stackUpTo(ctx, works, len(works))
}

// stackUpTo stacks works as one landing, each merged on the one before and
// reviewed only from its stored om verdict, and stops at maxStack members. It
// returns the stacked members in order, one outcome per work that did not join,
// and the worktree cleanup. Once the stack is full, each later work is Left in
// list order with no check, merge, review read or log line.
func (l *Lander) stackUpTo(ctx context.Context, works []Work, maxStack int) (members []batchMember, outcomes []BatchOutcome, cleanup func()) {
	var (
		stacked               = map[string]bool{}
		dir, landing, restore string
		wt                    Repo
		remove                func()
		broken                bool
	)
	// out records a work that did not join and resets the worktree to the last
	// member's commit. A failed reset is logged; with a member stacked it also
	// ends the stack, because nothing more may be merged on a worktree that may
	// hold a left work's commit; with none stacked the worktree is dropped, so
	// the stack goes on.
	out := func(w Work, left bool, res Result, err error) {
		if wt != nil {
			if resetErr := wt.ResetHard(restore); resetErr != nil {
				l.logf("%s: batch: the worktree could not be reset (%v)", w.BeadID, resetErr)
				broken = len(members) > 0
			}
		}
		outcomes = append(outcomes, BatchOutcome{Work: w, Result: res, Err: err, Left: left})
	}
	for _, w := range works {
		// The cap comes first, so a full stack reads and logs nothing for the rest.
		if len(members) >= maxStack {
			outcomes = append(outcomes, BatchOutcome{Work: w, Left: true})
			continue
		}
		if broken {
			l.batchLeft(w, "an earlier worktree reset failed")
			outcomes = append(outcomes, BatchOutcome{Work: w, Left: true})
			continue
		}
		// A carried stored-only flag would hide a stored request for changes
		// and delete records the stack leaves alone.
		w.StoredOnly = false
		p, res, err := l.precheckCar(ctx, w)
		if p == nil {
			out(w, false, res, err)
			continue
		}
		switch {
		case len(p.riskPaths) > 0:
			l.batchLeft(w, "it changes a risk path")
			out(w, true, Result{}, nil)
			continue
		case p.storedConflict:
			l.batchLeft(w, "it has a stored conflict")
			out(w, true, Result{}, nil)
			continue
		case beads.HasLabel(p.issue, batchRevertLabel):
			l.batchLeft(w, "it is a revert")
			out(w, true, Result{}, nil)
			continue
		case l.batchStoredConflict(w):
			out(w, true, Result{}, nil)
			continue
		}
		paths, err := p.g.DiffNameOnly(p.base, w.Head)
		if err != nil {
			out(w, false, Result{}, &InfraError{Stage: "batch paths", Err: err})
			continue
		}
		if i := slices.IndexFunc(paths, func(path string) bool { return stacked[path] }); i >= 0 {
			l.batchLeft(w, fmt.Sprintf("it changes %s, which a stacked member changes", paths[i]))
			out(w, true, Result{}, nil)
			continue
		}
		var c *car
		if len(members) == 0 {
			c, remove, res, err = l.mergeCar(ctx, p.g, p.issue, w, p.base, p.storedConflict, 0)
			if c == nil {
				if remove != nil {
					remove()
					remove = nil
				}
				out(w, false, res, err)
				continue
			}
			dir, landing, wt, restore = c.dir, c.landingID, c.wt, c.base
		} else {
			prev := members[len(members)-1].car.merged
			env, envErr := l.landingCommitEnv(p.g, w)
			if envErr != nil {
				l.logf("%s: batch: the commit environment failed (%v); left for its own turn", w.BeadID, envErr)
				out(w, true, Result{}, nil)
				continue
			}
			below := make([]string, len(members))
			for i, m := range members {
				below[i] = m.car.w.BeadID
			}
			cur := l.openLanding(dir, env)
			merged, mergeErr := mergeWork(cur, w, prev, below...)
			if mergeErr != nil || merged.Rejection != nil {
				// A later member's conflict or error leaves it, writing no rejection.
				l.batchLeft(w, batchMergeReason(merged, mergeErr))
				out(w, true, Result{}, nil)
				continue
			}
			patchID, patchErr := cur.PatchID(prev, merged.Commit)
			if patchErr != nil {
				out(w, false, Result{}, &InfraError{Stage: "patch-id", Err: patchErr})
				continue
			}
			wt = cur
			c = &car{w: w, issue: p.issue, g: p.g, wt: cur, dir: dir, landingID: landing,
				base: prev, merged: merged.Commit, patchID: patchID}
		}
		c.w.CandidateBranch, c.w.CandidateHead = c.w.Candidate(), c.merged
		c.reuseOnly = true
		rv, reviewErr := l.reviewCar(WithLandingID(ctx, c.landingID), c)
		if reviewErr != nil {
			if errors.Is(reviewErr, ErrNoStoredVerdict) {
				l.batchLeft(w, l.noStoredReviewReason(w))
				out(w, true, Result{}, nil)
			} else {
				out(w, false, Result{}, reviewErr)
			}
			if len(members) == 0 {
				if remove != nil {
					remove()
					remove = nil
				}
				wt, restore, dir, landing = nil, "", "", ""
			}
			continue
		}
		members = append(members, batchMember{car: c, reviewed: rv})
		for _, path := range paths {
			stacked[path] = true
		}
		restore = c.merged
	}
	if remove == nil {
		return members, outcomes, func() {}
	}
	return members, outcomes, remove
}

// batchLeft logs why a work is left to land in its own turn.
func (l *Lander) batchLeft(w Work, reason string) {
	l.logf("%s: batch: left for its own turn: %s", w.BeadID, reason)
}

// batchMergeReason says why a later member did not merge onto the stack: its
// first conflicting file, or the stage of the git fault. The error's own text
// is left out, since it can carry git output.
func batchMergeReason(merged mergeOutcome, err error) string {
	if merged.Rejection != nil && len(merged.Rejection.Conflicting) > 0 {
		files := merged.Rejection.Conflicting
		return fmt.Sprintf("it conflicts with the stack in %s (%d file(s))", files[0], len(files))
	}
	var infra *InfraError
	if errors.As(err, &infra) {
		return fmt.Sprintf("it could not be merged onto the stack: the %s step failed", infra.Stage)
	}
	return "it could not be merged onto the stack"
}

// noStoredReviewAbsent is the reason when no review is stored or pending for the work.
const noStoredReviewAbsent = "no stored review exists (the ahead review has not started or not finished)"

// noStoredReviewReason names why a work with no stored review is left: no store
// or record, a record that does not fit this landing, or an unreadable record.
func (l *Lander) noStoredReviewReason(w Work) string {
	if l.Ahead == nil {
		return noStoredReviewAbsent
	}
	_, ok, err := l.Ahead.Get(w.BeadID)
	switch {
	case err != nil:
		return "its stored review cannot be read"
	case !ok:
		return noStoredReviewAbsent
	}
	return "its stored review does not fit this landing"
}

// batchStoredConflict reports a conflict record for w; an unreadable record is
// left for its own turn.
func (l *Lander) batchStoredConflict(w Work) bool {
	if l.Ahead == nil {
		return false
	}
	rec, ok, err := l.Ahead.Get(w.BeadID)
	if err != nil {
		l.logf("%s: batch: the stored review could not be read (%v); left for its own turn", w.BeadID, err)
		return true
	}
	if ok && rec.Outcome == aheadOutcomeConflict {
		l.batchLeft(w, "it has a stored conflict")
		return true
	}
	return false
}
