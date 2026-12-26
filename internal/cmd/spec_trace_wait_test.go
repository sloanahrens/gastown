package cmd

import (
	"os"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/dispatch"
	"github.com/steveyegge/gastown/internal/specdispatch"
)

func sweepUntracedSpec(id string, created time.Time) specdispatch.Spec {
	s := cleanSpec(id, 1, created.UTC().Format(time.RFC3339))
	s.Labels = []string{specdispatch.SweepUntracedLabel}
	return s
}

// A young sweep-untraced bead waits, then the same bead is slung past the bound on the same verdict memory.
func TestSpecDispatchTraceWaitSkipsThenSlingsSameVerdicts(t *testing.T) {
	t.Parallel()
	created := specTestNow.Add(-10 * time.Minute)
	spec := sweepUntracedSpec("gt-a", created)
	f := newFakeSpecTown(spec)
	env := f.env()
	env.Verdicts = newSpecCandidateVerdicts(loadSpecAnnotated("", "daemon-test"), func(string) specCandidateInputs { return specCandidateInputs{} })
	next := env.Candidates
	env.Candidates = func() specBoardRead {
		r := next()
		r.Candidates[0].UpdatedAt = "2026-09-30T00:00:00Z"
		return r
	}
	now := specTestNow
	env.Now = func() time.Time { return now }
	r := runSpecDispatchCycle(env)
	if want := "gt-a: " + specdispatch.TraceWait(spec, specTestNow, false); len(f.slung) != 0 || len(r.Skipped) != 1 || r.Skipped[0].Line != want {
		t.Fatalf("slung %v skipped %+v, want one wait skip %q", f.slung, r.Skipped, want)
	}
	now = created.Add(45 * time.Minute)
	r = runSpecDispatchCycle(env)
	if len(f.slung) != 1 || f.slung[0] != "gt-a" || len(r.Skipped) != 0 {
		t.Fatalf("slung %v skipped %+v at the bound, want gt-a slung", f.slung, r.Skipped)
	}
}

// A sweep hold record, or one that cannot be read, ends the wait.
func TestSpecDispatchTraceWaitSweepHold(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, kind, raw string }{
		{"sweep-red record ends the wait", dispatch.RedHoldSweepRed, ""},
		{"sweep-no-result record ends the wait", dispatch.RedHoldSweepNoResult, ""},
		{"unreadable record counts as held", dispatch.RedHoldSweepRed, "{not-json"},
	} {
		root := t.TempDir()
		if err := dispatch.WriteRedHold(root, dispatch.RedHoldRecord{Reasons: []dispatch.RedHoldReason{{Kind: tc.kind, Since: specTestNow}}}); err != nil {
			t.Fatalf("%s: seeding the red hold: %v", tc.name, err)
		}
		if tc.raw != "" {
			if err := os.WriteFile(dispatch.RedHoldPath(root), []byte(tc.raw), 0o644); err != nil {
				t.Fatalf("%s: corrupting the red hold: %v", tc.name, err)
			}
		}
		f := newFakeSpecTown(sweepUntracedSpec("gt-a", specTestNow.Add(-time.Minute)))
		env := f.env()
		env.TownRoot = root
		r := runSpecDispatchCycle(env)
		if len(f.slung) != 1 || f.slung[0] != "gt-a" || len(r.Skipped) != 0 {
			t.Fatalf("%s: slung %v skipped %+v, want gt-a slung with no wait", tc.name, f.slung, r.Skipped)
		}
	}
}

// A label landing between the candidate read and the re-read holds the bead.
func TestSpecDispatchTraceWaitFreshRead(t *testing.T) {
	t.Parallel()
	created := specTestNow.Add(-10 * time.Minute)
	labeled := sweepUntracedSpec("gt-a", created)
	f := newFakeSpecTown(cleanSpec("gt-a", 1, created.UTC().Format(time.RFC3339)))
	f.showSeq["gt-a"] = []specRead{{spec: labeled}}
	r := runSpecDispatchCycle(f.env())
	if want := "gt-a: " + specdispatch.TraceWait(labeled, specTestNow, false); len(f.slung) != 0 || len(r.Skipped) != 1 || r.Skipped[0].Line != want {
		t.Fatalf("slung %v skipped %+v, want one wait skip %q", f.slung, r.Skipped, want)
	}
}
