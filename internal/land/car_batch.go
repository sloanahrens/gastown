package land

import (
	"context"
	"errors"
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

// BatchOutcome is a work that did not join a stack: Left means nothing was
// written and it lands in its own turn; otherwise Result and Err are what a
// normal landing would have returned.
type BatchOutcome struct {
	Work   Work
	Result Result
	Err    error
	Left   bool
}

// stackBatch stacks works as one landing, each merged on the one before and
// reviewed only from its stored om verdict. It returns the stacked members in
// order, one outcome per work that did not join, and the worktree cleanup.
func (l *Lander) stackBatch(ctx context.Context, works []Work) (members []batchMember, outcomes []BatchOutcome, cleanup func()) {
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
		if broken {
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
		if len(p.riskPaths) > 0 || p.storedConflict || beads.HasLabel(p.issue, batchRevertLabel) || l.batchStoredConflict(w) {
			out(w, true, Result{}, nil)
			continue
		}
		paths, err := p.g.DiffNameOnly(p.base, w.Head)
		if err != nil {
			out(w, false, Result{}, &InfraError{Stage: "batch paths", Err: err})
			continue
		}
		shared := slices.ContainsFunc(paths, func(path string) bool { return stacked[path] })
		if shared {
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
			cur := l.openLanding(dir, env)
			merged, mergeErr := mergeWork(cur, w, prev)
			if mergeErr != nil || merged.Rejection != nil {
				// A later member's conflict or error leaves it, writing no rejection.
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
	return ok && rec.Outcome == aheadOutcomeConflict
}
