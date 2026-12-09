package land

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

// gateCarRepo answers the patch-id read of the pin commit.
type gateCarRepo struct{ Repo }

func (gateCarRepo) PatchID(string, string) (string, error) { return "pin-patch", nil }

// gateCarCandidate answers one result per run, then repeats the last, and
// records each run's work and head.
type gateCarCandidate struct {
	res       []CandidateResult
	works     []Work
	heads     []string
	discarded []string
}

func (c *gateCarCandidate) Run(_ context.Context, _ Repo, _ string, w Work, head string) CandidateResult {
	c.works, c.heads = append(c.works, w), append(c.heads, head)
	return c.res[min(len(c.works)-1, len(c.res)-1)]
}

func (c *gateCarCandidate) Discard(_ context.Context, _ Work, r CandidateResult) {
	c.discarded = append(c.discarded, r.Branch)
}

// gateCarCall is one gateCar over a fresh landed bead: the results it answers
// with and what the call left.
type gateCarCall struct {
	gr   gated
	err  error
	cand *gateCarCandidate
	c    *car
	f    *landFixture
	out  bytes.Buffer
	pf   *pinCopyGitFake
}

func gateCar(t *testing.T, results []CandidateResult, pinCopy bool, stored *CandidateResult) *gateCarCall {
	t.Helper()
	f := newLandFixture(t)
	f.work.PendingGate = "pending"
	issue, err := f.bd.Show(f.work.BeadID)
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	r := &gateCarCall{f: f, cand: &gateCarCandidate{res: results}}
	dir := t.TempDir()
	l := &Lander{Out: &r.out, Beads: f.bd, Candidate: r.cand}
	if pinCopy {
		pinManifestFile(t, dir, pinRewriteManifest, 0o640)
		r.pf = newPinCopyFake()
		l.PinCopy, l.pinGit = &PinCopySettings{TrustPaths: []string{"tools/pin"}}, func(string) PinCopyGit { return r.pf }
	}
	r.c = &car{w: f.work, issue: issue, wt: gateCarRepo{}, dir: dir, base: f.base, merged: "merged", stored: stored}
	r.gr, r.err = l.gateCar(context.Background(), r.c, reviewed{verdict: Verdict{Verdict: VerdictApprove}})
	return r
}

// TestGateCarPinCopyLandsThePinCommit: a red gate, a pin commit and a passing
// second gate land the pin commit, returning the second run's result and
// writing the note (dv-2t4cs, option A2).
func TestGateCarPinCopyLandsThePinCommit(t *testing.T) {
	t.Parallel()
	r := gateCar(t, []CandidateResult{
		{State: CandidateFailed, Context: "ci / gate", Tail: pinOther, Branch: "land/first"},
		{State: CandidatePassed, Context: "ci / gate (pin)", Branch: "land/pin"},
	}, true, nil)
	if r.err != nil || !r.gr.res.Passed || r.gr.ciContext != "ci / gate (pin)" || r.gr.cand == nil || r.gr.cand.Branch != "land/pin" {
		t.Fatalf("gateCar = %+v, %v; want the second run's pass", r.gr, r.err)
	}
	if r.c.merged != r.pf.sha || r.c.patchID != "pin-patch" {
		t.Errorf("merged, patch-id = %s, %s; want the pin commit and its patch-id", r.c.merged, r.c.patchID)
	}
	if len(r.cand.works) != 2 || r.cand.heads[1] != r.pf.sha || r.cand.works[1].PendingGate != "" {
		t.Fatalf("runs = %d; want a second run on the pin commit with no pending gate", len(r.cand.works))
	}
	issue, err := r.f.bd.Show(r.f.work.BeadID)
	if err != nil {
		t.Fatal(err)
	}
	if want := "pin copy: the gate's pin-check digests were copied into the pin by commit " + shortSHA(r.pf.sha); !strings.Contains(issue.Notes, want) {
		t.Errorf("notes = %q, want %q", issue.Notes, want)
	}
	if n := strings.Count(r.out.String(), "stages:"); n != 2 {
		t.Errorf("stage lines = %d, want 2", n)
	}
}

// TestGateCarPinCopyFallsBackToRejection: no pin commit leaves the plain gate
// rejection, its tail ending in the refusal line when tryPinCopy names one and
// the stored skip line logged for a gated-ahead car (dv-2t4cs, option A2).
func TestGateCarPinCopyFallsBackToRejection(t *testing.T) {
	t.Parallel()
	red := CandidateResult{State: CandidateFailed, Context: "ci / gate", Tail: "--- FAIL: TestThing\n"}
	for _, tc := range []struct {
		name   string
		pin    bool
		stored bool
		tail   string
		runs   int
	}{
		{"switch off", false, false, red.Tail, 1},
		{"stored skip", true, true, red.Tail, 0},
		{"refusal", true, false, "no digests here", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			first, slot := red, (*CandidateResult)(nil)
			first.Tail = tc.tail
			if tc.stored {
				slot = &red
			}
			r := gateCar(t, []CandidateResult{first}, tc.pin, slot)
			var rej *Rejection
			if !errors.As(r.err, &rej) || rej.Kind != RejectGate || len(r.cand.works) != tc.runs {
				t.Fatalf("gateCar = %v, runs %d; want a gate rejection after %d run(s)", r.err, len(r.cand.works), tc.runs)
			}
			last := rej.GateTail[strings.LastIndex(rej.GateTail, "\n")+1:]
			if tc.name == "refusal" && (!strings.HasPrefix(last, "pin copy not applied: ") || !strings.Contains(r.out.String(), last)) {
				t.Errorf("tail = %q, log = %q; want the refusal line at the end", rej.GateTail, r.out.String())
			} else if tc.name != "refusal" && rej.GateTail != tc.tail {
				t.Errorf("tail = %q, want today's %q", rej.GateTail, tc.tail)
			}
			if tc.stored && !strings.Contains(r.out.String(), "pin copy skipped: gated-ahead run") {
				t.Errorf("log = %q, want the stored skip line", r.out.String())
			}
		})
	}
}

// TestGateCarPinCopySecondGateIsFinal: the second gate's verdict is final, red
// rejects with its own tail and the pin line, and infra is returned after the
// candidate is discarded with tryPinCopy run once (dv-2t4cs, option A2).
func TestGateCarPinCopySecondGateIsFinal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		second CandidateResult
		infra  bool
	}{
		{"red", CandidateResult{State: CandidateFailed, Context: "ci / gate", Tail: "--- FAIL: TestPin\n"}, false},
		{"infra", CandidateResult{State: CandidatePassed, Err: errors.New("container slot unavailable")}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := gateCar(t, []CandidateResult{
				{State: CandidateFailed, Context: "ci / gate", Tail: pinOther, Branch: "land/first"},
				tc.second,
			}, true, nil)
			if len(r.cand.works) != 2 || len(r.cand.discarded) != 1 {
				t.Fatalf("runs, discards = %d, %d; want 2 and 1", len(r.cand.works), len(r.cand.discarded))
			}
			if n := strings.Count(strings.Join(r.pf.calls, " "), "CommitPaths"); n != 1 {
				t.Errorf("pin commits = %d, want 1", n)
			}
			if tc.infra {
				var ie *InfraError
				if !errors.As(r.err, &ie) || ie.Stage != StageCI {
					t.Fatalf("gateCar = %v, want the second run's infra error", r.err)
				}
				return
			}
			var rej *Rejection
			if !errors.As(r.err, &rej) || rej.Kind != RejectGate {
				t.Fatalf("gateCar = %v, want a gate rejection", r.err)
			}
			if want := tc.second.Tail + "\npin copy applied (" + shortSHA(r.c.merged) + " to " + shortSHA(r.pf.sha) + ") and the second gate still failed"; rej.GateTail != want {
				t.Errorf("tail = %q, want %q", rej.GateTail, want)
			}
		})
	}
}
