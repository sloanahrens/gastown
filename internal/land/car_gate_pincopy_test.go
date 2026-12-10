package land

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads/beadsfake"
)

// pinCopyBranch is the branch both gate runs push, so one discard of the
// latest run cleans up both (candidate.go).
const pinCopyBranch = "land/gt-abc"

const pinCopyNotePrefix = "pin copy: the gate's pin-check digests were copied into the pin by commit "

// gateCarRepo answers the patch-id read of the pin commit; patchErr fails it.
type gateCarRepo struct {
	Repo
	patchErr error
}

func (r gateCarRepo) PatchID(string, string) (string, error) {
	if r.patchErr != nil {
		return "", r.patchErr
	}
	return "pin-patch", nil
}

// gateCarBeads records the notes the landing appends.
type gateCarBeads struct {
	*beadsfake.Fake
	appended []string
}

func (b *gateCarBeads) AppendNotes(id, note string) error {
	b.appended = append(b.appended, note)
	return b.Fake.AppendNotes(id, note)
}

// gateCarCandidate answers one result per run, then repeats the last.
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

// gateCarOpts configures the landing: the pin-copy switch, a stored run and a
// failing patch-id read.
type gateCarOpts struct {
	pinCopy bool
	stored  *CandidateResult
	patchID error
}

// gateCarCall is one gateCar and what the call left.
type gateCarCall struct {
	gr   gated
	err  error
	cand *gateCarCandidate
	bd   *gateCarBeads
	c    *car
	out  bytes.Buffer
	pf   *pinCopyGitFake
}

func gateCar(t *testing.T, results []CandidateResult, o gateCarOpts) *gateCarCall {
	t.Helper()
	f := newLandFixture(t)
	f.work.PendingGate = "pending"
	issue, err := f.bd.Show(f.work.BeadID)
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	r := &gateCarCall{cand: &gateCarCandidate{res: results}, bd: &gateCarBeads{Fake: f.bd}}
	dir := t.TempDir()
	l := &Lander{Out: &r.out, Beads: r.bd, Candidate: r.cand}
	if o.pinCopy {
		pinManifestFile(t, dir, pinRewriteManifest, 0o640)
		r.pf = newPinCopyFake()
		l.PinCopy, l.pinGit = &PinCopySettings{TrustPaths: []string{"tools/pin"}}, func(string) PinCopyGit { return r.pf }
	}
	r.c = &car{w: f.work, issue: issue, wt: gateCarRepo{patchErr: o.patchID}, dir: dir, base: f.base, merged: "merged", stored: o.stored}
	r.gr, r.err = l.gateCar(context.Background(), r.c, reviewed{verdict: Verdict{Verdict: VerdictApprove}})
	return r
}

func pinCommits(calls []string) int { return strings.Count(strings.Join(calls, " "), "CommitPaths") }

// TestGateCarPinCopyLandsThePinCommit: a red gate, a pin commit and a passing
// second gate land the pin commit and write the note (dv-2t4cs, option A2).
func TestGateCarPinCopyLandsThePinCommit(t *testing.T) {
	t.Parallel()
	r := gateCar(t, []CandidateResult{
		{State: CandidateFailed, Context: "ci / gate", Tail: pinOther, Branch: pinCopyBranch},
		{State: CandidatePassed, Context: "ci / gate (pin)", Branch: pinCopyBranch},
	}, gateCarOpts{pinCopy: true})
	if r.err != nil || !r.gr.res.Passed || r.gr.ciContext != "ci / gate (pin)" || r.gr.cand == nil || r.gr.cand.Branch != pinCopyBranch {
		t.Fatalf("gateCar = %+v, %v; want the second run's pass", r.gr, r.err)
	}
	if r.c.merged != r.pf.sha || r.c.patchID != "pin-patch" {
		t.Errorf("merged, patch-id = %s, %s; want the pin commit and its patch-id", r.c.merged, r.c.patchID)
	}
	if len(r.cand.works) != 2 || r.cand.heads[1] != r.pf.sha || r.cand.works[1].PendingGate != "" {
		t.Fatalf("runs = %d; want a second run on the pin commit with no pending gate", len(r.cand.works))
	}
	if len(r.cand.discarded) != 0 || pinCommits(r.pf.calls) != 1 {
		t.Errorf("discarded, pin commits = %v, %d; want none and 1", r.cand.discarded, pinCommits(r.pf.calls))
	}
	if want := pinCopyNotePrefix + shortSHA(r.pf.sha); len(r.bd.appended) != 1 || r.bd.appended[0] != want {
		t.Errorf("bead notes = %q, want exactly %q", r.bd.appended, want)
	}
}

// pinRefusalLine is the refusal a gate tail carrying no digests produces.
const pinRefusalLine = "pin copy not applied: pin copy: parse the gate's PIN-DIGESTS line: no PIN-DIGESTS line in the gate log"

// TestGateCarPinCopyFallsBackToRejection: no pin commit leaves the plain gate
// rejection; each row carries its own tail and expected counts (dv-2t4cs, A2).
func TestGateCarPinCopyFallsBackToRejection(t *testing.T) {
	t.Parallel()
	red := CandidateResult{State: CandidateFailed, Context: "ci / gate", Tail: "--- FAIL: TestThing\n", Branch: pinCopyBranch}
	noDigests := CandidateResult{State: CandidateFailed, Context: "ci / gate", Tail: "no digests here", Branch: pinCopyBranch}
	for _, tc := range []struct {
		name        string
		pin         bool
		stored      *CandidateResult
		first       CandidateResult
		wantTail    string
		wantRuns    int
		wantLogLine string
	}{
		{"switch off", false, nil, red, red.Tail, 1, ""},
		{"stored skip", true, &red, red, red.Tail, 0, "pin copy skipped: gated-ahead run, no job log to read"},
		{"refusal", true, nil, noDigests, noDigests.Tail + "\n" + pinRefusalLine, 1, pinRefusalLine},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := gateCar(t, []CandidateResult{tc.first}, gateCarOpts{pinCopy: tc.pin, stored: tc.stored})
			var rej *Rejection
			if !errors.As(r.err, &rej) || rej.Kind != RejectGate {
				t.Fatalf("gateCar = %v, want a gate rejection", r.err)
			}
			if rej.GateTail != tc.wantTail || len(r.cand.works) != tc.wantRuns {
				t.Errorf("tail, runs = %q, %d; want %q and %d", rej.GateTail, len(r.cand.works), tc.wantTail, tc.wantRuns)
			}
			if len(r.cand.discarded) != 1 || r.cand.discarded[0] != pinCopyBranch {
				t.Errorf("discarded = %v, want one %s", r.cand.discarded, pinCopyBranch)
			}
			if len(r.bd.appended) != 1 || strings.HasPrefix(r.bd.appended[0], pinCopyNotePrefix) {
				t.Errorf("bead notes = %q, want the rejection note alone", r.bd.appended)
			}
			if tc.wantLogLine != "" && strings.Count(r.out.String(), tc.wantLogLine) != 1 {
				t.Errorf("log = %q, want %q once", r.out.String(), tc.wantLogLine)
			}
		})
	}
}

// TestGateCarPinCopySecondGateIsFinal: red rejects with its own tail and the
// pin line; infra returns the error after the discard; neither re-pins
// (dv-2t4cs, option A2).
func TestGateCarPinCopySecondGateIsFinal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		second    CandidateResult
		infra     bool
		wantNotes int
	}{
		{"red", CandidateResult{State: CandidateFailed, Context: "ci / gate", Tail: "--- FAIL: TestPin\n", Branch: pinCopyBranch}, false, 1},
		{"infra", CandidateResult{State: CandidatePassed, Branch: pinCopyBranch, Err: errors.New("container slot unavailable")}, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := gateCar(t, []CandidateResult{
				{State: CandidateFailed, Context: "ci / gate", Tail: pinOther, Branch: pinCopyBranch},
				tc.second,
			}, gateCarOpts{pinCopy: true})
			if len(r.cand.works) != 2 || len(r.cand.discarded) != 1 || r.cand.discarded[0] != pinCopyBranch {
				t.Fatalf("runs, discarded = %d, %v; want 2 and one %s", len(r.cand.works), r.cand.discarded, pinCopyBranch)
			}
			if pinCommits(r.pf.calls) != 1 || len(r.bd.appended) != tc.wantNotes || r.c.merged != "merged" {
				t.Fatalf("pin commits, notes, merged = %d, %q, %s; want 1, %d notes and the first commit",
					pinCommits(r.pf.calls), r.bd.appended, r.c.merged, tc.wantNotes)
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
			want := tc.second.Tail + "\npin copy applied (" + shortSHA("merged") + " to " + shortSHA(r.pf.sha) + ") and the second gate still failed"
			if rej.GateTail != want {
				t.Errorf("tail = %q, want %q", rej.GateTail, want)
			}
		})
	}
}

// TestGateCarPinCopyPatchIDError: a failed patch-id read after a passing
// second gate is an InfraError at stage "patch-id" that discards the candidate
// once and leaves c.merged at the commit the first gate judged.
func TestGateCarPinCopyPatchIDError(t *testing.T) {
	t.Parallel()
	r := gateCar(t, []CandidateResult{
		{State: CandidateFailed, Context: "ci / gate", Tail: pinOther, Branch: pinCopyBranch},
		{State: CandidatePassed, Context: "ci / gate (pin)", Branch: pinCopyBranch},
	}, gateCarOpts{pinCopy: true, patchID: errors.New("patch-id read failed")})
	var ie *InfraError
	if !errors.As(r.err, &ie) || ie.Stage != "patch-id" {
		t.Fatalf("gateCar = %v, want an infra error at stage patch-id", r.err)
	}
	if len(r.cand.works) != 2 || len(r.cand.discarded) != 1 || r.cand.discarded[0] != pinCopyBranch {
		t.Fatalf("runs, discarded = %d, %v; want 2 and one %s", len(r.cand.works), r.cand.discarded, pinCopyBranch)
	}
	if r.c.merged != "merged" || r.c.patchID != "" || len(r.bd.appended) != 0 {
		t.Errorf("merged, patch-id, notes = %s, %q, %q; want the first commit and nothing else", r.c.merged, r.c.patchID, r.bd.appended)
	}
}

// TestCarLandedResultNamesThePinCommit: the Result finishCar records names the
// merged commit and its patch-id, the pin commit when a pin copy made one (gt-740vx9).
func TestCarLandedResultNamesThePinCommit(t *testing.T) {
	t.Parallel()
	verdict := Verdict{Verdict: VerdictApprove}
	red := CandidateResult{State: CandidateFailed, Context: "ci / gate", Tail: pinOther, Branch: pinCopyBranch}
	pass := CandidateResult{State: CandidatePassed, Context: "ci / gate", Branch: pinCopyBranch}
	for _, tc := range []struct {
		name    string
		results []CandidateResult
		opts    gateCarOpts
		want    func(*gateCarCall) Result
	}{
		{"pin commit", []CandidateResult{red, pass}, gateCarOpts{pinCopy: true},
			func(r *gateCarCall) Result {
				return Result{LandedCommit: r.pf.sha, PatchID: "pin-patch", Base: "b", Verdict: verdict}
			}},
		{"no pin copy", []CandidateResult{pass}, gateCarOpts{},
			func(r *gateCarCall) Result {
				return Result{LandedCommit: "merged", PatchID: r.c.patchID, Base: "b", Verdict: verdict}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := gateCar(t, tc.results, tc.opts)
			if r.err != nil {
				t.Fatalf("gateCar: %v", r.err)
			}
			got := r.c.landedResult(Result{LandedCommit: "merged", PatchID: "old", Base: "b", Verdict: verdict})
			if want := tc.want(r); !reflect.DeepEqual(got, want) {
				t.Errorf("landedResult = %+v; want %+v", got, want)
			}
		})
	}
}
