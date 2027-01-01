package land

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"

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
	var out strings.Builder
	bw.l.Out = &out
	var stages []string
	bw.l.Stage = func(beadID, stage string) { stages = append(stages, beadID+":"+stage) }
	top := members[len(members)-1].car
	before := aheadBeadWrites(t, bw.f.bd)
	run, gate, pass := bw.l.gateBatch(context.Background(), members)
	if !pass {
		t.Fatalf("gateBatch pass = false (run %+v, gate %+v); want true", run, gate)
	}
	if len(stages) != 1 || stages[0] != "gt-two:"+StageCI {
		t.Errorf("stages = %v; want one %s call for gt-two", stages, StageCI)
	}
	if log := out.String(); !strings.Contains(log, "gt-two: batch: gate passed in ") || !strings.Contains(log, " for gt-one,gt-two\n") {
		t.Errorf("log = %q; want the batch pass line for gt-one,gt-two", log)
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
		name    string
		res     CandidateResult
		edit    func(*batchWorld)
		want    string
		notWant string
	}{
		{name: "red", res: CandidateResult{State: CandidateFailed, Context: "ci / gate (push)",
			Tail: "--- FAIL: TestThing\n", Pushed: true}, want: "did not pass"},
		{name: "red names failed tests", res: CandidateResult{State: CandidateFailed, Context: "ci / gate (push)",
			Tail: "=== RUN   TestAlpha\n    alpha_test.go:12: secret detail\n--- FAIL: TestAlpha (0.01s)\n" +
				"--- FAIL: TestB\n--- FAIL: TestC\n--- FAIL: TestD\n--- FAIL: TestE\n--- FAIL: TestF\nFAIL\tgastown/internal/foo\t0.015s\n",
			Pushed: true}, want: "failed: gastown/internal/foo.TestAlpha, gastown/internal/foo.TestB, gastown/internal/foo.TestC, gastown/internal/foo.TestD, gastown/internal/foo.TestE",
			notWant: "TestF"},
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
			if tc.notWant != "" && strings.Contains(out.String(), tc.notWant) {
				t.Errorf("log = %q; want it not to contain %q", out.String(), tc.notWant)
			}
			for _, line := range strings.Split(tc.res.Tail, "\n") {
				if line = strings.TrimSpace(line); line != "" && strings.Contains(out.String(), line) {
					t.Errorf("log = %q; it repeats tail line %q", out.String(), line)
				}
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

// TestGateBatchSlowAlarm: a batch gate past After files one escalation for gt-two at stage ci.
func TestGateBatchSlowAlarm(t *testing.T) {
	t.Parallel()
	clock := clockwork.NewFakeClockAt(time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC))
	escalated := make(chan slowEscalation, 2)
	gateGo := make(chan struct{})
	l := &Lander{Slow: &SlowAlarm{
		After: 8 * time.Minute, Clock: clock,
		Escalate: func(beadID, stage, _ string) {
			escalated <- slowEscalation{beadID, stage, ""}
			close(gateGo)
		},
		EvidenceDir: func(context.Context, string) string { return t.TempDir() },
		run: func(_ context.Context, name string, _ ...string) (string, error) {
			if out := map[string]string{"ps": cannedPS, "lsof": cannedLsof}[name]; out != "" {
				return out, nil
			}
			return "", errors.New("unexpected command " + name)
		},
	}}
	l.Candidate = stageCandidate(func(ctx context.Context) CandidateResult {
		defer trackPID(ctx, 4242)()
		clock.Advance(8 * time.Minute)
		select {
		case <-gateGo:
		case <-ctx.Done():
		}
		return CandidateResult{State: CandidateFailed}
	})
	members := []batchMember{{car: &car{w: Work{BeadID: "gt-one"}}}, {car: &car{w: Work{BeadID: "gt-two"}, merged: strings.Repeat("ab", 20)}}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	l.gateBatch(ctx, members)
	select {
	case e := <-escalated:
		if e.bead != "gt-two" || e.stage != StageCI {
			t.Errorf("escalation = %+v; want gt-two at stage %s", e, StageCI)
		}
	case <-ctx.Done():
		t.Fatal("no escalation filed")
	}
	if len(escalated) != 0 {
		t.Errorf("%d escalations beyond one", len(escalated))
	}
}
