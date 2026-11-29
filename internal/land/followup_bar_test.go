package land

import (
	"context"
	"io"
	"slices"
	"testing"
	"time"
)

// omWithHelp is fakeOM with a help text for the review's flag probe, so a row
// picks whether the installed om lists --followup.
func omWithHelp(t *testing.T, help, verdict string) runFunc {
	t.Helper()
	base := fakeOM(t, verdict, 0, nil, new([]string))
	return func(ctx context.Context, dir string, env, argv []string, out io.Writer) (int, error) {
		if slices.Contains(argv, "--help") {
			_, _ = io.WriteString(out, help)
			return 2, nil
		}
		return base(ctx, dir, env, argv, out)
	}
}

// TestFollowupBar: an om approval below the bar stands when the review was a
// follow-up (its argv carried --followup, or in.FollowUp on the reuse path) and
// every finding is minor or info. A major, critical or unknown severity, or a
// review that carried no --followup, is rewritten as before, fresh or reused
// (gt-rta88o).
func TestFollowupBar(t *testing.T) {
	t.Parallel()
	const belowBar = `{"score":0.5,"verdict":"approve","summary":"looks fine","findings":`
	for _, tc := range []struct {
		name     string
		followUp bool
		help     string
		findings string
		want     string
	}{
		{"fresh follow-up, minor and info stay approve", true, omHelpWithFollowup, `[{"severity":"minor"},{"severity":"info"}]`, VerdictApprove},
		{"fresh follow-up, a major is rewritten", true, omHelpWithFollowup, `[{"severity":"major"}]`, VerdictRequestChanges},
		{"fresh follow-up, a critical is rewritten", true, omHelpWithFollowup, `[{"severity":"critical"}]`, VerdictRequestChanges},
		{"fresh follow-up, an unknown severity is rewritten", true, omHelpWithFollowup, `[{"severity":"blocker"}]`, VerdictRequestChanges},
		{"fresh follow-up, help lacks the flag, rewritten", true, omHelpWithBead, `[{"severity":"minor"}]`, VerdictRequestChanges},
		{"fresh, no follow-up, rewritten", false, omHelpWithFollowup, `[{"severity":"minor"}]`, VerdictRequestChanges},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := OMReviewer{OutDir: t.TempDir(), run: omWithHelp(t, tc.help, belowBar+tc.findings+"}")}
			v, err := r.reviewOnce(context.Background(), ReviewInput{Dir: t.TempDir(),
				Base: "aaa", Head: "bbb", FollowUp: tc.followUp, Repo: baseRepo{omJSON: `{"threshold":0.8}`}})
			if err != nil {
				t.Fatalf("reviewOnce: %v", err)
			}
			if v.Verdict != tc.want {
				t.Fatalf("verdict = %q, want %q", v.Verdict, tc.want)
			}
		})
	}
	for _, tc := range []struct {
		name     string
		followUp bool
		findings []Finding
		want     string
	}{
		{"reused follow-up, minor and info stay approve", true, []Finding{{Severity: "minor"}, {Severity: "info"}}, VerdictApprove},
		{"reused follow-up, a major is rewritten", true, []Finding{{Severity: "major"}}, VerdictRequestChanges},
		{"reused, no follow-up, rewritten", false, []Finding{{Severity: "minor"}}, VerdictRequestChanges},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, l, wt := keyFixture(t)
			store := TownAheadStore(f.town, "gastown")
			store.Now, l.Ahead = l.Now, store
			in := ReviewInput{Dir: f.workRoot, FollowUp: tc.followUp}
			key, _, err := l.reviewKey(context.Background(), wt, wt, f.work, in, f.base, f.work.Head)
			if err != nil {
				t.Fatalf("reviewKey: %v", err)
			}
			rec := AheadRecord{Bead: key.Bead, Head: key.Head, PatchID: key.PatchID,
				OMVersion: key.OMVersion, OMConfigHash: key.OMConfigHash, InputDigest: key.InputDigest,
				Base: f.base, ReviewedAt: l.now().Add(-time.Minute), Outcome: aheadOutcomeVerdict,
				Verdict: Verdict{Verdict: VerdictApprove, Score: 0.5, Findings: tc.findings}}
			if err := store.Put(rec); err != nil {
				t.Fatalf("Put: %v", err)
			}
			got, _, hit, err := l.reuseAhead(context.Background(), wt, wt, f.work, in, f.base, f.work.Head)
			if err != nil || !hit {
				t.Fatalf("reuseAhead hit = %v, err = %v; want a hit", hit, err)
			}
			if got.Verdict.Verdict != tc.want {
				t.Fatalf("reused verdict = %q, want %q", got.Verdict.Verdict, tc.want)
			}
		})
	}
}
