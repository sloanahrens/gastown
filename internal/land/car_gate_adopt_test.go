package land

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// TestGateCarAdopt: passed at another sha merges and lands it; the handed sha or an error keeps the rebuilt merge.
func TestGateCarAdopt(t *testing.T) {
	t.Parallel()
	const adopted = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	for _, tc := range []struct {
		name string
		res  CandidateResult
	}{
		{"adopted sha is merged", CandidateResult{State: CandidatePassed, Context: "ci / gate (push)", SHA: adopted}},
		{"handed sha keeps the rebuilt merge", CandidateResult{State: CandidatePassed, Context: "ci / gate (push)"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			l := f.lander()
			cand := &fakeCandidate{res: tc.res}
			l.Candidate = cand
			merger := &fakeMerger{fn: func(req MergeRequest) error { f.setMain(req.Head); return nil }}
			l.Merger = merger
			var out strings.Builder
			l.Out = &out
			res, err := l.Land(context.Background(), f.work)
			must(t, err)
			rebuilt := cand.calls[0].CandidateHead
			want := rebuilt
			if tc.res.SHA != "" {
				want = adopted
				if got := merger.calls; len(got) != 1 || got[0].Head != adopted || got[0].Work.CandidateHead != adopted {
					t.Fatalf("merge requests = %+v, want one at the adopted %s", got, shortSHA(adopted))
				}
				if line := f.work.BeadID + ": merging the adopted candidate " + shortSHA(adopted) + " (rebuilt " + shortSHA(rebuilt) + ")"; !strings.Contains(out.String(), line) {
					t.Errorf("log = %q, want it to carry %q", out.String(), line)
				}
			}
			if len(merger.calls) != 1 || merger.calls[0].Head != want || res.LandedCommit != want {
				t.Errorf("landed %s, merge calls %+v; want %s", shortSHA(res.LandedCommit), merger.calls, shortSHA(want))
			}
		})
	}
	t.Run("an error keeps the rebuilt merge", func(t *testing.T) {
		t.Parallel()
		f := newLandFixture(t)
		f.work.CandidateHead = "rebuilt"
		l := &Lander{Candidate: &fakeCandidate{res: CandidateResult{State: CandidatePassed, Context: "ci / gate (push)", SHA: adopted, Err: errors.New("gate: 502")}}}
		c := &car{w: f.work, wt: f.git.Open(f.repo), dir: t.TempDir(), base: f.base, merged: "rebuilt"}
		if _, gateErr := l.gateCar(context.Background(), c, reviewed{}); gateErr == nil {
			t.Fatal("gateCar error = nil, want the candidate's error")
		}
		if c.merged != "rebuilt" || c.w.CandidateHead != "rebuilt" {
			t.Errorf("merged, candidate head = %s, %s; want the rebuilt sha kept in both", shortSHA(c.merged), shortSHA(c.w.CandidateHead))
		}
	})
}
