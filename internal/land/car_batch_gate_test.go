package land

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

// TestGateBatchPasses: one gate run, on the top commit, and pass is true.
func TestGateBatchPasses(t *testing.T) {
	t.Parallel()
	bw := newBatchWorld(t)
	w1 := bw.addWork(t, "gt-one", "polecat/one/gt-one+x1", bw.f.base, map[string]string{"g1.txt": "one\n"}, true)
	w2 := bw.addWork(t, "gt-two", "polecat/two/gt-two+x1", bw.f.base, map[string]string{"g2.txt": "two\n"}, true)
	members, outcomes, cleanup := bw.l.stackBatch(context.Background(), []Work{w1, w2})
	defer cleanup()
	if len(members) != 2 || len(outcomes) != 0 {
		t.Fatalf("stacked members = %d, outcomes = %+v; want 2 members and no outcome", len(members), outcomes)
	}
	cand := &fakeCandidate{res: CandidateResult{State: CandidatePassed, Context: "ci / gate (push)"}}
	bw.l.Candidate = cand
	top := members[len(members)-1].car
	before := aheadBeadWrites(t, bw.f.bd)
	run, gate, pass := bw.l.gateBatch(context.Background(), members)
	if !pass {
		t.Fatalf("gateBatch pass = false (run %+v, gate %+v); want true", run, gate)
	}
	if len(cand.calls) != 1 {
		t.Fatalf("candidate gate ran %d time(s); want once", len(cand.calls))
	}
	if got := cand.calls[0].CandidateHead; got != top.merged {
		t.Errorf("candidate gate ran on %s; want the top commit %s", got, top.merged)
	}
	if run.State != CandidatePassed || run.SHA != top.merged || !gate.Passed {
		t.Errorf("run = %+v, gate = %+v; want a pass at %s", run, gate, top.merged)
	}
	if len(gate.Steps) != 1 || gate.Steps[0].Name != StageCI || gate.Steps[0].Command != "ci / gate (push)" {
		t.Errorf("gate steps = %+v; want one %s step carrying the run context", gate.Steps, StageCI)
	}
	if len(cand.discarded) != 0 {
		t.Errorf("discarded %v; a passing batch keeps its candidate", cand.discarded)
	}
	if after := aheadBeadWrites(t, bw.f.bd); after != before {
		t.Errorf("bead journal grew %d -> %d; gateBatch writes no bead", before, after)
	}
}

// TestGateBatchFails: any outcome short of a pass discards the candidate,
// logs the top bead and the reason, and writes no bead.
func TestGateBatchFails(t *testing.T) {
	t.Parallel()
	passRes := CandidateResult{State: CandidatePassed, Context: "ci / gate (push)"}
	tests := []struct {
		name string
		res  CandidateResult
		edit func(*batchWorld)
		want string
	}{
		{name: "red", res: CandidateResult{State: CandidateFailed, Context: "ci / gate (push)",
			Tail: "--- FAIL: TestThing\n", Pushed: true}, want: "did not pass"},
		{name: "gate error", res: CandidateResult{State: CandidateSilent, Context: "ci / gate (push)",
			Err: errors.New("forgejo unreachable"), Pushed: true}, want: "forgejo unreachable"},
		{name: "another sha", res: CandidateResult{State: CandidatePassed, Context: "ci / gate (push)",
			SHA: strings.Repeat("cd", 20)}, want: "not the stacked merge"},
		{name: "withdrawn member", res: passRes, want: "member bead gt-one", edit: func(bw *batchWorld) {
			if err := bw.f.bd.Update("gt-one", beads.UpdateOptions{RemoveLabels: []string{LabelReadyToLand}}); err != nil {
				bw.f.t.Fatal(err)
			}
		}},
		{name: "non-actionable member", res: passRes, want: "not ready to land", edit: func(bw *batchWorld) {
			deferred := "deferred"
			if err := bw.f.bd.Update("gt-two", beads.UpdateOptions{Status: &deferred}); err != nil {
				bw.f.t.Fatal(err)
			}
		}},
		{name: "member read error", res: passRes, want: "reading member bead", edit: func(bw *batchWorld) {
			bw.f.bd.FailWith("show", errors.New("bd show: database is locked"))
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bw := newBatchWorld(t)
			var out strings.Builder
			bw.l.Out = &out
			cand := &fakeCandidate{res: tc.res}
			bw.l.Candidate = cand
			var ciCalls []CIFailure
			bw.l.CIFailure = func(f CIFailure) { ciCalls = append(ciCalls, f) }
			w1 := bw.addWork(t, "gt-one", "polecat/one/gt-one+x1", bw.f.base, map[string]string{"g1.txt": "one\n"}, true)
			w2 := bw.addWork(t, "gt-two", "polecat/two/gt-two+x1", bw.f.base, map[string]string{"g2.txt": "two\n"}, true)
			members, outcomes, cleanup := bw.l.stackBatch(context.Background(), []Work{w1, w2})
			defer cleanup()
			if len(members) != 2 || len(outcomes) != 0 {
				t.Fatalf("stacked members = %d, outcomes = %+v; want 2 members and no outcome", len(members), outcomes)
			}
			if tc.edit != nil {
				tc.edit(bw)
			}
			before := aheadBeadWrites(t, bw.f.bd)
			_, _, pass := bw.l.gateBatch(context.Background(), members)
			if pass {
				t.Fatal("gateBatch pass = true; want false")
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Errorf("log = %q; want it to contain %q", out.String(), tc.want)
			}
			if after := aheadBeadWrites(t, bw.f.bd); after != before {
				t.Errorf("bead journal grew %d -> %d; gateBatch writes no bead", before, after)
			}
			if len(ciCalls) != 0 {
				t.Errorf("CI-failure hook called %d time(s); a batch gate never hands a red stack to it", len(ciCalls))
			}
			top := members[len(members)-1].car
			if len(cand.calls) != 1 {
				t.Errorf("candidate gate ran %d time(s); want once", len(cand.calls))
			}
			if !strings.Contains(out.String(), top.w.BeadID) {
				t.Errorf("log = %q; want it to name the top bead %s", out.String(), top.w.BeadID)
			}
			if len(cand.discarded) != 1 || cand.discarded[0] != top.w.Candidate() {
				t.Errorf("discarded %v; want the top candidate %s", cand.discarded, top.w.Candidate())
			}
		})
	}
}

// TestGateBatchNoMembers: an empty stack logs one line and returns pass false
// without running the gate.
func TestGateBatchNoMembers(t *testing.T) {
	t.Parallel()
	bw := newBatchWorld(t)
	var out strings.Builder
	bw.l.Out = &out
	cand := &fakeCandidate{res: CandidateResult{State: CandidatePassed, Context: "ci / gate (push)"}}
	bw.l.Candidate = cand
	run, gate, pass := bw.l.gateBatch(context.Background(), nil)
	if pass {
		t.Fatal("gateBatch(nil) pass = true; want false")
	}
	if len(cand.calls) != 0 {
		t.Errorf("candidate gate ran %d time(s); an empty batch runs no gate", len(cand.calls))
	}
	if len(cand.discarded) != 0 {
		t.Errorf("discarded %v; an empty batch has no candidate", cand.discarded)
	}
	if run.State != 0 || gate.Passed {
		t.Errorf("run = %+v, gate = %+v; want zero results on an empty batch", run, gate)
	}
	if got := strings.Count(out.String(), "\n"); got != 1 {
		t.Errorf("log = %q; want one line", out.String())
	}
}
