package land

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
)

// deletingMerger embeds a Merger and records each DeleteSource call.
type deletingMerger struct {
	Merger
	calls []Work
}

func (m *deletingMerger) DeleteSource(_ context.Context, w Work) {
	m.calls = append(m.calls, w)
}

// TestLandBatchDeletesLowerSourceBranches: a landed batch hands DeleteSource
// only gt-one, even when its record fails; a failed gate or read-back none.
func TestLandBatchDeletesLowerSourceBranches(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		cand       CandidateResult
		merge      func(MergeRequest) error
		recordFail bool
		wantErr    bool
		wantMerge  int
		wantCalls  int
	}{
		{name: "landed", cand: CandidateResult{State: CandidatePassed, Context: "ci / gate (push)"}, wantMerge: 1, wantCalls: 1},
		{name: "record fails", cand: CandidateResult{State: CandidatePassed, Context: "ci / gate (push)"}, recordFail: true, wantMerge: 1, wantCalls: 1},
		{name: "gate fails", cand: CandidateResult{State: CandidateFailed, Context: "ci / gate (push)", Tail: "--- FAIL: TestThing\n", Pushed: true}},
		{name: "read-back fails", cand: CandidateResult{State: CandidatePassed, Context: "ci / gate (push)"}, merge: func(MergeRequest) error { return nil }, wantErr: true, wantMerge: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bw := newBatchWorld(t)
			bw.l.Candidate = &fakeCandidate{res: tc.cand}
			bw.f.merger.fn = tc.merge
			if tc.recordFail {
				bw.l.Landings.write = func(*os.File, []byte) (int, error) { return 0, errors.New("disk full") }
			}
			w1, w2 := addTwoWorks(t, bw)
			dm := &deletingMerger{Merger: bw.f.merger}
			bw.l.Merger = dm
			_, err := bw.l.LandBatch(context.Background(), []Work{w1, w2})
			if (err != nil) != tc.wantErr || len(bw.f.merger.calls) != tc.wantMerge {
				t.Fatalf("LandBatch = %v, merges = %d; want error %v, %d merges", err, len(bw.f.merger.calls), tc.wantErr, tc.wantMerge)
			}
			if len(dm.calls) != tc.wantCalls || (tc.wantCalls == 1 && (dm.calls[0].BeadID != w1.BeadID || dm.calls[0].Branch != w1.Branch || dm.calls[0].Head != w1.Head)) {
				t.Fatalf("DeleteSource calls = %+v; want %d, gt-one at branch %q head %s", dm.calls, tc.wantCalls, w1.Branch, w1.Head)
			}
		})
	}
}

// addTwoWorks seeds two disjoint stored-approved works on main's tip.
func addTwoWorks(t *testing.T, bw *batchWorld) (Work, Work) {
	t.Helper()
	return bw.addWork(t, "gt-one", "polecat/one/gt-one+x1", bw.f.base, map[string]string{"g1.txt": "one\n"}, true),
		bw.addWork(t, "gt-two", "polecat/two/gt-two+x1", bw.f.base, map[string]string{"g2.txt": "two\n"}, true)
}

// TestLandBatchLandsTheStackWithOneGate: one gate at the top merge, one merge
// to it, and each member recorded with its own commit, base, patch-id and the
// batch's bead ids.
func TestLandBatchLandsTheStackWithOneGate(t *testing.T) {
	t.Parallel()
	bw := newBatchWorld(t)
	cand := &fakeCandidate{res: CandidateResult{State: CandidatePassed, Context: "ci / gate (push)"}}
	bw.l.Candidate = cand
	w1, w2 := addTwoWorks(t, bw)
	out, err := bw.l.LandBatch(context.Background(), []Work{w1, w2})
	if err != nil || len(out) != 2 || out[0].Work.BeadID != "gt-one" || out[1].Work.BeadID != "gt-two" {
		t.Fatalf("LandBatch = %+v, %v; want one outcome per work in order", out, err)
	}
	top := out[1].Result.LandedCommit
	if len(cand.calls) != 1 || cand.calls[0].BeadID != "gt-two" || cand.calls[0].CandidateHead != top || len(bw.f.merger.calls) != 1 {
		t.Fatalf("gate calls = %+v, merges = %+v; want one of each at the top %s", cand.calls, bw.f.merger.calls, top)
	}
	m := bw.f.merger.calls[0]
	if out[0].Result.LandedCommit == "" || out[0].Result.LandedCommit == top || m.Work.BeadID != "gt-two" || m.Head != top || m.Verdict.Verdict != VerdictApprove || m.GateContext != "ci / gate (push)" {
		t.Errorf("landed = %q, %q, merge = %+v; want distinct commits and gt-two at %s with its verdict and gate context", out[0].Result.LandedCommit, top, m, top)
	}
	if got := bw.f.originMain(); got != top {
		t.Errorf("origin/main = %s; want the top merge %s", got, top)
	}
	if out[0].Result.Base != bw.f.base || out[1].Result.Base != out[0].Result.LandedCommit || out[0].Result.PatchID == "" || out[0].Result.PatchID == out[1].Result.PatchID {
		t.Errorf("bases = %s, %s and patch ids = %q, %q; want %s, %s and distinct ids", out[0].Result.Base, out[1].Result.Base, out[0].Result.PatchID, out[1].Result.PatchID, bw.f.base, out[0].Result.LandedCommit)
	}
	batch := []string{"gt-one", "gt-two"}
	lines := bw.f.landingLines()
	if len(lines) != 2 {
		t.Fatalf("landings file holds %d records; want 2", len(lines))
	}
	for i, o := range out {
		var rec LandingRecord
		if err := json.Unmarshal([]byte(lines[i]), &rec); err != nil {
			t.Fatalf("decoding landing record %d: %v", i, err)
		}
		if o.Left || o.Err != nil || !o.Result.Gate.Passed || !slices.Equal(o.Result.BatchBeads, batch) || rec.BeadID != o.Work.BeadID || rec.LandedCommit != o.Result.LandedCommit || rec.Base != o.Result.Base || rec.PatchID != o.Result.PatchID || !slices.Equal(rec.BatchBeads, batch) {
			t.Errorf("outcome %d = %+v, record = %+v; want its own commit, base, patch-id and batch beads %v", i, o, rec, batch)
		}
	}
}

// TestLandBatchLandsNothing: every refusal leaves each member ready to land
// and main unchanged.
func TestLandBatchLandsNothing(t *testing.T) {
	t.Parallel()
	pass := CandidateResult{State: CandidatePassed, Context: "ci / gate (push)"}
	tests := []struct {
		name          string
		cand          CandidateResult
		unreviewed    bool
		merge         func(MergeRequest) error
		wantErr       string // "", "merge pull request", "refusal", "read-back"
		wantCalls     int
		wantMerges    int
		wantDiscarded int
		wantLine      string
	}{
		{name: "gate does not pass", cand: CandidateResult{State: CandidateFailed, Context: "ci / gate (push)", Tail: "--- FAIL: TestThing\n", Pushed: true}, wantCalls: 1, wantDiscarded: 1},
		{name: "empty gate context", cand: CandidateResult{State: CandidatePassed}, wantErr: "merge pull request", wantCalls: 1},
		{name: "merge refused", cand: pass, wantErr: "refusal", wantCalls: 1, wantMerges: 1, wantDiscarded: 1, merge: func(MergeRequest) error {
			return &MergeRefusedError{Err: errors.New("not ready to be merged")}
		}},
		{name: "read-back fails", cand: pass, wantErr: "read-back", wantCalls: 1, wantMerges: 1, merge: func(MergeRequest) error { return nil }},
		{name: "fewer than two members", cand: pass, unreviewed: true,
			wantLine: "gt-one: batch: left for its own turn: no other work stacked"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bw := newBatchWorld(t)
			cand := &fakeCandidate{res: tc.cand}
			bw.l.Candidate = cand
			bw.f.merger.fn = tc.merge
			w1 := bw.addWork(t, "gt-one", "polecat/one/gt-one+x1", bw.f.base, map[string]string{"g1.txt": "one\n"}, true)
			w2 := bw.addWork(t, "gt-two", "polecat/two/gt-two+x1", bw.f.base, map[string]string{"g2.txt": "two\n"}, !tc.unreviewed)
			var log strings.Builder
			bw.l.Out = &log
			out, err := bw.l.LandBatch(context.Background(), []Work{w1, w2})
			switch tc.wantErr {
			case "":
				if err != nil {
					t.Errorf("LandBatch = %v; want no error", err)
				}
			case "refusal":
				var refused *MergeRefusedError
				if !errors.As(err, &refused) {
					t.Errorf("LandBatch = %v; want the merger's refusal", err)
				}
			default:
				var infra *InfraError
				if !errors.As(err, &infra) || infra.Stage != tc.wantErr || (tc.wantErr == "read-back" && !errors.Is(err, ErrReadBack)) {
					t.Errorf("LandBatch = %v; want an *InfraError at stage %q", err, tc.wantErr)
				}
			}
			if len(out) != 2 || out[0].Work.BeadID != "gt-one" || out[1].Work.BeadID != "gt-two" {
				t.Fatalf("outcomes = %+v; want one per work in order", out)
			}
			for _, o := range out {
				if tc.wantErr == "read-back" {
					if o.Left || !errors.Is(o.Err, ErrReadBack) || o.Result.LandedCommit != "" {
						t.Errorf("outcome = %+v; want an ErrReadBack outcome with nothing landed", o)
					}
				} else if !o.Left || o.Err != nil || o.Result.LandedCommit != "" {
					t.Errorf("outcome = %+v; want Left with nothing written", o)
				}
				if b := bw.bead(t, o.Work.BeadID); b.Status != "hooked" || !beads.HasLabel(b, LabelReadyToLand) || strings.Contains(b.Notes, LandingNoteMarker) {
					t.Errorf("bead %s changed: status=%s labels=%v notes=%q", o.Work.BeadID, b.Status, b.Labels, b.Notes)
				}
			}
			if got := bw.f.originMain(); got != bw.f.base || len(bw.f.landingLines()) != 0 {
				t.Errorf("main = %s, landings = %q; want %s and no record", got, bw.f.landingLines(), bw.f.base)
			}
			if len(cand.calls) != tc.wantCalls || len(bw.f.merger.calls) != tc.wantMerges || len(cand.discarded) != tc.wantDiscarded {
				t.Errorf("gate calls = %d, merges = %d, discarded = %v; want %d, %d, %d", len(cand.calls), len(bw.f.merger.calls), cand.discarded, tc.wantCalls, tc.wantMerges, tc.wantDiscarded)
			}
			if tc.wantLine != "" && !strings.Contains(log.String(), tc.wantLine) {
				t.Errorf("log = %q; want %q", log.String(), tc.wantLine)
			}
		})
	}
}

// TestLandBatchRecordFailure: a member whose record fails after the merge is
// a *RecordError in its outcome while the other members record.
func TestLandBatchRecordFailure(t *testing.T) {
	t.Parallel()
	bw := newBatchWorld(t)
	bw.l.Candidate = &fakeCandidate{res: CandidateResult{State: CandidatePassed, Context: "ci / gate (push)"}}
	w1, w2 := addTwoWorks(t, bw)
	calls := 0
	bw.l.Landings.write = func(f *os.File, b []byte) (int, error) {
		calls++
		if calls == 2 {
			return 0, errors.New("disk full")
		}
		return f.Write(b)
	}
	out, err := bw.l.LandBatch(context.Background(), []Work{w1, w2})
	if err != nil || len(out) != 2 || out[0].Err != nil || out[0].Left || out[1].Left {
		t.Fatalf("LandBatch = %+v, %v; want gt-one recorded and gt-two's record failed", out, err)
	}
	var recErr *RecordError
	if !errors.As(out[1].Err, &recErr) || recErr.Result.LandedCommit != out[1].Result.LandedCommit || out[1].Result.LandedCommit == "" {
		t.Fatalf("gt-two error = %T %v; want a *RecordError carrying the landing %s", out[1].Err, out[1].Err, out[1].Result.LandedCommit)
	}
	if b := bw.bead(t, w1.BeadID); b.Status != "closed" || !strings.Contains(b.Notes, LandingNoteMarker) {
		t.Errorf("gt-one: status=%s notes=%q; want closed with its landing note", b.Status, b.Notes)
	}
	if b := bw.bead(t, w2.BeadID); b.Status == "closed" || !beads.HasLabel(b, LabelReadyToLand) {
		t.Errorf("gt-two: status=%s labels=%v; want it left ready to land", b.Status, b.Labels)
	}
}

// reviewRecordCounts counts the reviews log lines, rounds and om verdict
// comments the review left on bead id.
func reviewRecordCounts(t *testing.T, f *landFixture, reviews *ReviewsFile, roundsDir, id string) (lines, rounds, verdicts int) {
	t.Helper()
	recs, err := reviews.Since(time.Time{})
	comments, cerr := f.bd.Comments(id)
	if err != nil || cerr != nil {
		t.Fatalf("review records of %s: %v, %v", id, err, cerr)
	}
	for _, rec := range recs {
		if rec.BeadID == id {
			lines++
		}
	}
	for _, c := range comments {
		if strings.HasPrefix(strings.TrimSpace(c.Text), "om ") {
			verdicts++
		}
	}
	return lines, len(renderedOf(t, &RoundsLedger{OutDir: roundsDir, Bead: id}, 0)), verdicts
}

// TestLandBatchFallbackWritesNoReviewRecords: a batch that does not land writes
// no review record for its members, so each one's own landing reuses its stored
// review and runs no om.
func TestLandBatchFallbackWritesNoReviewRecords(t *testing.T) {
	t.Parallel()
	pass := CandidateResult{State: CandidatePassed, Context: "ci / gate (push)"}
	tests := []struct {
		name     string
		cand     CandidateResult
		merge    func(MergeRequest) error
		unstored bool // the second work has no stored review, so one member stacks
	}{
		{name: "gate fails", cand: CandidateResult{State: CandidateFailed, Context: "ci / gate (push)", Tail: "--- FAIL: TestThing\n", Pushed: true}},
		{name: "merge refused", cand: pass, merge: func(MergeRequest) error { return &MergeRefusedError{Err: errors.New("not ready to be merged")} }},
		{name: "one member stacks", cand: pass, unstored: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bw := newBatchWorld(t)
			reviews := reviewsFileIn(t)
			bw.l.Reviews, bw.l.RoundsDir = reviews, t.TempDir()
			bw.l.Candidate, bw.f.merger.fn = &fakeCandidate{res: tc.cand}, tc.merge
			w1 := bw.addWork(t, "gt-one", "polecat/one/gt-one+x1", bw.f.base, map[string]string{"g1.txt": "one\n"}, true)
			w2 := bw.addWork(t, "gt-two", "polecat/two/gt-two+x1", bw.f.base, map[string]string{"g2.txt": "two\n"}, !tc.unstored)
			if _, err := bw.l.LandBatch(context.Background(), []Work{w1, w2}); (err != nil) != (tc.merge != nil) {
				t.Fatalf("LandBatch error = %v; want one only for the refused merge", err)
			}
			for _, w := range []Work{w1, w2} {
				if lines, rounds, verdicts := reviewRecordCounts(t, bw.f, reviews, bw.l.RoundsDir, w.BeadID); lines+rounds+verdicts != 0 {
					t.Errorf("%s after the batch: %d line(s), %d round(s), %d comment(s); want none", w.BeadID, lines, rounds, verdicts)
				}
			}
			bw.l.Candidate, bw.f.merger.fn = &fakeCandidate{res: pass}, nil
			landing := []Work{w1}
			if !tc.unstored {
				landing = append(landing, w2)
			}
			for _, w := range landing {
				bw.f.base = bw.f.originMain()
				if res, err := bw.l.Land(context.Background(), w); err != nil || res.LandedCommit == "" {
					t.Errorf("Land(%s) = %+v, %v; want it landed", w.BeadID, res, err)
				}
			}
			if n := len(bw.f.review.calls); n != 0 {
				t.Errorf("om ran %d time(s); want 0", n)
			}
		})
	}
}

// TestLandBatchWritesEachMembersReviewRecords: a batch that merges writes one
// reviews line, round and verdict comment for each member, and keeps them when
// the read-back fails after the merge.
func TestLandBatchWritesEachMembersReviewRecords(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		merge   func(MergeRequest) error
		wantErr bool
	}{
		{name: "landed"},
		{name: "read-back fails", merge: func(MergeRequest) error { return nil }, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bw := newBatchWorld(t)
			reviews := reviewsFileIn(t)
			bw.l.Reviews, bw.l.RoundsDir = reviews, t.TempDir()
			bw.l.Candidate = &fakeCandidate{res: CandidateResult{State: CandidatePassed, Context: "ci / gate (push)"}}
			bw.f.merger.fn = tc.merge
			w1, w2 := addTwoWorks(t, bw)
			if _, err := bw.l.LandBatch(context.Background(), []Work{w1, w2}); (err != nil) != tc.wantErr {
				t.Fatalf("LandBatch error = %v; want an error %v", err, tc.wantErr)
			}
			for _, w := range []Work{w1, w2} {
				if lines, rounds, verdicts := reviewRecordCounts(t, bw.f, reviews, bw.l.RoundsDir, w.BeadID); lines != 1 || rounds != 1 || verdicts != 1 {
					t.Errorf("%s: %d line(s), %d round(s), %d comment(s); want one of each", w.BeadID, lines, rounds, verdicts)
				}
			}
		})
	}
}

// TestLandBatchRecordsAcceptedRisks: a landed batch records the accepted risk
// gt-one's reused review was given once, on gt-one alone, and raises one alert
// for the head it reviewed; a batch whose gate fails records neither.
func TestLandBatchRecordsAcceptedRisks(t *testing.T) {
	t.Parallel()
	pass := CandidateResult{State: CandidatePassed, Context: "ci / gate (push)"}
	fail := CandidateResult{State: CandidateFailed, Context: "ci / gate (push)", Tail: "--- FAIL: TestThing\n", Pushed: true}
	tests := []struct {
		name   string
		cand   CandidateResult
		landed bool
	}{
		{name: "landed", cand: pass, landed: true},
		{name: "gate fails", cand: fail},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bw := newBatchWorld(t)
			bw.l.Candidate = &fakeCandidate{res: tc.cand}
			var keys []string
			bw.l.AcceptedRiskAlert = func(key, _ string) error {
				keys = append(keys, key)
				return nil
			}
			w1, w2 := addTwoWorks(t, bw)
			if err := bw.f.bd.AddCommentAs(w1.BeadID, "town/crew/overseer", "ACCEPTED-RISK: the shared lock is approved by design"); err != nil {
				t.Fatal(err)
			}
			// The accepted-risk text is part of the review key, so gt-one's
			// approve is stored again for the record carrying the comment.
			if err := bw.store.Put(reuseAskRecord(bw.key(t, w1), bw.f.base, bw.l.now().Add(-time.Minute))); err != nil {
				t.Fatal(err)
			}
			out, err := bw.l.LandBatch(context.Background(), []Work{w1, w2})
			if err != nil || len(out) != 2 {
				t.Fatalf("LandBatch = %+v, %v; want one outcome per work and no error", out, err)
			}
			for i, o := range out {
				if o.Left == tc.landed || o.Err != nil || (o.Result.LandedCommit != "") != tc.landed {
					t.Fatalf("outcome %d = %+v; want landed %v, left %v, no error", i, o, tc.landed, !tc.landed)
				}
			}
			for _, w := range []Work{w1, w2} {
				want := 0
				if tc.landed && w.BeadID == w1.BeadID {
					want = 1
				}
				issue := bw.bead(t, w.BeadID)
				if got := strings.Count(issue.Notes, AcceptedRiskUsedMarker); got != want {
					t.Errorf("%s carries %d %s notes, want %d; notes:\n%s", w.BeadID, got, AcceptedRiskUsedMarker, want, issue.Notes)
				}
			}
			var wantKeys []string
			if tc.landed {
				wantKeys = []string{"accepted-risk:" + w1.BeadID + ":" + shortSHA(w1.Head)}
			}
			if !slices.Equal(keys, wantKeys) {
				t.Errorf("attention keys = %q, want %q", keys, wantKeys)
			}
			if !tc.landed {
				// The member the failed batch left behind lands alone once the
				// gate passes, and that landing records the risk the batch deferred.
				bw.l.Candidate = &fakeCandidate{res: pass}
				if res, err := bw.l.Land(context.Background(), w1); err != nil || res.LandedCommit == "" {
					t.Fatalf("Land(%s) = %+v, %v; want it landed", w1.BeadID, res, err)
				}
				if got := strings.Count(bw.bead(t, w1.BeadID).Notes, AcceptedRiskUsedMarker); got != 1 {
					t.Errorf("%s carries %d %s notes, want 1", w1.BeadID, got, AcceptedRiskUsedMarker)
				}
				if want := []string{"accepted-risk:" + w1.BeadID + ":" + shortSHA(w1.Head)}; !slices.Equal(keys, want) {
					t.Errorf("attention keys after the fallback = %q, want %q", keys, want)
				}
			}
		})
	}
}
