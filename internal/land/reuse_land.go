package land

import (
	"context"
	"fmt"
	"time"
)

// reuseAhead answers whether the landing may reuse the review stored for w
// instead of running om again (gt-5cfuf2). A nil Ahead turns the question off:
// no key is computed and no record is read.
//
// hit is true only when the store has a record, its outcome is a verdict,
// ReuseMiss finds nothing against the work's current key, and the rig's bar at
// base can be read. On a hit the verdict goes through applyBar against today's
// bar, so a stored approve below it comes back as request_changes, unless the
// input is a follow-up (in.FollowUp), or the stored review was itself a rework
// round (Verdict.Rework: its om argv carried --prior-findings), approved with
// only minor and info findings, as reviewOnce makes (gt-dz7a2d, gt-rta88o,
// gt-fez0de). The previous round's open blocking findings are carried into
// it too (openPriors, gt-4r42bd).
// rec is that record, so a caller reads the verdict and a miss can name the
// record it refused. key is the work's current key whenever it could be
// computed, hit or miss.
//
// err is non-nil only when the answer is unknown: the key could not be computed,
// the record could not be read, the base's ancestry or the diff since it could
// not be read, or the bar could not be read. A caller must then neither reuse
// the record nor delete it. A record that simply does not match is a miss with a
// nil error.
//
// Every miss that had a record and every error logs one line through l.Out
// naming the bead and the reason. A missing record and a nil Ahead log nothing.
func (l *Lander) reuseAhead(ctx context.Context, g, wt Repo, w Work, in ReviewInput, base, merged string) (rec AheadRecord, key ReviewKey, hit bool, err error) {
	if l.Ahead == nil {
		return AheadRecord{}, ReviewKey{}, false, nil
	}
	key, touched, err := l.reviewKey(ctx, g, wt, w, in, base, merged)
	if err != nil {
		l.logf("%s: the stored review is not reused: the review key could not be computed (%v)", w.BeadID, err)
		return AheadRecord{}, ReviewKey{}, false, err
	}
	rec, ok, err := l.Ahead.Get(w.BeadID)
	if err != nil {
		l.logf("%s: the stored review is not reused: the record could not be read (%v)", w.BeadID, err)
		return AheadRecord{}, key, false, err
	}
	if !ok {
		return AheadRecord{}, key, false, nil
	}
	// A conflict record is a merge attempt that reached no verdict, so it is
	// nothing to reuse: the landing keeps its own conflict rejection.
	if rec.Outcome != aheadOutcomeVerdict {
		l.logf("%s: the stored review is not reused: the record is a merge conflict, not a verdict", w.BeadID)
		return rec, key, false, nil
	}
	if reason := ReuseMiss(g, rec, key, base, touched, l.aheadNow()); reason != "" {
		l.logf("%s: the stored review is not reused: %s", w.BeadID, reason)
		// The base ancestry and diff checks are git reads: a failure there is
		// an unknown answer, so the caller must neither reuse nor delete the
		// record (gt-dreojy).
		switch reason {
		case missBaseUnreadable:
			return rec, key, false, fmt.Errorf("the base ancestry read failed (%s)", reason)
		case missDiffUnreadable:
			return rec, key, false, fmt.Errorf("the diff since the review's base failed (%s)", reason)
		}
		return rec, key, false, nil
	}
	bar, err := OMThresholdAt(g, base)
	if err != nil {
		l.logf("%s: the stored review is not reused: the rig's bar at %s could not be read (%v)", w.BeadID, shortSHA(base), err)
		return rec, key, false, err
	}
	rec.Verdict = openPriors(applyBar(rec.Verdict, bar, in.FollowUp), in.PriorFindings)
	return rec, key, true, nil
}

// storedOnlyConflictBeforeMerge answers, before a stored-only landing's merge,
// what the store's conflict record means for this pass (gt-1yvte7). current is
// true for a dated conflict record naming this bead and head and not dated after
// now: the merge then decides whether the conflict is still there. A conflict
// record for another head, an undated one, or one dated after now, cannot answer
// for this landing, so it is deleted and the pass ends with ErrNoStoredVerdict
// before any fetch or merge. A record the store cannot read is kept and ends the
// pass with the same sentinel: a failed read is unknown, and deleting it could
// throw away the record the bead's own landing needs. The bead's own landing runs
// without StoredOnly and finds a real conflict at the merge, so ending the pass
// loses nothing.
//
// A missing record, a verdict record and a lander with no store all answer
// (false, nil), so the landing runs as it did before (gt-6r4exl).
func (l *Lander) storedOnlyConflictBeforeMerge(w Work) (current bool, err error) {
	if !w.StoredOnly || l.Ahead == nil {
		return false, nil
	}
	rec, ok, err := l.Ahead.Get(w.BeadID)
	if err != nil {
		l.logf("%s: stored-only pass: the record could not be read (%v); keeping it", w.BeadID, err)
		return false, ErrNoStoredVerdict
	}
	if !ok || rec.Outcome != aheadOutcomeConflict {
		return false, nil
	}
	if storedConflictCurrent(rec, w, l.aheadNow()) {
		return true, nil
	}
	if err := l.Ahead.Delete(w.BeadID); err != nil {
		return false, &InfraError{Stage: "stored review", Err: err}
	}
	l.logf("%s: the stored conflict names another head, is undated, or is dated after now; deleted", w.BeadID)
	return false, ErrNoStoredVerdict
}

// storedConflictCurrent reports whether rec, a stored conflict, may answer for
// w's landing: Get has already checked it names w's bead, so it must name w's
// head and carry a review time not after now. Age is no reason to refuse it
// (gt-81wlri); an undated record or one dated in the future is not trusted, the
// fail-closed reading ReuseMiss gives the same fields.
func storedConflictCurrent(rec AheadRecord, w Work, now time.Time) bool {
	if rec.Head != w.Head || rec.ReviewedAt.IsZero() {
		return false
	}
	return !rec.ReviewedAt.After(now)
}
