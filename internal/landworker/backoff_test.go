package landworker

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/land"
)

// pushRefusedErr is the failure that motivated the rule: the candidate's push
// is refused by a hook, the worker backs off and retries, and nothing else
// says the landing is failing (gt-fn9e6.37).
func pushRefusedErr() error {
	return &land.InfraError{Stage: "push", Err: errors.New("the pre-push hook refused land/gt-abc")}
}

type fakeBackoff struct {
	mu     sync.Mutex
	states []land.BackoffState
}

func (f *fakeBackoff) Write(st land.BackoffState) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.states = append(f.states, st)
	return nil
}

func (f *fakeBackoff) last(t *testing.T) land.BackoffState {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.states) == 0 {
		t.Fatal("the worker wrote no backoff snapshot")
	}
	return f.states[len(f.states)-1]
}

// escalateRecorder collects the escalations a pass raises, and the general
// failing-landing clears, in the order they arrive.
type escalateRecorder struct {
	mu       sync.Mutex
	failing  []string
	cleared  []string
	escalate []string
}

func (r *escalateRecorder) failingRaise(beadID, message string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failing = append(r.failing, beadID+": "+message)
}

func (r *escalateRecorder) clear(beadID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cleared = append(r.cleared, beadID)
}

func (r *escalateRecorder) specs() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.failing...)
}

func (r *escalateRecorder) clears() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.cleared...)
}

func (r *escalateRecorder) general() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.escalate...)
}

// TestPassRepeatedFailuresEscalateEachAttemptAndClearOnLanding: a landing failing at
// any stage raises one escalation per failed attempt naming the stage and the
// error, and the bead's landing clears it (gt-fn9e6.44).
func TestPassRepeatedFailuresEscalateEachAttemptAndClearOnLanding(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t)
		h.seedReady(t, "gt-abc")
		rec := &escalateRecorder{}
		h.w.FailingEscalate = rec.failingRaise
		h.w.FailingClear = rec.clear
		h.lander.fn = func(int, land.Work) (land.Result, error) { return land.Result{}, pushRefusedErr() }

		for i := 0; i < DefaultFailingEscalateAfter+2; i++ {
			h.w.Pass(context.Background())
			synctest.Wait()
			// Every failure after a park ran out is a new run and as loud as the
			// first: one escalation per failed attempt, never a silent retry.
			want := i + 1
			if got := rec.specs(); len(got) != want {
				t.Fatalf("after %d failures: %d escalations (%v), want %d", i+1, len(got), got, want)
			}
			h.now = h.now.Add(infraParkWait)
		}
		got := rec.specs()[0]
		for _, want := range []string{"gt-abc", "FAILED", "push", "the pre-push hook refused land/gt-abc"} {
			if !strings.Contains(got, want) {
				t.Fatalf("escalation %q; want it to name %q", got, want)
			}
		}

		// The bead lands: the run of failures is over, so the escalation closes.
		h.lander.fn = nil
		h.w.Pass(context.Background())
		synctest.Wait()
		if c := rec.clears(); len(c) != 1 || c[0] != "gt-abc" {
			t.Fatalf("clears %v; want the landed bead cleared once", c)
		}
	})
}

// TestPassRejectionEndsTheFailureRun: a rejection ends the run of failures as
// a landing does, so the escalation closes and a resubmitted bead's failures
// count from one again (gt-fn9e6.44).
func TestPassRejectionEndsTheFailureRun(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t)
		h.seedReady(t, "gt-abc")
		rec := &escalateRecorder{}
		h.w.FailingEscalate = rec.failingRaise
		h.w.FailingClear = rec.clear
		h.lander.fn = func(int, land.Work) (land.Result, error) { return land.Result{}, pushRefusedErr() }
		for i := 0; i < DefaultFailingEscalateAfter; i++ {
			h.w.Pass(context.Background())
			synctest.Wait()
			h.now = h.now.Add(infraParkWait)
		}
		if got := rec.specs(); len(got) != 1 {
			t.Fatalf("escalations %v; want one for the run of %d failures", got, DefaultFailingEscalateAfter)
		}

		h.lander.fn = func(int, land.Work) (land.Result, error) {
			return land.Result{}, &land.Rejection{Kind: land.RejectGate, Reason: "gate failed on the merged tree", Rework: true}
		}
		h.w.Pass(context.Background())
		synctest.Wait()
		if c := rec.clears(); len(c) != 1 || c[0] != "gt-abc" {
			t.Fatalf("clears %v; want the rejected bead cleared once", c)
		}
	})
}

// TestPassCISilenceDoesNotAlsoEscalateGenerally: a bead that escalated for its
// candidate gate's silence has raised its escalation for this run of failures,
// so the general rule stays quiet at the same count (gt-fn9e6.44).
func TestPassCISilenceDoesNotAlsoEscalateGenerally(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t)
		h.seedReady(t, "gt-abc")
		rec := &escalateRecorder{}
		h.w.Escalate = func(_ string, _ string, message string) {
			rec.mu.Lock()
			defer rec.mu.Unlock()
			rec.escalate = append(rec.escalate, message)
		}
		h.w.FailingEscalate = rec.failingRaise
		h.lander.fn = func(int, land.Work) (land.Result, error) { return land.Result{}, ciSilenceErr() }

		for i := 0; i < DefaultCISilenceEscalateAfter+2; i++ {
			h.w.Pass(context.Background())
			synctest.Wait()
			h.now = h.now.Add(infraParkWait)
		}
		if got := rec.general(); len(got) != DefaultCISilenceEscalateAfter+2 || !strings.Contains(got[0], "candidate gate") {
			t.Fatalf("CI silence escalations %v; want one per attempt, each naming the candidate gate", got)
		}
		if got := rec.specs(); len(got) != 0 {
			t.Fatalf("general escalations %v; want none beside the silence one", got)
		}
	})
}

// TestWriteBackoffNamesTheFailingLanding: the snapshot the dashboard and the
// health field read carries the bead, the stage, the run of failures, the
// next try and the error's first line, and drops the bead once it lands
// (gt-fn9e6.44).
func TestWriteBackoffNamesTheFailingLanding(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	backoff := &fakeBackoff{}
	h.w.Backoff = backoff
	h.lander.fn = func(int, land.Work) (land.Result, error) {
		return land.Result{}, &land.InfraError{Stage: "push", Err: errors.New("refused\nsecond line")}
	}

	h.w.Pass(context.Background())
	snap := backoff.last(t)
	if snap.Rig != "gastown" || !snap.At.Equal(h.now) {
		t.Fatalf("snapshot %+v; want the rig and the pass's clock", snap)
	}
	if len(snap.Beads) != 1 {
		t.Fatalf("snapshot %+v; want one failing landing", snap)
	}
	got := snap.Beads[0]
	if got.BeadID != "gt-abc" || got.Stage != "push" || got.Failures != 1 || !got.NextTry.Equal(h.now.Add(infraParkWait)) {
		t.Fatalf("record %+v; want gt-abc at push, 1 failure, next try in %s", got, infraParkWait)
	}
	if got.Error != "landing failed at push: refused" {
		t.Fatalf("error %q; want the error's first line alone", got.Error)
	}

	// A successful landing is not a failure waiting to be retried.
	h.lander.fn = nil
	h.now = h.now.Add(infraParkWait)
	h.w.Pass(context.Background())
	if snap := backoff.last(t); len(snap.Beads) != 0 {
		t.Fatalf("snapshot %+v; want the landed bead gone", snap)
	}
}

// TestWriteBackoffEmptyOnAHealthyRig: a rig whose landings all succeed writes
// an empty snapshot, which is what tells its readers nothing is failing.
func TestWriteBackoffEmptyOnAHealthyRig(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	backoff := &fakeBackoff{}
	h.w.Backoff = backoff

	h.w.Pass(context.Background())
	snap := backoff.last(t)
	if snap.Rig != "gastown" || len(snap.Beads) != 0 {
		t.Fatalf("snapshot %+v; want an empty one for the rig", snap)
	}
}

// TestErrorLine: the record and the health detail carry one bounded line, cut
// on a rune boundary so a multi-byte error cannot be split into invalid text.
func TestErrorLine(t *testing.T) {
	t.Parallel()
	if got := errorLine(nil); got != "" {
		t.Errorf("errorLine(nil) = %q, want empty", got)
	}
	if got := errorLine(errors.New("first line\nsecond line")); got != "first line" {
		t.Errorf("errorLine = %q, want the first line", got)
	}
	got := errorLine(errors.New(strings.Repeat("é", maxErrorLine+10)))
	if n := len([]rune(got)); n != maxErrorLine {
		t.Errorf("errorLine is %d runes, want %d", n, maxErrorLine)
	}
	if !utf8.ValidString(got) {
		t.Errorf("errorLine split a rune: %q", got)
	}
}

// TestWriteBackoffHoldsOnlyWaitingBeads: a bead whose retry has come due is
// the next pass's work, not a landing that is still backing off.
func TestWriteBackoffHoldsOnlyWaitingBeads(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	backoff := &fakeBackoff{}
	h.w.Backoff = backoff
	h.lander.fn = func(int, land.Work) (land.Result, error) { return land.Result{}, pushRefusedErr() }
	h.w.Pass(context.Background())

	// Past the backoff: the retry is the next pass's work, not a landing
	// still waiting, so the record leaves the snapshot.
	h.now = h.now.Add(infraParkWait + time.Minute)
	h.w.writeBackoff()
	if snap := backoff.last(t); len(snap.Beads) != 0 {
		t.Fatalf("snapshot %+v; want the due retry gone", snap)
	}
}

// TestPassInfraFailureFailsLoudAtOnceAndParks: a landing that fails on
// infrastructure is announced on the bead and escalated on its FIRST failure,
// and is not retried by any later pass inside infraParkWait: a failure fails
// loud and stops, so the cause is fixed rather than retried on a timer (be-4sgb
// failed six times in a row on a missing BEADS_DIR).
func TestPassInfraFailureFailsLoudAtOnceAndParks(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t)
		h.seedReady(t, "gt-abc")
		rec := &escalateRecorder{}
		h.w.FailingEscalate = rec.failingRaise
		h.lander.fn = func(int, land.Work) (land.Result, error) {
			return land.Result{}, &land.InfraError{Stage: "merge", Err: errors.New("gtwrap: the call sets no BEADS_DIR")}
		}

		h.w.Pass(context.Background())
		synctest.Wait()
		if got := rec.specs(); len(got) != 1 || !strings.Contains(got[0], "BEADS_DIR") {
			t.Fatalf("after the first failure: escalations %v; want exactly one naming the cause", got)
		}
		comments := h.comments(t, "gt-abc")
		if len(comments) != 1 || !strings.Contains(comments[0], "parked") {
			t.Fatalf("comments %q; want one notice saying the bead is parked", comments)
		}
		// The notice and the escalation name the operator's unpark: a daemon
		// restart is not the only way out of the park (gt-2q0jwr).
		for _, tc := range []struct{ what, text string }{
			{"escalation", rec.specs()[0]},
			{"notice", comments[0]},
		} {
			if !strings.Contains(tc.text, LabelLandingRetry) {
				t.Errorf("%s %q; want it to name %s as the unpark", tc.what, tc.text, LabelLandingRetry)
			}
		}

		// Every later pass inside the park window leaves the bead alone.
		for _, wait := range []time.Duration{time.Minute, time.Hour, 20 * time.Hour} {
			h.now = h.now.Add(wait)
			h.w.Pass(context.Background())
		}
		if len(h.lander.calls) != 1 {
			t.Fatalf("landed %d times inside the park; want the one failed attempt and no retry", len(h.lander.calls))
		}

		// A restart (the worker's state is in memory) ends the park: a daemon that
		// carries the fix lands the bead again.
		h.w.state, h.w.memo = nil, nil
		h.w.Pass(context.Background())
		if len(h.lander.calls) != 2 {
			t.Fatalf("landed %d times after a restart; want the parked bead tried again", len(h.lander.calls))
		}
	})
}

// TestPassInfraParkHoldsWhateverTheBeadsUpdatedAt: anyone's write to a parked
// bead — a comment, a label, a status change — moves its updated_at, which the
// outcome memo keys on, so the memo alone lifts the park at the next pass. The
// park holds anyway, and the ready bead beside it keeps landing (gt-5phoiv).
func TestPassInfraParkHoldsWhateverTheBeadsUpdatedAt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-parked")
	h.seedReady(t, "gt-other")
	h.lander.fn = func(_ int, w land.Work) (land.Result, error) {
		if w.BeadID == "gt-parked" {
			return land.Result{}, &land.InfraError{Stage: "merge", Err: errors.New("gtwrap: the call sets no BEADS_DIR")}
		}
		return land.Result{LandedCommit: "cccccccccc", PatchID: "pppppppppp"}, nil
	}
	h.w.Pass(context.Background())
	if n := h.landedTimes("gt-parked"); n != 1 {
		t.Fatalf("the parked bead was landed %d times in the first pass; want the one failed attempt", n)
	}
	if n := h.landedTimes("gt-other"); n != 1 {
		t.Fatalf("the bead beside it was landed %d times in the first pass; want once", n)
	}
	// A write moves the parked bead's row before each later pass.
	for i, moved := range []string{"2026-09-30T12:01:00Z", "2026-09-30T12:02:00Z"} {
		h.now = h.now.Add(2 * time.Minute)
		h.reseedRow(t, "gt-parked", moved)
		h.w.Pass(context.Background())
		if n := h.landedTimes("gt-parked"); n != 1 {
			t.Fatalf("after the parked bead's row moved to %s it was landed %d times; want the park to hold", moved, n)
		}
		if n := h.landedTimes("gt-other"); n != i+2 {
			t.Fatalf("after the parked bead's row moved to %s the bead beside it was landed %d times; want once per pass", moved, n)
		}
	}
}

// TestPassInfraParkExpiryStartsANewRun: a failure after the clock passes the
// park is a new run — counted from one and escalated again — not a silent
// retry inside the old run (gt-5phoiv).
func TestPassInfraParkExpiryStartsANewRun(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	escalations := make(chan string, 2)
	h.w.FailingEscalate = func(_ string, message string) { escalations <- message }
	h.lander.fn = func(int, land.Work) (land.Result, error) {
		return land.Result{}, &land.InfraError{Stage: "merge", Err: errors.New("gtwrap: the call sets no BEADS_DIR")}
	}
	h.w.Pass(context.Background())
	if got := waitEscalation(t, escalations, "the first failure"); !strings.Contains(got, "failure 1 in this run") {
		t.Fatalf("first escalation %q; want failure 1 of the run", got)
	}
	h.now = h.now.Add(infraParkWait + time.Minute)
	h.w.Pass(context.Background())
	if got := waitEscalation(t, escalations, "the failure after the park ran out"); !strings.Contains(got, "failure 1 in this run") {
		t.Fatalf("escalation after the park ran out %q; want failure 1 of the new run", got)
	}
}

// TestPassLandingRetryLabelEndsTheRunAndClearsThePark: the operator's
// gt:landing-retry label drops the parked run, leaving no park and landing the
// bead on the same pass. The one failed attempt wrote one PARKED line naming
// that label (gt-5phoiv, gt-2q0jwr).
func TestPassLandingRetryLabelEndsTheRunAndClearsThePark(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-parked")
	logs := h.captureLogs()
	h.lander.fn = func(n int, _ land.Work) (land.Result, error) {
		if n == 1 {
			return land.Result{}, &land.InfraError{Stage: "merge", Err: errors.New("gtwrap: the call sets no BEADS_DIR")}
		}
		return land.Result{LandedCommit: "cccccccccc", PatchID: "pppppppppp"}, nil
	}
	h.w.Pass(context.Background())
	if !h.w.parked("gt-parked") {
		t.Fatalf("after its infrastructure failure gt-parked is not parked")
	}
	var parked []string
	for _, line := range *logs {
		if strings.Contains(line, "PARKED") {
			parked = append(parked, line)
		}
	}
	if len(parked) != 1 || !strings.Contains(parked[0], LabelLandingRetry) {
		t.Fatalf("PARKED log lines %q; want one naming %s", parked, LabelLandingRetry)
	}
	if err := h.bd.Update("gt-parked", beads.UpdateOptions{AddLabels: []string{LabelLandingRetry}}); err != nil {
		t.Fatal(err)
	}
	h.w.Pass(context.Background())
	if h.w.parked("gt-parked") || h.landedTimes("gt-parked") != 2 {
		t.Fatalf("after %s gt-parked stays parked with %d landings; want the park gone and the bead landed",
			LabelLandingRetry, h.landedTimes("gt-parked"))
	}
}

// waitEscalation waits up to ten seconds for one escalation on ch and fails
// the test naming what it waited for when none arrives, so a missing alert
// fails the test instead of hanging it.
func waitEscalation(t *testing.T, ch <-chan string, what string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	select {
	case got := <-ch:
		return got
	case <-ctx.Done():
		t.Fatalf("%s: no escalation arrived", what)
		return ""
	}
}

// TestPassStaleParkDoesNotHoldALaterBackoff: a run-out park holds nothing (gt-5nhzhw).
func TestPassStaleParkDoesNotHoldALaterBackoff(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.lander.fn = func(n int, _ land.Work) (land.Result, error) {
		if n == 1 {
			return land.Result{}, pushRefusedErr()
		}
		return land.Result{}, &land.InfraError{Stage: "read-back", Err: land.ErrReadBack}
	}
	h.w.Pass(context.Background())
	h.now = h.now.Add(infraParkWait + time.Minute)
	h.w.Pass(context.Background())
	h.now = h.now.Add(time.Minute)
	h.reseedRow(t, "gt-abc", "2026-09-30T13:00:00Z")
	h.w.Pass(context.Background())
	if n := h.landedTimes("gt-abc"); n != 3 {
		t.Fatalf("gt-abc was attempted %d times; want the backoff to end at the row write after the park ran out", n)
	}
}

// landedTimes counts the landing attempts the fake lander saw for id.
func (h *harness) landedTimes(id string) int {
	n := 0
	for _, c := range h.lander.calls {
		if c.BeadID == id {
			n++
		}
	}
	return n
}

// reseedRow rewrites id's list row with a later updated_at, as any write to
// the bead (a comment, a label, a status change) does.
func (h *harness) reseedRow(t *testing.T, id, updatedAt string) {
	t.Helper()
	is, err := h.bd.Show(id)
	if err != nil || is == nil {
		t.Fatalf("reading %s to move its row: %v", id, err)
	}
	moved := *is
	moved.UpdatedAt = updatedAt
	moved.Comments = nil
	h.bd.Seed(moved)
}
