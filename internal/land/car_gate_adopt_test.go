package land

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// adoptedSHA makes a commit object in the fake repository standing in for the
// remote candidate a passed gate adopted; the merger points origin/main at the
// head it is asked to merge, and the read-back checks that ref.
func adoptedSHA(t *testing.T, f *landFixture) string {
	t.Helper()
	f.git.SetRef(t, f.repo, "refs/heads/adopted", f.base)
	return f.git.Commit(t, f.repo, "adopted", "feat: add b (adopted candidate)", map[string]string{"b.txt": "work\n"})
}

// TestGateCarAdopt: a passed candidate gate answering at another sha makes the
// merge request and the landed commit that sha (through Land), and adopts a
// 64-digit sha; a gate answering the handed sha, a run that errors, a red run
// at another sha, and a short or non-hex sha keep the rebuilt merge. Without
// the adoption block the adopted-sha row fails on the merge head and
// LandedCommit; without the passed-state guard the red row logs the adoption
// line; without the length or hex guard the malformed rows adopt and return no
// error.
func TestGateCarAdopt(t *testing.T) {
	t.Parallel()
	const handed = "the-handed-sha"
	sha64 := strings.Repeat("b", 64)
	result := func(state CandidateState, sha string, err error) CandidateResult {
		return CandidateResult{State: state, Context: "ci / gate (push)", SHA: sha, Err: err}
	}
	for _, tc := range []struct {
		name    string
		res     func(adopted string) CandidateResult
		viaLand bool
		adopt   bool   // the merge follows the adopted sha
		wantErr string // "", "reject", "infra-ci", "infra-gate"
	}{
		{"passed at the adopted sha merges it", func(a string) CandidateResult { return result(CandidatePassed, a, nil) }, true, true, ""},
		{"passed at the handed sha keeps the rebuilt merge", func(string) CandidateResult { return result(CandidatePassed, "", nil) }, true, false, ""},
		{"an error keeps the rebuilt merge", func(a string) CandidateResult { return result(CandidatePassed, a, errors.New("gate: 502")) }, false, false, "infra-ci"},
		{"a red run at another sha keeps the rebuilt merge", func(a string) CandidateResult { return result(CandidateFailed, a, nil) }, false, false, "reject"},
		{"a passed 64-digit sha is adopted", func(string) CandidateResult { return result(CandidatePassed, sha64, nil) }, false, true, ""},
		{"a short sha is refused", func(string) CandidateResult { return result(CandidatePassed, "abcdef", nil) }, false, false, "infra-gate"},
		{"a non-hex sha is refused", func(string) CandidateResult { return result(CandidatePassed, strings.Repeat("g", 40), nil) }, false, false, "infra-gate"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			adopted := adoptedSHA(t, f)
			l := f.lander()
			cand := &fakeCandidate{res: tc.res(adopted)}
			l.Candidate = cand
			var out strings.Builder
			l.Out = &out
			if tc.viaLand {
				merger := &fakeMerger{fn: func(req MergeRequest) error { f.setMain(req.Head); return nil }}
				l.Merger = merger
				landed, err := l.Land(context.Background(), f.work)
				must(t, err)
				if len(cand.calls) != 1 {
					t.Fatalf("candidate gate calls = %d, want 1", len(cand.calls))
				}
				rebuilt := cand.calls[0].CandidateHead
				want := rebuilt
				if tc.adopt {
					want = adopted
				}
				line := f.work.BeadID + ": merging the adopted candidate " + shortSHA(adopted) + " (rebuilt " + shortSHA(rebuilt) + ")"
				if strings.Contains(out.String(), line) != tc.adopt {
					t.Errorf("log = %q, want the adoption line present = %v (line %q)", out.String(), tc.adopt, line)
				}
				if len(merger.calls) != 1 || merger.calls[0].Head != want || merger.calls[0].Work.CandidateHead != want || landed.LandedCommit != want {
					t.Fatalf("merge requests = %+v, landed = %s; want one at %s in head, Work.CandidateHead and LandedCommit", merger.calls, shortSHA(landed.LandedCommit), shortSHA(want))
				}
				return
			}
			issue, err := f.bd.Show(f.work.BeadID)
			must(t, err)
			w := f.work
			w.CandidateHead = handed
			c := &car{w: w, issue: issue, wt: f.git.Open(f.repo), dir: t.TempDir(), base: f.base, merged: handed}
			got, err := l.gateCar(context.Background(), c, reviewed{verdict: Verdict{Verdict: VerdictApprove}})
			var infra *InfraError
			switch {
			case tc.wantErr == "reject":
				f.assertRejected(t, err, RejectGate, LabelRework)
			case errors.As(err, &infra):
				if infra.Stage != strings.TrimPrefix(tc.wantErr, "infra-") {
					t.Fatalf("infra stage = %q, want %s", infra.Stage, strings.TrimPrefix(tc.wantErr, "infra-"))
				}
			case tc.wantErr != "":
				t.Fatalf("gateCar error = %T %v, want an *InfraError at %s", err, err, tc.wantErr)
			default:
				must(t, err)
				if !got.res.Passed {
					t.Errorf("gate result = %+v, want passed", got.res)
				}
			}
			want := handed
			if tc.adopt {
				want = sha64
			}
			if c.merged != want || c.w.CandidateHead != want {
				t.Errorf("merged, candidate head = %s, %s; want %s in both", shortSHA(c.merged), shortSHA(c.w.CandidateHead), shortSHA(want))
			}
			if strings.Contains(out.String(), "merging the adopted candidate "+shortSHA(sha64)) != tc.adopt {
				t.Errorf("log = %q, want the adoption line present = %v", out.String(), tc.adopt)
			}
		})
	}
}
