package land

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// adoptedSHA is a full-length hex object name standing in for the remote
// candidate a passed gate adopted; no fixture commit has it, so a landing that
// did not follow it shows in the merge request and the landed commit.
const adoptedSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// TestGateCarAdopt: a passed gate at another sha makes the merge request and
// the landed commit that sha; the handed sha, a red run, an error, and a sha
// that is not a full hex object name keep the rebuilt merge. Without the
// adoption block the adopted row fails; without the state and shape guards the
// red and malformed rows fail.
func TestGateCarAdopt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		res  CandidateResult
	}{
		{"passed at the adopted sha merges it", CandidateResult{State: CandidatePassed, Context: "ci / gate (push)", SHA: adoptedSHA}},
		{"passed at the handed sha keeps the rebuilt merge", CandidateResult{State: CandidatePassed, Context: "ci / gate (push)"}},
		{"red at another sha keeps the rebuilt merge", CandidateResult{State: CandidateFailed, Context: "ci / gate (push)", SHA: adoptedSHA}},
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
			if tc.res.State == CandidateFailed {
				f.assertRejected(t, err, RejectGate, LabelRework)
				if len(merger.calls) != 0 || strings.Contains(out.String(), "merging the adopted candidate") {
					t.Errorf("merge calls = %+v, log = %q; want no merge and no adoption line", merger.calls, out.String())
				}
				return
			}
			must(t, err)
			rebuilt := cand.calls[0].CandidateHead
			want := rebuilt
			if tc.res.SHA != "" {
				want = adoptedSHA
				if len(merger.calls) != 1 || merger.calls[0].Head != adoptedSHA || merger.calls[0].Work.CandidateHead != adoptedSHA {
					t.Fatalf("merge requests = %+v, want one at the adopted %s", merger.calls, shortSHA(adoptedSHA))
				}
				if line := f.work.BeadID + ": merging the adopted candidate " + shortSHA(adoptedSHA) + " (rebuilt " + shortSHA(rebuilt) + ")"; !strings.Contains(out.String(), line) {
					t.Errorf("log = %q, want it to carry %q", out.String(), line)
				}
			}
			if len(merger.calls) != 1 || merger.calls[0].Head != want || res.LandedCommit != want {
				t.Errorf("landed %s, merge calls %+v; want %s", shortSHA(res.LandedCommit), merger.calls, shortSHA(want))
			}
		})
	}
	for _, tc := range []struct {
		name      string
		res       CandidateResult
		wantStage string
	}{
		{"an error keeps the rebuilt merge", CandidateResult{State: CandidatePassed, Context: "ci / gate (push)", SHA: adoptedSHA, Err: errors.New("gate: 502")}, StageCI},
		{"a sha that is not a full hex object name is refused", CandidateResult{State: CandidatePassed, Context: "ci / gate (push)", SHA: "--upload-pack=evil"}, "gate"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			f.work.CandidateHead = "rebuilt"
			l := &Lander{Candidate: &fakeCandidate{res: tc.res}}
			c := &car{w: f.work, wt: f.git.Open(f.repo), dir: t.TempDir(), base: f.base, merged: "rebuilt"}
			_, err := l.gateCar(context.Background(), c, reviewed{})
			var infra *InfraError
			if !errors.As(err, &infra) || infra.Stage != tc.wantStage {
				t.Fatalf("gateCar error = %T %v, want *InfraError at %s", err, err, tc.wantStage)
			}
			if c.merged != "rebuilt" || c.w.CandidateHead != "rebuilt" {
				t.Errorf("merged, candidate head = %s, %s; want the rebuilt sha kept in both", shortSHA(c.merged), shortSHA(c.w.CandidateHead))
			}
		})
	}
}
