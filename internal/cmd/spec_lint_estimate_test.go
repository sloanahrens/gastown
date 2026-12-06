package cmd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/storypoints/estimate"
)

// TestSpecLintEstimateFlag: gt spec lint --estimate runs the estimate through
// the injected estimator before the check, and the sp-minutes label that run
// wrote decides the verdict against lint_over_minutes (gt-5ynb86).
func TestSpecLintEstimateFlag(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		minutes  float64
		lintOver float64
		want     int
		// wantOut are phrases the verdict line must carry.
		wantOut string
	}{
		{
			name: "the estimate is at or over the setting", minutes: 12.3, lintOver: 11, want: specLintExitRefused,
			wantOut: "sp-minutes:12.3 is at or over lint_over_minutes 11: split the bead into beads under 11 minutes each, one deliverable each, or remove the label with the reason if the estimate is wrong (a rework bead the overseer marks size-ok with a comment passes, when its work is already built on its kept branch)",
		},
		{
			name: "the estimate is at or over a ten-minute setting", minutes: 12.3, lintOver: 10, want: specLintExitRefused,
			wantOut: "sp-minutes:12.3 is at or over lint_over_minutes 10: split the bead into beads under 10 minutes each, one deliverable each, or remove the label with the reason if the estimate is wrong (a rework bead the overseer marks size-ok with a comment passes, when its work is already built on its kept branch)",
		},
		{name: "the estimate is under the setting", minutes: 8.8, lintOver: 11, want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stub := &specEstimateStub{result: estimate.Result{Points: 13, Minutes: tc.minutes, Inputs: []string{"shape", "jev"}, Rung: "all"}}
			opts := specLintOpts{
				LintOverMinutes: tc.lintOver,
				Estimate: specLintEstimateRunFor(
					func(string) specEstimateStore { return specEstimateSeed() },
					func(string) specEstimateRunner { return specEstimateRunnerFor(stub) }),
			}
			spec := cleanSpec("gt-est", 2, "2026-01-01")
			var out, errOut bytes.Buffer
			err := runSpecLintAtWith(&out, &errOut, "", spec.ID, spec, nil, "", nil, false, time.Now(), opts)
			if stub.calls != 1 {
				t.Fatalf("the estimate ran %d times, want once before the check", stub.calls)
			}
			if code, _ := IsSilentExit(err); code != tc.want {
				t.Fatalf("exit code = %d, want %d (err %v, out %q)", code, tc.want, err, out.String())
			}
			if tc.wantOut == "" {
				if !strings.Contains(out.String(), "spec lint ok") {
					t.Errorf("verdict %q, want the clean line", out.String())
				}
				return
			}
			for _, want := range []string{tc.wantOut, "size:"} {
				if !strings.Contains(out.String(), want) {
					t.Errorf("verdict %q does not name %q", out.String(), want)
				}
			}
		})
	}
}

// TestSpecLintEstimateFailureIsReported: an estimate that makes none, and one
// whose labels cannot be written, are refused with the run's error and exit 1 —
// the bead has not been judged, so it must not be read as a small one
// (gt-5ynb86).
func TestSpecLintEstimateFailureIsReported(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		store  func(string) specEstimateStore
		runner func(string) specEstimateRunner
		want   string
	}{
		{
			name:  "the estimator fails",
			store: func(string) specEstimateStore { return specEstimateSeed() },
			runner: func(string) specEstimateRunner {
				return specEstimateRunnerFor(&specEstimateStub{err: errors.New("jev unreachable")})
			},
			want: "no estimate: jev unreachable",
		},
		{
			name:   "the labels cannot be written",
			store:  func(string) specEstimateStore { return specEstimateFailUpdate{specEstimateSeed()} },
			runner: func(string) specEstimateRunner { return specEstimateRunnerFor(specEstimateOK()) },
			want:   "bd update refused",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			opts := specLintOpts{LintOverMinutes: 11, Estimate: specLintEstimateRunFor(tc.store, tc.runner)}
			spec := cleanSpec("gt-est", 2, "2026-01-01")
			var out, errOut bytes.Buffer
			err := runSpecLintAtWith(&out, &errOut, "", spec.ID, spec, nil, "", nil, false, time.Now(), opts)
			if code, _ := IsSilentExit(err); code != specLintExitRefused {
				t.Fatalf("exit code = %d, want %d (err %v, out %q)", code, specLintExitRefused, err, out.String())
			}
			if !strings.Contains(out.String(), "refused: estimate:") || !strings.Contains(out.String(), tc.want) {
				t.Errorf("verdict %q does not report the estimate failure %q", out.String(), tc.want)
			}
			if strings.Contains(out.String(), "spec lint ok") {
				t.Errorf("a bead the estimate could not judge was read as clean: %q", out.String())
			}
		})
	}
}

// TestSpecLintEstimateRecordedNoneIsRefused: a bead whose last estimate
// recorded that none could be made is refused when --estimate is asked for,
// naming that reason, even though the unchanged run estimates nothing new — the
// missing label is not read as a small bead (gt-5ynb86).
func TestSpecLintEstimateRecordedNoneIsRefused(t *testing.T) {
	t.Parallel()
	db := specEstimateSeed("sp-rung:none")
	note := "SP ESTIMATE v1 sp:none rung:none hash:" + specEstimateHashOf(t, db) + "\nno estimate: jev unreachable"
	if err := db.AddComment("gt-est", note); err != nil {
		t.Fatal(err)
	}
	stub := specEstimateOK()
	opts := specLintOpts{
		LintOverMinutes: 11,
		Estimate: specLintEstimateRunFor(
			func(string) specEstimateStore { return db },
			func(string) specEstimateRunner { return specEstimateRunnerFor(stub) }),
	}
	spec := cleanSpec("gt-est", 2, "2026-01-01")
	var out, errOut bytes.Buffer
	err := runSpecLintAtWith(&out, &errOut, "", spec.ID, spec, nil, "", nil, false, time.Now(), opts)
	if stub.calls != 0 {
		t.Errorf("an unchanged bead was estimated %d times, want 0", stub.calls)
	}
	if code, _ := IsSilentExit(err); code != specLintExitRefused {
		t.Fatalf("exit code = %d, want %d (err %v, out %q)", code, specLintExitRefused, err, out.String())
	}
	if !strings.Contains(out.String(), "refused: estimate: no estimate: jev unreachable") {
		t.Errorf("verdict %q does not report the recorded no-estimate", out.String())
	}
}

// TestSpecLintWithoutEstimateNeverEstimates: --estimate is what attaches an
// estimate run, and without it a bead with no sp-minutes label is linted on the
// labels it has — the estimate is never made by the lint itself (gt-5ynb86).
func TestSpecLintWithoutEstimateNeverEstimates(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	off, err := specLintOptsFor(nil, root, false, false, io.Discard)
	if err != nil {
		t.Fatalf("specLintOptsFor(off): %v", err)
	}
	if off.Estimate != nil {
		t.Fatal("--estimate off attached an estimate run")
	}
	on, err := specLintOptsFor(nil, root, true, false, io.Discard)
	if err != nil {
		t.Fatalf("specLintOptsFor(on): %v", err)
	}
	if on.Estimate == nil {
		t.Fatal("--estimate on attached no estimate run")
	}
	// The bead carries no sp-minutes label. Without --estimate nothing can
	// fill it in, so the requirement would refuse it; --allow-unestimated is
	// the caller that says this bead cannot have an estimate yet. Either way
	// the lint itself makes no estimate (gt-1cx0o0).
	allowed, err := specLintOptsFor(nil, root, false, true, io.Discard)
	if err != nil {
		t.Fatalf("specLintOptsFor(allow-unestimated): %v", err)
	}
	if allowed.Estimate != nil {
		t.Fatal("--allow-unestimated attached an estimate run")
	}
	spec := cleanSpec("gt-noestimate", 2, "2026-01-01")
	opts := allowed
	opts.LintOverMinutes = 11
	var out, errOut bytes.Buffer
	if err := runSpecLintAtWith(&out, &errOut, "", spec.ID, spec, nil, "", nil, false, time.Now(), opts); err != nil {
		t.Fatalf("lint without --estimate = %v, out %q", err, out.String())
	}
	if !strings.Contains(out.String(), "spec lint ok") {
		t.Errorf("verdict %q, want the clean line for a bead with no estimate label", out.String())
	}
}

// TestSpecLintHelpNamesEstimateFlag: the help names --estimate and the run it
// makes, so a filer knows the estimate is opt-in and what it buys (gt-5ynb86).
func TestSpecLintHelpNamesEstimateFlag(t *testing.T) {
	t.Parallel()
	for _, want := range []string{"--estimate", "gt spec estimate"} {
		if !strings.Contains(specLintCmd.Long, want) {
			t.Errorf("gt spec lint --help does not name %q", want)
		}
	}
	flag := specLintCmd.Flags().Lookup("estimate")
	if flag == nil {
		t.Fatal("gt spec lint has no --estimate flag")
	}
	for _, want := range []string{"estimate", "gt spec estimate"} {
		if !strings.Contains(flag.Usage, want) {
			t.Errorf("the --estimate usage %q does not name %q", flag.Usage, want)
		}
	}
	// Both help texts say the run is cut off at the lint's bound and refused
	// then, taking the bound from the constant so the text cannot drift from
	// the code (gt-floskq).
	for _, got := range []struct{ name, text string }{
		{"gt spec lint --help", specLintCmd.Long},
		{"the --estimate usage", flag.Usage},
	} {
		for _, want := range []string{specLintEstimateWait.String(), "refused as a timeout"} {
			if !strings.Contains(got.text, want) {
				t.Errorf("%s does not name %q: %q", got.name, want, got.text)
			}
		}
	}
	// The help states what the flag does, not how long an estimate took when it
	// was measured (gt-floskq).
	for _, got := range []struct{ name, text string }{
		{"gt spec lint --help", specLintCmd.Long},
		{"the --estimate usage", flag.Usage},
	} {
		if strings.Contains(got.text, "seconds") {
			t.Errorf("%s still claims the estimate's duration: %q", got.name, got.text)
		}
	}
}

// specEstimateRunnerForContext is an estimate run that observes the deadline of
// the context it is given, so a test sees what bounded the run.
func specEstimateRunnerForContext(fn func(context.Context, *beads.Issue) (estimate.Result, error)) specEstimateRunner {
	return specEstimateRunner{
		Estimate: func(ctx context.Context, _ estimate.Deps, issue *beads.Issue) (estimate.Result, error) {
			return fn(ctx, issue)
		},
		Deps: func() (estimate.Deps, error) { return estimate.Deps{}, nil },
	}
}

// specEstimateWriteCounter is a store that counts the writes it is asked for,
// so a test can assert a refused run wrote nothing.
type specEstimateWriteCounter struct {
	specEstimateStore
	updates  int
	comments int
}

func (c *specEstimateWriteCounter) Update(id string, opts beads.UpdateOptions) error {
	c.updates++
	return c.specEstimateStore.Update(id, opts)
}

func (c *specEstimateWriteCounter) AddComment(id, text string) error {
	c.comments++
	return c.specEstimateStore.AddComment(id, text)
}

// TestSpecLintEstimateRunsUnderTheLintsBound: --estimate's run is bounded by
// the lint's own wait rather than left under an unbounded context, so the
// estimator sees a deadline no later than EstimateWait (gt-floskq).
func TestSpecLintEstimateRunsUnderTheLintsBound(t *testing.T) {
	t.Parallel()
	const wait = 2 * time.Second
	run := specEstimateRunnerForContext(func(ctx context.Context, issue *beads.Issue) (estimate.Result, error) {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > wait {
			return estimate.Result{}, errors.New("the estimate ran without the lint's bound")
		}
		return estimate.Result{Points: 5, Minutes: 6.33, Inputs: []string{"shape"}, Rung: "shape", Hash: estimate.SectionHash(issue)}, nil
	})
	opts := specLintOpts{
		LintOverMinutes: 11,
		EstimateWait:    wait,
		Estimate: specLintEstimateRunFor(
			func(string) specEstimateStore { return specEstimateSeed() },
			func(string) specEstimateRunner { return run }),
	}
	spec := cleanSpec("gt-est", 2, "2026-01-01")
	var out, errOut bytes.Buffer
	err := runSpecLintAtWith(&out, &errOut, "", spec.ID, spec, nil, "", nil, false, time.Now(), opts)
	if err != nil {
		t.Fatalf("lint under the bound = %v, out %q", err, out.String())
	}
	if !strings.Contains(out.String(), "spec lint ok") {
		t.Errorf("verdict %q, want the clean line", out.String())
	}
}

// TestSpecLintDefaultEstimateWaitIsABound: the production constructor leaves
// EstimateWait unset, so the lint's own wait has to bound the run — a zero
// wait would expire the estimate before it read anything and refuse every
// bead, so a filer's --estimate must run under a live deadline (gt-floskq).
func TestSpecLintDefaultEstimateWaitIsABound(t *testing.T) {
	t.Parallel()
	opts, err := specLintOptsFor(nil, t.TempDir(), true, false, io.Discard)
	if err != nil {
		t.Fatalf("specLintOptsFor: %v", err)
	}
	opts.LintOverMinutes = 11
	opts.Estimate = specLintEstimateRunFor(
		func(string) specEstimateStore { return specEstimateSeed() },
		func(string) specEstimateRunner {
			return specEstimateRunnerForContext(func(ctx context.Context, issue *beads.Issue) (estimate.Result, error) {
				deadline, ok := ctx.Deadline()
				if !ok {
					return estimate.Result{}, errors.New("the estimate ran with no deadline")
				}
				if time.Until(deadline) > specLintEstimateWait {
					return estimate.Result{}, errors.New("the estimate ran under a longer wait than the lint's default")
				}
				return estimate.Result{Points: 5, Minutes: 6.3, Inputs: []string{"shape"}, Rung: "shape", Hash: estimate.SectionHash(issue)}, nil
			})
		})
	spec := cleanSpec("gt-est", 2, "2026-01-01")
	var out, errOut bytes.Buffer
	if err := runSpecLintAtWith(&out, &errOut, "", spec.ID, spec, nil, "", nil, false, time.Now(), opts); err != nil {
		t.Fatalf("lint with the default estimate wait = %v, out %q", err, out.String())
	}
	if !strings.Contains(out.String(), "spec lint ok") {
		t.Errorf("verdict %q, want the clean line", out.String())
	}
}

// TestSpecLintEstimateTimeoutIsRefused: an estimate that waits past the lint's
// bound is refused with the context error and writes nothing — a rung:none note
// left on a timed-out bead is keyed to the section hash, so later runs would
// read it as unchanged (gt-floskq).
func TestSpecLintEstimateTimeoutIsRefused(t *testing.T) {
	t.Parallel()
	run := specEstimateRunnerForContext(func(ctx context.Context, _ *beads.Issue) (estimate.Result, error) {
		<-ctx.Done()
		return estimate.Result{}, ctx.Err()
	})
	db := specEstimateSeed()
	store := &specEstimateWriteCounter{specEstimateStore: db}
	opts := specLintOpts{
		LintOverMinutes: 11,
		EstimateWait:    20 * time.Millisecond,
		Estimate: specLintEstimateRunFor(
			func(string) specEstimateStore { return store },
			func(string) specEstimateRunner { return run }),
	}
	spec := cleanSpec("gt-est", 2, "2026-01-01")
	var out, errOut bytes.Buffer
	err := runSpecLintAtWith(&out, &errOut, "", spec.ID, spec, nil, "", nil, false, time.Now(), opts)
	if code, _ := IsSilentExit(err); code != specLintExitRefused {
		t.Fatalf("exit code = %d, want %d (err %v, out %q)", code, specLintExitRefused, err, out.String())
	}
	if !strings.Contains(out.String(), "refused: estimate:") || !strings.Contains(out.String(), "context deadline exceeded") {
		t.Errorf("verdict %q does not report the expired estimate", out.String())
	}
	if strings.Contains(out.String(), "spec lint ok") {
		t.Errorf("a bead whose estimate timed out was read as clean: %q", out.String())
	}
	if store.updates != 0 || store.comments != 0 {
		t.Errorf("the timed-out estimate wrote %d label updates and %d comments, want 0 each", store.updates, store.comments)
	}
	if labels := specEstimateLabelsOn(t, db); len(labels) != 0 {
		t.Errorf("labels = %v, want none written", labels)
	}
	if comments := specEstimateCommentsOn(t, db); len(comments) != 0 {
		t.Errorf("comments = %q, want none written", comments)
	}
}

// TestSpecLintEstimateFailureStillRecordsNone: an estimator that fails on its
// own — not the lint giving up — keeps gt spec estimate's behaviour and records
// rung:none and its note, so the lint's refusal is explained on the bead
// (gt-floskq).
func TestSpecLintEstimateFailureStillRecordsNone(t *testing.T) {
	t.Parallel()
	db := specEstimateSeed()
	store := &specEstimateWriteCounter{specEstimateStore: db}
	stub := &specEstimateStub{err: errors.New("jev unreachable")}
	opts := specLintOpts{
		LintOverMinutes: 11,
		Estimate: specLintEstimateRunFor(
			func(string) specEstimateStore { return store },
			func(string) specEstimateRunner { return specEstimateRunnerFor(stub) }),
	}
	spec := cleanSpec("gt-est", 2, "2026-01-01")
	var out, errOut bytes.Buffer
	err := runSpecLintAtWith(&out, &errOut, "", spec.ID, spec, nil, "", nil, false, time.Now(), opts)
	if code, _ := IsSilentExit(err); code != specLintExitRefused {
		t.Fatalf("exit code = %d, want %d (err %v, out %q)", code, specLintExitRefused, err, out.String())
	}
	if !strings.Contains(out.String(), "refused: estimate: no estimate: jev unreachable") {
		t.Errorf("verdict %q does not report the estimator's failure", out.String())
	}
	if store.updates != 1 || store.comments != 1 {
		t.Errorf("the failed estimate wrote %d label updates and %d comments, want one each", store.updates, store.comments)
	}
	if labels := specEstimateLabelsOn(t, db); !slices.Contains(labels, "sp-rung:none") {
		t.Errorf("labels = %v, want sp-rung:none recorded", labels)
	}
	if comments := specEstimateCommentsOn(t, db); !strings.Contains(strings.Join(comments, "\n"), "jev unreachable") {
		t.Errorf("comments = %q, want the none note naming the failure", comments)
	}
}

// TestSpecLintEstimateWithGraphIsRefused: --graph checks an epic's children, so
// --estimate has no one bead to estimate; the pair is refused rather than
// silently dropping the estimate (gt-5ynb86).
func TestSpecLintEstimateWithGraphIsRefused(t *testing.T) {
	t.Parallel()
	err := runSpecLintOnWith(&cobra.Command{}, []string{"gt-epic"}, t.TempDir(), true, slingStores{}, true, false)
	if err == nil || !strings.Contains(err.Error(), "--estimate") {
		t.Fatalf("runSpecLintOnWith(--graph --estimate) = %v, want a refusal naming --estimate", err)
	}
}

// TestSpecLintEstimateRequiredRefusesMissingLabel: gt spec lint refuses a work
// bead carrying no sp-minutes label by default, and the refusal names the bead
// and the two commands a filer runs to write the estimate (gt-1cx0o0).
func TestSpecLintEstimateRequiredRefusesMissingLabel(t *testing.T) {
	t.Parallel()
	opts, err := specLintOptsFor(nil, t.TempDir(), false, false, io.Discard)
	if err != nil {
		t.Fatalf("specLintOptsFor: %v", err)
	}
	if !opts.RequireEstimate {
		t.Fatal("gt spec lint does not require an estimate by default")
	}
	spec := cleanSpec("gt-noest", 2, "2026-01-01")
	var out, errOut bytes.Buffer
	err = runSpecLintAtWith(&out, &errOut, "", spec.ID, spec, nil, "", nil, false, time.Now(), opts)
	if code, _ := IsSilentExit(err); code != specLintExitRefused {
		t.Fatalf("exit code = %d, want %d (err %v, out %q)", code, specLintExitRefused, err, out.String())
	}
	for _, want := range []string{
		"gt-noest",
		"no story-point estimate (no sp-minutes label)",
		"gt spec lint --estimate gt-noest",
		"gt spec estimate gt-noest",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("verdict %q does not name %q", out.String(), want)
		}
	}
}

// TestSpecLintEstimateRequiredRefusesUnreadableLabel: gt spec lint refuses a
// work bead whose sp-minutes label does not read by default, since with the
// size gate off nothing else reads it and the requirement must not pass an
// estimate it could not check (gt-uffeik).
func TestSpecLintEstimateRequiredRefusesUnreadableLabel(t *testing.T) {
	t.Parallel()
	opts, err := specLintOptsFor(nil, t.TempDir(), false, false, io.Discard)
	if err != nil {
		t.Fatalf("specLintOptsFor: %v", err)
	}
	spec := cleanSpec("gt-bad", 2, "2026-01-01")
	spec.Labels = []string{"sp-minutes:soon"}
	var out, errOut bytes.Buffer
	err = runSpecLintAtWith(&out, &errOut, "", spec.ID, spec, nil, "", nil, false, time.Now(), opts)
	if code, _ := IsSilentExit(err); code != specLintExitRefused {
		t.Fatalf("exit code = %d, want %d (err %v, out %q)", code, specLintExitRefused, err, out.String())
	}
	for _, want := range []string{
		"gt-bad",
		"estimate",
		`"sp-minutes:soon" is unreadable as sp-minutes`,
		"gt spec estimate gt-bad",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("verdict %q does not name %q", out.String(), want)
		}
	}
}

// TestSpecLintEstimateRequiredEstimateFlag: --estimate writes the label the
// requirement reads and the lint then passes; a bead that already carries the
// label passes with no estimator attached (gt-1cx0o0).
func TestSpecLintEstimateRequiredEstimateFlag(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		labels    []string
		estimate  bool
		wantCalls int
	}{
		{name: "no label, --estimate makes one", estimate: true, wantCalls: 1},
		{name: "the label is already on the bead", labels: []string{"sp-minutes:8.8"}, wantCalls: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stub := &specEstimateStub{result: estimate.Result{Points: 5, Minutes: 8.8, Inputs: []string{"shape"}, Rung: "all"}}
			opts, err := specLintOptsFor(nil, t.TempDir(), tc.estimate, false, io.Discard)
			if err != nil {
				t.Fatalf("specLintOptsFor: %v", err)
			}
			if !opts.RequireEstimate {
				t.Fatal("specLintOptsFor dropped the estimate requirement")
			}
			if tc.estimate {
				opts.Estimate = specLintEstimateRunFor(
					func(string) specEstimateStore { return specEstimateSeed() },
					func(string) specEstimateRunner { return specEstimateRunnerFor(stub) })
			}
			spec := cleanSpec("gt-est", 2, "2026-01-01")
			spec.Labels = tc.labels
			var out, errOut bytes.Buffer
			err = runSpecLintAtWith(&out, &errOut, "", spec.ID, spec, nil, "", nil, false, time.Now(), opts)
			if stub.calls != tc.wantCalls {
				t.Errorf("the estimator ran %d times, want %d", stub.calls, tc.wantCalls)
			}
			if err != nil {
				t.Fatalf("lint = %v, out %q, stderr %q", err, out.String(), errOut.String())
			}
			if !strings.Contains(out.String(), "spec lint ok") {
				t.Errorf("verdict %q, want the clean line", out.String())
			}
		})
	}
}

// TestSpecLintEstimateRequiredAllowUnestimated: --allow-unestimated turns the
// refusal off for a bead that cannot have an estimate yet — for a missing
// label, and for one that does not read — and a bead whose rung is none is not
// refused for a missing estimate (gt-1cx0o0, gt-uffeik).
func TestSpecLintEstimateRequiredAllowUnestimated(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		labels []string
		allow  bool
	}{
		{name: "no label, --allow-unestimated", allow: true},
		{name: "the rung is none", labels: []string{"sp-rung:none"}},
		{name: "the label does not read, --allow-unestimated", labels: []string{"sp-minutes:soon"}, allow: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			opts, err := specLintOptsFor(nil, t.TempDir(), false, tc.allow, io.Discard)
			if err != nil {
				t.Fatalf("specLintOptsFor: %v", err)
			}
			if opts.RequireEstimate == tc.allow {
				t.Fatalf("RequireEstimate = %v with --allow-unestimated %v, want them opposite", opts.RequireEstimate, tc.allow)
			}
			spec := cleanSpec("gt-noest", 2, "2026-01-01")
			spec.Labels = tc.labels
			var out, errOut bytes.Buffer
			if err := runSpecLintAtWith(&out, &errOut, "", spec.ID, spec, nil, "", nil, false, time.Now(), opts); err != nil {
				t.Fatalf("lint = %v, out %q, stderr %q", err, out.String(), errOut.String())
			}
			if !strings.Contains(out.String(), "spec lint ok") {
				t.Errorf("verdict %q, want the clean line", out.String())
			}
		})
	}
}
