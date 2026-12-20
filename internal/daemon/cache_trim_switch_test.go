package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/diskmaint/disks"
	"github.com/steveyegge/gastown/internal/jobledger"
	"github.com/steveyegge/gastown/internal/polecat/cachevol"
)

// viaJobWithin runs cacheTrimClaimViaJob on the fixture's claim and returns its
// result, or an error if the call has not returned within bound: a Job that
// never finishes must end the call, not hang the test.
func viaJobWithin(bound time.Duration, f *cacheTrimFixture, apply bool, trimmed map[string]string) (bool, <-chan bool, error) {
	done := make(chan bool, 1)
	go func() {
		done <- f.d.cacheTrimClaimViaJob(context.Background(), "/kubeconfig", cacheTrimClaim{ClaimName: cacheTrimClaimName},
			"gastown-polecat:dev", cacheTrimNamespace, 1<<30, apply, trimmed)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), bound)
	defer cancel()
	select {
	case ok := <-done:
		return ok, done, nil
	case <-ctx.Done():
		return false, done, fmt.Errorf("cacheTrimClaimViaJob did not return within %s: a Job the fake never finishes hung the call", bound)
	}
}

// viaJob is viaJobWithin at the hang guard, failing the test on a hang.
func viaJob(t *testing.T, f *cacheTrimFixture, apply bool, trimmed map[string]string) bool {
	t.Helper()
	ok, _, err := viaJobWithin(workspaceHangGuard, f, apply, trimmed)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

// TestCacheTrimViaJobHeldWaitFailsTheHelper pins that a claim Job wait the fake
// never finishes ends the helper with its named error at the bound it is given,
// so the guard the other tests rely on is driven.
func TestCacheTrimViaJobHeldWaitFailsTheHelper(t *testing.T) {
	t.Parallel()
	f := newCacheTrimFixture(t, "", nil)
	// The abandoned call finishes once the hold is released, and it writes the run
	// into the town's temp dir: wait for it before the dir is removed. Registered
	// before the hold, so it runs after the hold's release (cleanups run last in,
	// first out) and before the temp dir goes.
	var finished <-chan bool
	t.Cleanup(func() {
		if finished != nil {
			<-finished
		}
	})
	held := cacheTrimFailWaitHold(t, f, cacheTrimClaimJobWaitVerb)
	var err error
	if _, finished, err = viaJobWithin(50*time.Millisecond, f, true, map[string]string{}); err == nil || !strings.Contains(err.Error(), "did not return within 50ms") {
		t.Fatalf("a held wait = %v; want the helper's named error at its bound", err)
	}
	held.await(t)
}

// TestCacheTrimViaJobUsesTheClaimJobOnly pins that the claim is trimmed by the
// claim Job and nothing else: the Job is applied, no exec runs in a seat pod,
// no lister Job is applied, and the run reports a trim.
func TestCacheTrimViaJobUsesTheClaimJobOnly(t *testing.T) {
	t.Parallel()
	f := newCacheTrimFixture(t, "", map[string]cliReply{
		cacheTrimClaimJobLogVerb: {stdout: "removed 4 absent 1 kept 2\n"},
	})
	if !viaJob(t, f, true, map[string]string{}) {
		t.Fatalf("a finished claim Job = false, want true; log: %s", f.log)
	}
	if applied := f.applied(t); len(applied) != 1 || applied[0] != "Job "+cacheTrimJob {
		t.Errorf("the run applied %v; want only the claim Job %s", applied, cacheTrimJob)
	}
	for _, verb := range f.verbs() {
		if strings.HasPrefix(verb, "exec ") || strings.Contains(verb, " exec ") {
			t.Errorf("the run made an exec call %q; the claim Job is the only route", verb)
		}
	}
}

// TestCacheTrimViaJobFailureReturnsFalse pins that a claim Job whose result
// line cannot be read is logged as a failure and returns false, never a
// recorded trim.
func TestCacheTrimViaJobFailureReturnsFalse(t *testing.T) {
	t.Parallel()
	f := newCacheTrimFixture(t, "", map[string]cliReply{
		cacheTrimClaimJobLogVerb: {stdout: ""},
	})
	if viaJob(t, f, true, map[string]string{}) {
		t.Fatalf("a claim Job with no result line = true, want false")
	}
	if want := "cache trim " + cacheTrimClaimName + " in " + cacheTrimNamespace + ": failed: "; !strings.Contains(f.log.String(), want) {
		t.Errorf("the log lacks %q; log: %s", want, f.log)
	}
}

// TestCacheTrimViaJobRefusesASecondClaimInANamespace pins that a namespace
// whose claim was already trimmed this pass is a verdict: nothing is applied and
// the run returns true, as the old route did.
func TestCacheTrimViaJobRefusesASecondClaimInANamespace(t *testing.T) {
	t.Parallel()
	f := newCacheTrimFixture(t, "", nil)
	if !viaJob(t, f, true, map[string]string{cacheTrimNamespace: "gt-cache-other"}) {
		t.Fatalf("a second claim in one namespace = false, want true (a verdict, not a retry)")
	}
	if applied := f.applied(t); len(applied) != 0 {
		t.Errorf("the refused claim applied %v; want nothing", applied)
	}
	if !strings.Contains(f.log.String(), "gt-cache-other") {
		t.Errorf("the refusal does not name the claim already trimmed; log: %s", f.log)
	}
}

// TestCacheTrimViaJobStopsAtAPodReadItCannotMake pins that a pod list the
// cluster cannot answer trims nothing and returns false.
func TestCacheTrimViaJobStopsAtAPodReadItCannotMake(t *testing.T) {
	t.Parallel()
	f := newCacheTrimFixture(t, "", map[string]cliReply{
		"get pods -n " + cacheTrimNamespace + " -o json": {stderr: "error: connection refused", code: 1},
	})
	if viaJob(t, f, true, map[string]string{}) {
		t.Fatalf("an unreadable pod list = true, want false")
	}
	if applied := f.applied(t); len(applied) != 0 {
		t.Errorf("the run applied %v with no sandbox count; want nothing", applied)
	}
}

// TestCacheTrimViaJobDryRunAppliesNothing pins that a dry run logs the Job it
// would apply, applies nothing and still returns true.
func TestCacheTrimViaJobDryRunAppliesNothing(t *testing.T) {
	t.Parallel()
	f := newCacheTrimFixture(t, "", nil)
	if !viaJob(t, f, false, map[string]string{}) {
		t.Fatalf("a dry run = false, want true; log: %s", f.log)
	}
	if applied := f.applied(t); len(applied) != 0 {
		t.Errorf("a dry run applied %v; want nothing", applied)
	}
	if !strings.Contains(f.log.String(), "dry_run") {
		t.Errorf("a dry run logged no dry_run line; log: %s", f.log)
	}
}

// TestCacheTrimViaJobPassesTheSandboxCount pins that the Job's planner is told
// how many sandboxes mount the claim: the fixture's one running pod is `1`.
func TestCacheTrimViaJobPassesTheSandboxCount(t *testing.T) {
	t.Parallel()
	f := newCacheTrimFixture(t, "", map[string]cliReply{
		cacheTrimClaimJobLogVerb: {stdout: "removed 0 absent 0 kept 0\n"},
	})
	if !viaJob(t, f, true, map[string]string{}) {
		t.Fatalf("a finished claim Job = false, want true; log: %s", f.log)
	}
	// The applied document is indented JSON, so the flag and its value are
	// matched through whitespace.
	for _, call := range f.cli.recorded() {
		if strings.HasPrefix(cacheTrimVerb(call.args), "apply ") && sandboxesFlag.MatchString(call.stdin) {
			return
		}
	}
	t.Error("no applied document carries --sandboxes 1; the planner was not told the sandbox count")
}

// sandboxesFlag is the claim Job's `--sandboxes 1` argument pair in an applied
// JSON document, whatever its indentation.
var sandboxesFlag = regexp.MustCompile(`"--sandboxes",\s*"1"`)

// sandboxesZeroFlag is the same pair for a claim no pod mounts.
var sandboxesZeroFlag = regexp.MustCompile(`"--sandboxes",\s*"0"`)

// TestCacheTrimViaJobAppliesWithZeroSandboxes pins that a readable pod list with
// no pod mounting the claim is not a refusal: the claim Job mounts the claim
// itself, so it is applied with a sandbox count of 0.
func TestCacheTrimViaJobAppliesWithZeroSandboxes(t *testing.T) {
	t.Parallel()
	f := newCacheTrimFixture(t, "", map[string]cliReply{
		"get pods -n " + cacheTrimNamespace + " -o json": {stdout: `{"items":[]}`},
		cacheTrimClaimJobLogVerb:                         {stdout: "removed 0 absent 0 kept 0\n"},
	})
	if !viaJob(t, f, true, map[string]string{}) {
		t.Fatalf("a claim no pod mounts = false, want true; log: %s", f.log)
	}
	for _, call := range f.cli.recorded() {
		if strings.HasPrefix(cacheTrimVerb(call.args), "apply ") && sandboxesZeroFlag.MatchString(call.stdin) {
			return
		}
	}
	t.Error("no applied document carries --sandboxes 0 for a claim no pod mounts")
}

// TestCacheTrimSwitchRecordsTheRun pins that a finished claim trim appends one
// run with outcome ok and the Job's counts.
func TestCacheTrimSwitchRecordsTheRun(t *testing.T) {
	t.Parallel()
	f := newCacheTrimFixture(t, "", map[string]cliReply{
		cacheTrimClaimJobLogVerb: {stdout: "removed 4 absent 1 kept 2\n"},
	})
	if !viaJob(t, f, true, map[string]string{}) {
		t.Fatalf("a finished claim Job = false, want true; log: %s", f.log.String())
	}
	runs := f.jobRuns(t)
	if len(runs) != 1 || runs[0].Outcome != cacheTrimRunOK {
		t.Fatalf("the ledger holds %+v, want one run with outcome %q", runs, cacheTrimRunOK)
	}
	for stat, n := range map[string]int64{cacheTrimStatTrimmedFiles: 4, cacheTrimStatAbsentFiles: 1, cacheTrimStatKeptFiles: 2} {
		if got := runs[0].Stats[stat]; got != n {
			t.Errorf("the run's %s = %d, want %d", stat, got, n)
		}
	}
}

// cacheTrimClaimPlanLogVerb is the read of the plan (init) container log cacheTrimPlanStats parses.
const cacheTrimClaimPlanLogVerb = "logs job/" + cacheTrimJob + " -n " + cacheTrimNamespace + " -c plan"

// cacheTrimStatsTrimLog is the trim container's log TestCacheTrimStatsRecorded
// reads: the removal line, then the result line the counts are read from last.
const cacheTrimStatsTrimLog = goodTrimRemovalLine + cacheTrimResultLine

const cacheTrimResultLine = "removed 4 absent 1 kept 2\n"

// TestCacheTrimStatsRecorded pins that a finished run and a late-read run each
// record the plan line's stats, the removal line's stats and cap_bytes in the
// ledger, and that a Job whose logs hold neither line is recorded ok with none of
// those line stats, logging which line and why and parking nothing.
func TestCacheTrimStatsRecorded(t *testing.T) {
	t.Parallel()
	wantStats := maps.Clone(goodTrimPlanStats)
	maps.Copy(wantStats, map[string]int64{"removed_bytes": 40, "removal_ms": 25, "cap_bytes": 1 << 30})
	for _, tc := range []struct {
		name        string
		mark        bool
		success     bool
		wantRemoval bool
		plan        cliReply
		trimLog     string
		wantLog     []string
	}{
		{name: "a finished run records both lines", success: true, plan: cliReply{stdout: goodTrimPlanLine}, trimLog: cacheTrimStatsTrimLog},
		{name: "a late-read run records both lines", mark: true, success: true, plan: cliReply{stdout: goodTrimPlanLine}, trimLog: cacheTrimStatsTrimLog},
		{name: "an image printing neither line records ok without the line stats", plan: cliReply{}, trimLog: cacheTrimResultLine,
			wantLog: []string{"the plan line's stats are left out of the run", "the removal line's stats are left out of the run"}},
		{name: "an unreadable plan log records ok without the plan stats", wantRemoval: true, trimLog: cacheTrimStatsTrimLog,
			plan:    cliReply{stderr: "error: container plan is not valid", code: 1},
			wantLog: []string{"the plan log could not be read; its stats are left out of the run"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCacheTrimFixture(t, "", map[string]cliReply{
				cacheTrimExistingVerb:     {stdout: cacheTrimCompletedJSON},
				cacheTrimClaimJobLogVerb:  {stdout: tc.trimLog},
				cacheTrimClaimPlanLogVerb: tc.plan,
			})
			if tc.mark {
				f.d.cacheTrimSetPending(cacheTrimNamespace, cacheTrimClaimName, true)
			}
			if !viaJob(t, f, true, map[string]string{}) {
				t.Fatalf("the pass = false, want true; log: %s", f.log.String())
			}
			runs := f.jobRuns(t)
			if len(runs) == 0 || runs[0].Outcome != cacheTrimRunOK {
				t.Fatalf("the ledger holds %+v, want an ok run first; log: %s", runs, f.log.String())
			}
			stats := runs[0].Stats
			if tc.success {
				for name, value := range wantStats {
					if got, present := stats[name]; !present || got != value {
						t.Errorf("the run's %s = %d (present %v), want %d", name, got, present, value)
					}
				}
				return
			}
			for name := range goodTrimPlanStats {
				if _, present := stats[name]; present {
					t.Errorf("the run recorded plan stat %s with no readable plan line: %v", name, stats)
				}
			}
			if _, present := stats["removed_bytes"]; present != tc.wantRemoval {
				t.Errorf("the run's removed_bytes present = %v, want %v; stats %v", present, tc.wantRemoval, stats)
			}
			if f.d.cacheTrimParked(cacheTrimNamespace, cacheTrimClaimName) {
				t.Error("a Job without its line stats parked the claim")
			}
			for _, want := range tc.wantLog {
				if !strings.Contains(f.log.String(), want) {
					t.Errorf("the log lacks %q; log: %s", want, f.log.String())
				}
			}
		})
	}
}

// TestCacheTrimSwitchRecordsNoRunOnADryRunAndAFailedRunOnAnUnreadableResult pins that a dry run records no
// run, and that a Job whose result cannot be read records a failed run and never
// an ok run with zero counts.
func TestCacheTrimSwitchRecordsNoRunOnADryRunAndAFailedRunOnAnUnreadableResult(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		apply     bool
		wantOK    bool
		wantRuns  []string
		overrides map[string]cliReply
	}{
		{name: "dry run", apply: false, wantOK: true},
		{name: "unreadable result", apply: true, wantOK: false, wantRuns: []string{cacheTrimRunFailed}, overrides: map[string]cliReply{cacheTrimClaimJobLogVerb: {stdout: ""}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCacheTrimFixture(t, "", tc.overrides)
			if got := viaJob(t, f, tc.apply, map[string]string{}); got != tc.wantOK {
				t.Errorf("viaJob = %v, want %v; log: %s", got, tc.wantOK, f.log.String())
			}
			var outcomes []string
			for _, run := range f.jobRuns(t) {
				outcomes = append(outcomes, run.Outcome)
			}
			if !slices.Equal(outcomes, tc.wantRuns) {
				t.Errorf("the ledger holds outcomes %v, want %v", outcomes, tc.wantRuns)
			}
		})
	}
}

// TestCacheTrimSwitchLogsTheFinish pins that a finished claim trim logs one line
// with the Job's counts and the time since its start, and a dry run logs none.
func TestCacheTrimSwitchLogsTheFinish(t *testing.T) {
	t.Parallel()
	for _, apply := range []bool{true, false} {
		f := newCacheTrimFixture(t, "", map[string]cliReply{
			cacheTrimClaimJobLogVerb: {stdout: "removed 4 absent 1 kept 2\n"},
		})
		// The first reading of the clock is the run's start; every later one is
		// ninety seconds on.
		var read atomic.Bool
		f.d.diskMaint.now = func() time.Time {
			if read.Swap(true) {
				return diskMaintNow.Add(90 * time.Second)
			}
			return diskMaintNow
		}
		if !viaJob(t, f, apply, map[string]string{}) {
			t.Fatalf("apply=%v: a claim Job = false, want true; log: %s", apply, f.log.String())
		}
		want := "cache trim " + cacheTrimClaimName + " in " + cacheTrimNamespace + " finished: removed 4 absent 1 kept 2 elapsed 1m30s"
		if got := strings.Contains(f.log.String(), want); got != apply {
			t.Errorf("apply=%v: the log holds the finish line = %v, want %v; log: %s", apply, got, apply, f.log.String())
		}
	}
}

// TestCacheTrimSwitchParksOnEveryFailure pins that a claim whose trim fails is
// parked: a failed apply, a failed Job and an unreadable result line each record
// one failed run, raise the claim's failure item and return false, and the next
// pass for that claim makes no cluster call, says PARKED and returns true.
func TestCacheTrimSwitchParksOnEveryFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		overrides map[string]cliReply
		hold      bool
	}{
		{"a failed apply", map[string]cliReply{cacheTrimApplyVerb: {stderr: "invalid manifest", code: 1}}, false},
		{"a failed Job", map[string]cliReply{
			cacheTrimFailWaitFailedVerb:  {},
			cacheTrimFailWaitTrimLogVerb: {stdout: "could not remove /claim/x: permission denied\n"},
		}, true},
		{"an unreadable result line", map[string]cliReply{cacheTrimClaimJobLogVerb: {stdout: ""}}, false},
		{"a pod list that cannot be read", map[string]cliReply{"get pods -n " + cacheTrimNamespace + " -o json": {stderr: "error: connection refused", code: 1}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCacheTrimFixture(t, "", tc.overrides)
			if tc.hold {
				cacheTrimFailWaitHold(t, f, cacheTrimFailWaitCompleteVerb)
			}
			if viaJob(t, f, true, map[string]string{}) {
				t.Fatalf("a failed trim = true, want false; log: %s", f.log.String())
			}
			if runs := f.jobRuns(t); len(runs) != 1 || runs[0].Outcome != cacheTrimRunFailed {
				t.Errorf("the ledger holds %+v, want one run with outcome %q", runs, cacheTrimRunFailed)
			}
			if !f.d.cacheTrimParked(cacheTrimNamespace, cacheTrimClaimName) {
				t.Errorf("the claim is not parked after its trim failed")
			}
			if items := f.noOpItems(t); len(items) != 1 || items[0].Key != cacheTrimFailedKey(cacheTrimNamespace, cacheTrimClaimName) {
				t.Errorf("the attention items = %+v, want the claim's one failure item", items)
			}
			calls := len(f.cli.recorded())
			if !viaJob(t, f, true, map[string]string{}) {
				t.Errorf("a parked claim = false, want true (a verdict, no retry)")
			}
			if got := len(f.cli.recorded()); got != calls {
				t.Errorf("the parked claim made %d more cluster calls, want none", got-calls)
			}
			if !strings.Contains(f.log.String(), "PARKED after a failure; nothing trimmed until the daemon restarts") {
				t.Errorf("the parked pass did not say PARKED; log: %s", f.log.String())
			}
		})
	}
}

// TestCacheTrimSwitchDoesNotParkAPendingJob pins that a Job still running when
// the wait ends is not a failure: nothing is parked, no run is recorded and the
// claim is a verdict, so the pass returns true.
func TestCacheTrimSwitchDoesNotParkAPendingJob(t *testing.T) {
	t.Parallel()
	f := newCacheTrimFixture(t, "", map[string]cliReply{
		cacheTrimClaimJobWaitVerb: {stderr: "error: timed out waiting for the condition", code: 1},
		cacheTrimJobStateVerb:     {stdout: `{"status":{"active":1}}`},
	})
	if !viaJob(t, f, true, map[string]string{}) {
		t.Fatalf("a pending Job = false, want true (a verdict); log: %s", f.log.String())
	}
	if f.d.cacheTrimParked(cacheTrimNamespace, cacheTrimClaimName) {
		t.Errorf("a Job still running parked its claim")
	}
	if runs := f.jobRuns(t); len(runs) != 0 {
		t.Errorf("a pending Job recorded %+v, want no run", runs)
	}
}

// TestCacheTrimNothingRemovable pins that an apply whose Job fails with the plan
// step's verdict that the rules allow no removal is a trim that removed nothing,
// not a failed trim: the claim is not parked, the run is recorded ok with zero
// counts, its pending mark is spent and the disk decides its item. Any other
// plan-step failure still records a failed run and parks.
func TestCacheTrimNothingRemovable(t *testing.T) {
	t.Parallel()
	const at = "the claim at /cache "
	for _, tc := range []struct {
		name, plan, outcome string
	}{
		{"over the cap", "trim-list-write: " + at + "is 19091966761 bytes over its 10737418240-byte cap and no removal the rules allow closes it", cacheTrimRunOK},
		{"under the cap", "trim-list-write: " + at + "is under its 10737418240-byte cap: nothing to trim", cacheTrimRunOK},
		{"another plan-step failure", "trim-list-write: " + at + "is not a directory", cacheTrimRunFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCacheTrimFixture(t, "", map[string]cliReply{
				cacheTrimFailWaitFailedVerb:  {},
				cacheTrimFailWaitTrimLogVerb: {stdout: "\n"},
				cacheTrimFailWaitPlanLogVerb: {stdout: tc.plan + "\n"},
			})
			verdict := tc.outcome == cacheTrimRunOK
			key := cacheTrimNoOpKey(cacheTrimNamespace, cacheTrimClaimName)
			f.d.diskMaint.readDisks = func(context.Context) []disks.Reading {
				return []disks.Reading{{Name: diskMaintDiskColima, UsedPct: 50}}
			}
			f.d.cacheTrimNoOp.raise(attention.Item{Key: key})
			f.d.cacheTrimSetPending(cacheTrimNamespace, cacheTrimClaimName, true)
			held := cacheTrimFailWaitHold(t, f, cacheTrimFailWaitCompleteVerb)
			ok := viaJob(t, f, true, map[string]string{})
			held.await(t)
			if ok != verdict {
				t.Errorf("the pass = %v, want %v; log: %s", ok, verdict, f.log.String())
			}
			if got, want := f.d.cacheTrimParked(cacheTrimNamespace, cacheTrimClaimName), !verdict; got != want {
				t.Errorf("parked = %v, want %v; log: %s", got, want, f.log.String())
			}
			runs := f.jobRuns(t)
			if len(runs) != 1 {
				t.Fatalf("the ledger holds %d runs, want one: %+v", len(runs), runs)
			}
			if runs[0].Outcome != tc.outcome {
				t.Errorf("the run's outcome = %q, want %q", runs[0].Outcome, tc.outcome)
			}
			if f.d.cacheTrimIsPending(cacheTrimNamespace, cacheTrimClaimName) {
				t.Errorf("the mark is still set after the run")
			}
			if !verdict {
				return
			}
			if !maps.Equal(runs[0].Stats, map[string]int64{
				cacheTrimStatTrimmedFiles: 0, cacheTrimStatAbsentFiles: 0, cacheTrimStatKeptFiles: 0}) {
				t.Errorf("the ok run's stats = %v, want zero trimmed, absent and kept", runs[0].Stats)
			}
			reason := strings.TrimPrefix(tc.plan, "trim-list-write: ")
			if want := "nothing may be removed: " + reason; !strings.Contains(f.log.String(), want) {
				t.Errorf("the log lacks %q; log: %s", want, f.log.String())
			}
			if strings.Contains(f.log.String(), "applying the trim Job") || strings.Contains(f.log.String(), "failed") {
				t.Errorf("the verdict line holds the failed Job's error chain; log: %s", f.log.String())
			}
			// A disk under the early percent clears the item: only the verdict's
			// item decision reaches cacheTrimDiskItem.
			if slices.ContainsFunc(f.noOpItems(t), func(it attention.Item) bool { return it.Key == key }) {
				t.Errorf("a verdict left the claim's no-op item, want it cleared by the disk")
			}
		})
	}
}

// TestCacheTrimPendingJobStartsNothingAndDoesNotPark pins that a claim Job still
// running at the wait is a verdict: logged as still running, no run recorded,
// not parked, and the pass returns true. A second pass while it runs applies
// no second Job.
func TestCacheTrimPendingJobStartsNothingAndDoesNotPark(t *testing.T) {
	t.Parallel()
	replies := map[string]cliReply{
		cacheTrimClaimJobWaitVerb: {stderr: "error: timed out waiting for the condition", code: 1},
		cacheTrimJobStateVerb:     {stdout: `{"status":{"active":1}}`},
	}
	f := newCacheTrimFixture(t, "", replies)
	if !viaJob(t, f, true, map[string]string{}) {
		t.Fatalf("a pending Job = false, want true (a verdict); log: %s", f.log.String())
	}
	want := "cache trim " + cacheTrimClaimName + " in " + cacheTrimNamespace + ": the trim Job " + cacheTrimJob + " is still running; its result is read at the next pass"
	if !strings.Contains(f.log.String(), want) || strings.Contains(f.log.String(), "failed:") {
		t.Errorf("the log lacks the still-running line or logs a failure; log: %s", f.log.String())
	}
	if runs := f.jobRuns(t); len(runs) != 0 || f.d.cacheTrimParked(cacheTrimNamespace, cacheTrimClaimName) {
		t.Errorf("a pending Job recorded %+v or parked the claim; want neither", runs)
	}
	// The Job the first pass applied is running now: the next pass must read it
	// as running and apply nothing.
	f.setOverride(cacheTrimExistingVerb, cliReply{stdout: cacheTrimRunningJobJSON})
	f.setOverride(cacheTrimJobPodsVerb(cacheTrimJob), cacheTrimPodsReply(cacheTrimJobPodJSON("Running", diskMaintNow, "", cacheTrimForgejoPolecat)))
	if !viaJob(t, f, true, map[string]string{}) {
		t.Fatalf("a second pass while the Job runs = false, want true (a verdict); log: %s", f.log.String())
	}
	if applied := f.applied(t); len(applied) != 1 || applied[0] != "Job "+cacheTrimJob {
		t.Errorf("the applied Jobs = %v; want only the first pass's %s, no second Job", applied, cacheTrimJob)
	}
}

// TestCacheTrimSwitchParkedClaimStillHoldsItsNamespace pins that a parked claim
// keeps the same-namespace marker: the failed Job and pods of the parked claim
// may still be there and a trim's labels cannot tell two claims' objects apart,
// so a second claim in that namespace is refused on the pass after the failure
// and applies nothing.
func TestCacheTrimSwitchParkedClaimStillHoldsItsNamespace(t *testing.T) {
	t.Parallel()
	const second = "gt-other-cache"
	f := newCacheTrimFixture(t, "", nil)
	f.d.cacheTrimPark(cacheTrimNamespace, cacheTrimClaimName, errors.New("an earlier pass failed"))
	trimmed := map[string]string{} // one pass's ledger, as cacheTrim builds it
	run := func(claim string) bool {
		return f.d.cacheTrimClaimViaJob(context.Background(), "/kubeconfig", cacheTrimClaim{ClaimName: claim},
			"gastown-polecat:dev", cacheTrimNamespace, 1<<30, true, trimmed)
	}
	if !run(cacheTrimClaimName) {
		t.Fatalf("a parked claim = false, want true (a verdict)")
	}
	if !run(second) {
		t.Fatalf("a second claim in the parked claim's namespace = false, want true (refused)")
	}
	if applied := f.applied(t); len(applied) != 0 {
		t.Errorf("the second claim applied %v, want nothing: the parked claim still holds the namespace", applied)
	}
	if !strings.Contains(f.log.String(), "is trimmed in the same namespace") {
		t.Errorf("the second claim's refusal is not logged; log: %s", f.log.String())
	}
}

// cacheTrimCompletedJSON is the earlier trim Job as a finished one: its Complete
// condition is true and it is not active.
const cacheTrimCompletedJSON = `{"items":[{"kind":"Job","metadata":{"name":"` + cacheTrimJob + `","namespace":"` + cacheTrimNamespace + `",` +
	`"labels":{"app.kubernetes.io/name":"polecat-cache-trim","app.kubernetes.io/managed-by":"gt"}},` +
	`"status":{"conditions":[{"type":"Complete","status":"True"}]}}]}`

// TestCacheTrimSwitchParkIsPerClaim pins that a parked claim does not stop
// another claim's trim: claim A in openshell fails its apply and is parked, and
// claim B in another namespace, on the same pass, is trimmed and finished. The
// park is keyed on the namespace and the claim, so B is judged on its own.
func TestCacheTrimSwitchParkIsPerClaim(t *testing.T) {
	t.Parallel()
	const otherNamespace = "openshell-other"
	const otherClaim = "gt-other-cache"
	f := newCacheTrimFixture(t, "", map[string]cliReply{
		cacheTrimApplyVerb:                           {stderr: "invalid manifest", code: 1},
		"get pods -n " + otherNamespace + " -o json": {stdout: `{"items":[]}`},
	})
	trimmed := map[string]string{} // one pass's ledger, shared by both claims
	if viaJob(t, f, true, trimmed) {
		t.Fatalf("claim A's failed trim = true, want false; log: %s", f.log.String())
	}
	if !f.d.cacheTrimParked(cacheTrimNamespace, cacheTrimClaimName) {
		t.Fatalf("claim A is not parked after its apply failed")
	}
	if !f.d.cacheTrimClaimViaJob(context.Background(), "/kubeconfig", cacheTrimClaim{ClaimName: otherClaim},
		"gastown-polecat:dev", otherNamespace, 1<<30, true, trimmed) {
		t.Fatalf("claim B = false, want true (trimmed); log: %s", f.log.String())
	}
	if f.d.cacheTrimParked(otherNamespace, otherClaim) {
		t.Errorf("claim B is parked: claim A's park stopped its trim")
	}
	if applied := f.applied(t); !slices.Contains(applied, "Job "+cacheTrimJobName(otherClaim)) {
		t.Errorf("the applied documents = %v, want claim B's trim Job", applied)
	}
	if !strings.Contains(f.log.String(), "cache trim "+otherClaim+" in "+otherNamespace+" finished:") {
		t.Errorf("claim B's trim did not finish; log: %s", f.log.String())
	}
	if !f.d.cacheTrimParked(cacheTrimNamespace, cacheTrimClaimName) {
		t.Errorf("claim A lost its park after claim B's trim")
	}
}

// TestCacheTrimLateResultIsRead pins that an earlier claim Job which completed
// after its wait has its result line read and recorded at the next pass, before
// cacheTrimApply deletes it as stale and applies the new Job.
func TestCacheTrimLateResultIsRead(t *testing.T) {
	t.Parallel()
	f := newCacheTrimFixture(t, "", map[string]cliReply{
		cacheTrimExistingVerb:    {stdout: cacheTrimCompletedJSON},
		cacheTrimClaimJobLogVerb: {stdout: "removed 3 absent 1 kept 2\n"},
	})
	f.d.cacheTrimSetPending(cacheTrimNamespace, cacheTrimClaimName, true)
	if !viaJob(t, f, true, map[string]string{}) {
		t.Fatalf("a pass beside a completed earlier Job = false, want true; log: %s", f.log.String())
	}
	read, ok := f.indexOf(cacheTrimClaimJobLogVerb)
	if !ok {
		t.Fatalf("the earlier Job's result line was never read; calls: %v", f.verbs())
	}
	deleteVerb := "delete job " + cacheTrimJob + " -n " + cacheTrimNamespace + " --ignore-not-found --wait=true --timeout=60s"
	deleted, ok := f.indexAfter(deleteVerb, read)
	if !ok {
		t.Fatalf("the stale Job was not deleted after its result was read; calls: %v", f.verbs())
	}
	if _, ok := f.indexAfter(cacheTrimApplyVerb, deleted); !ok {
		t.Errorf("the new Job was not applied after the stale one was deleted; calls: %v", f.verbs())
	}
	runs := f.jobRuns(t)
	if len(runs) == 0 || runs[0].Outcome != cacheTrimRunOK || runs[0].Stats[cacheTrimStatTrimmedFiles] != 3 {
		t.Errorf("the ledger holds %+v, want the earlier Job's run first, with outcome %q and 3 trimmed files", runs, cacheTrimRunOK)
	}
}

// TestCacheTrimLateResultIsNotReadUnlessCompleted pins the two refusals: an
// earlier Job still running and one that has not completed leave their result
// unread, so no run is recorded from a log that is not there yet.
func TestCacheTrimLateResultIsNotReadUnlessCompleted(t *testing.T) {
	t.Parallel()
	const head = `{"items":[{"kind":"Job","metadata":{"name":"` + cacheTrimJob + `","namespace":"` + cacheTrimNamespace + `",` +
		`"labels":{"app.kubernetes.io/name":"polecat-cache-trim","app.kubernetes.io/managed-by":"gt"}},"status":`
	for name, status := range map[string]string{
		"a Job still running":          `{"active":1}`,
		"a Job that has not completed": `{"conditions":[{"type":"Complete","status":"False"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newCacheTrimFixture(t, "", map[string]cliReply{
				cacheTrimExistingVerb: {stdout: head + status + `}]}`},
			})
			// A Job still running is the pending verdict (no failure, nothing recorded
			// from it); one not complete has nothing to read and applies the new Job.
			got := viaJob(t, f, true, map[string]string{})
			if name == "a Job still running" && !got {
				t.Errorf("%s: the pass verdict = false, want true (pending is a verdict)", name)
			}
			for _, run := range f.jobRuns(t) {
				if run.Outcome == cacheTrimRunFailed {
					t.Errorf("%s: a failed run was recorded: %+v", name, run)
				}
			}
			// The new Job's own result line is read after its apply; the earlier
			// Job's would be read before it. No read before the apply is the
			// refusal.
			read, readOK := f.indexOf(cacheTrimClaimJobLogVerb)
			apply, applyOK := f.indexOf(cacheTrimApplyVerb)
			if readOK && (!applyOK || read < apply) {
				t.Errorf("%s: the earlier Job's result line was read before the new Job was applied; calls: %v", name, f.verbs())
			}
		})
	}
}

// TestCacheTrimLateResultMalformedParks pins the alarming branch of the late
// read: an earlier Job that completed with no result line, or one that cannot be
// parsed, records one FAILED run and parks the claim, and the next pass for the
// claim makes no cluster call.
func TestCacheTrimLateResultMalformedParks(t *testing.T) {
	t.Parallel()
	for name, log := range map[string]string{
		"a missing result line":   "",
		"a malformed result line": "removed twelve absent 1 kept 3\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newCacheTrimFixture(t, "", map[string]cliReply{
				cacheTrimExistingVerb:    {stdout: cacheTrimCompletedJSON},
				cacheTrimClaimJobLogVerb: {stdout: log},
			})
			f.d.cacheTrimSetPending(cacheTrimNamespace, cacheTrimClaimName, true)
			if viaJob(t, f, true, map[string]string{}) {
				t.Fatalf("%s: an earlier Job read late = true, want false (a failure)", name)
			}
			if runs := f.jobRuns(t); len(runs) != 1 || runs[0].Outcome != cacheTrimRunFailed {
				t.Errorf("%s: the ledger holds %+v, want one run with outcome %q", name, runs, cacheTrimRunFailed)
			}
			if !f.d.cacheTrimParked(cacheTrimNamespace, cacheTrimClaimName) {
				t.Errorf("%s: the claim is not parked", name)
			}
			// A parked claim never reaches the late read again, and every other park
			// clears the mark, so a failed late read does too.
			if f.d.cacheTrimIsPending(cacheTrimNamespace, cacheTrimClaimName) {
				t.Errorf("%s: the failed late read left the pending mark set", name)
			}
			calls := len(f.cli.recorded())
			if !viaJob(t, f, true, map[string]string{}) {
				t.Errorf("%s: a parked claim = false, want true (a verdict)", name)
			}
			if got := len(f.cli.recorded()); got != calls {
				t.Errorf("%s: the parked claim made %d more cluster calls, want none", name, got-calls)
			}
		})
	}
}

// TestCacheTrimLateFailureNamesTheLogAndTheDeadline pins that a trim Job a pass
// left pending and the controller then failed says why it is read late: the
// Job's last log line, or that its logs hold no line, and, when the Job passed
// its activeDeadlineSeconds, the deadline it carried. A failed status read, a
// status that disagrees and any other reason name no deadline. Every case still
// records one failed run, clears the mark, parks the claim and deletes nothing.
func TestCacheTrimLateFailureNamesTheLogAndTheDeadline(t *testing.T) {
	t.Parallel()
	const (
		head = `{"items":[{"kind":"Job","metadata":{"name":"` + cacheTrimJob + `","namespace":"` + cacheTrimNamespace + `",` +
			`"labels":{"app.kubernetes.io/name":"polecat-cache-trim","app.kubernetes.io/managed-by":"gt"}},"status":` +
			`{"conditions":[{"type":"Failed","status":"True"}]}}]}`
		line    = "trim-list write refused: no space left\n"
		colon   = "the trim Job " + cacheTrimJob + " failed: trim-list write refused: no space left after a pass left it pending"
		noLine  = "the trim Job " + cacheTrimJob + " failed; its logs hold no line after a pass left it pending"
		expired = colon + ": the Job failed: it passed its activeDeadlineSeconds of 10m0s"
	)
	notFailed := cliReply{stdout: cacheTrimDeadlineJobJSON(0, 0, "")}
	replies := func(logLine string, status cliReply) map[string]cliReply {
		return map[string]cliReply{cacheTrimExistingVerb: {stdout: head},
			cacheTrimFailWaitTrimLogVerb: {stdout: logLine}, cacheTrimFailWaitPlanLogVerb: {stdout: logLine},
			cacheTrimJobStateVerb: status}
	}
	for _, tc := range []struct {
		name           string
		replies        map[string]cliReply
		want           string
		appendDeadline bool
	}{
		{"the Job's last log line", replies(line, notFailed), colon, false},
		{"a log that holds no line", replies("", notFailed), noLine, false},
		{"a Job that passed its deadline", replies(line, cliReply{stdout: cacheTrimDeadlineJobJSON(600, 1, "DeadlineExceeded")}), expired, true},
		{"a status that disagrees", replies(line, cliReply{stdout: `{"status":{"conditions":[{"type":"Complete","status":"True"}]}}`}), colon, false},
		{"another failure reason", replies(line, cliReply{stdout: cacheTrimDeadlineJobJSON(600, 1, "BackoffLimitExceeded")}), colon, false},
		{"a status read that fails", replies(line, cliReply{stderr: "Error from server: forbidden", code: 1}), colon, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCacheTrimFixture(t, "", tc.replies)
			f.d.cacheTrimSetPending(cacheTrimNamespace, cacheTrimClaimName, true)
			if viaJob(t, f, true, map[string]string{}) {
				t.Fatalf("%s: a late failed Job = true, want false; log: %s", tc.name, f.log.String())
			}
			if got := f.log.String(); !strings.Contains(got, tc.want) {
				t.Errorf("%s: the log lacks %q; log: %s", tc.name, tc.want, got)
			}
			if !tc.appendDeadline && strings.Contains(f.log.String(), "the Job failed") {
				t.Errorf("%s: the message appends the deadline line the status did not report; log: %s", tc.name, f.log.String())
			}
			if runs := f.jobRuns(t); len(runs) != 1 || runs[0].Outcome != cacheTrimRunFailed {
				t.Errorf("%s: the ledger holds %+v, want one failed run", tc.name, runs)
			}
			if !f.d.cacheTrimParked(cacheTrimNamespace, cacheTrimClaimName) {
				t.Errorf("%s: the claim is not parked", tc.name)
			}
			if f.d.cacheTrimIsPending(cacheTrimNamespace, cacheTrimClaimName) {
				t.Errorf("%s: the failed late read left the mark set", tc.name)
			}
			if applied := f.applied(t); len(applied) != 0 {
				t.Errorf("%s: the failure applied %v; want nothing before the Job is deleted", tc.name, applied)
			}
		})
	}
}

// TestCacheTrimSwitchRaisesWhenTheDiskStaysFull pins the replacement for the
// over-the-cap alert the claim Job route cannot raise (it measures nothing): after
// a finished trim, a sandbox disk at or over the early trim percent raises one
// low item for the claim; one under it raises none; an unreadable disk raises
// none and says so once an hour; a dry run reads no disk.
func TestCacheTrimSwitchRaisesWhenTheDiskStaysFull(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		apply     bool
		reading   []disks.Reading
		wantItem  bool
		wantReads int
		wantLog   string
	}{
		{"at the percent", true, []disks.Reading{{Name: diskMaintDiskColima, UsedPct: 75}}, true, 1, ""},
		{"under the percent", true, []disks.Reading{{Name: diskMaintDiskColima, UsedPct: 74}}, false, 1, ""},
		{"an unreadable disk", true, []disks.Reading{{Name: diskMaintDiskColima, Err: errors.New("df failed")}}, false, 1, "the sandbox disk could not be read after the trim"},
		{"a dry run", false, []disks.Reading{{Name: diskMaintDiskColima, UsedPct: 99}}, false, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCacheTrimFixture(t, "", nil)
			reads := 0
			f.d.diskMaint.readDisks = func(context.Context) []disks.Reading { reads++; return tc.reading }
			if !viaJob(t, f, tc.apply, map[string]string{}) {
				t.Fatalf("%s: the pass = false, want true; log: %s", tc.name, f.log.String())
			}
			if reads != tc.wantReads {
				t.Errorf("%s: the disk was read %d times, want %d", tc.name, reads, tc.wantReads)
			}
			var raised int
			for _, it := range f.noOpItems(t) {
				if it.Key == cacheTrimNoOpKey(cacheTrimNamespace, cacheTrimClaimName) {
					raised++
					if it.Severity != attention.SeverityLow || !strings.Contains(it.Summary, "75%") {
						t.Errorf("%s: the item is %+v, want a low item naming the 75%% early percent", tc.name, it)
					}
				}
			}
			if (raised == 1) != tc.wantItem || raised > 1 {
				t.Errorf("%s: %d item(s) for the claim, want an item = %v", tc.name, raised, tc.wantItem)
			}
			if tc.wantLog != "" && !strings.Contains(f.log.String(), tc.wantLog) {
				t.Errorf("%s: the log lacks %q: %s", tc.name, tc.wantLog, f.log.String())
			}
		})
	}
}

// TestCacheTrimSwitchDiskItem pins the claim's no-op item by the disk a finished
// trim reads, not by the start of a pass: a finished trim on a full disk raises
// it and the next pass, whose Job is still running, leaves it raised; a finished
// trim under the percent clears it; an unreadable disk leaves it as it was; and
// a trim that completed after its wait decides it in that pass.
func TestCacheTrimSwitchDiskItem(t *testing.T) {
	t.Parallel()
	key := cacheTrimNoOpKey(cacheTrimNamespace, cacheTrimClaimName)
	claimItems := func(t *testing.T, f *cacheTrimFixture) int {
		t.Helper()
		var n int
		for _, it := range f.noOpItems(t) {
			if it.Key == key {
				n++
			}
		}
		return n
	}
	raise := func(f *cacheTrimFixture) {
		f.d.cacheTrimNoOp.raise(attention.Item{Key: key})
	}
	reading := func(pct float64) []disks.Reading {
		return []disks.Reading{{Name: diskMaintDiskColima, UsedPct: pct}}
	}
	// pending answers the claim Job's wait as one that ran out with the Job still
	// active, the state a pass that leaves the item undecided carries.
	pending := func(f *cacheTrimFixture) {
		f.answerFrom(cacheTrimClaimJobWaitVerb, cliReply{stderr: "error: timed out waiting for the condition\n", code: 1})
		f.answerFrom(cacheTrimJobStateVerb, cliReply{stdout: `{"status":{"active":1}}`})
	}

	t.Run("a full disk keeps its item through a pass whose Job is pending", func(t *testing.T) {
		t.Parallel()
		f := newCacheTrimFixture(t, "", nil)
		reads := 0
		f.d.diskMaint.readDisks = func(context.Context) []disks.Reading { reads++; return reading(99) }
		if !viaJob(t, f, true, map[string]string{}) {
			t.Fatalf("a finished trim on a full disk = false, want true; log: %s", f.log.String())
		}
		if got := claimItems(t, f); got != 1 {
			t.Fatalf("a finished trim on a disk at 99%% left %d item(s), want the one it raises", got)
		}
		pending(f)
		if !viaJob(t, f, true, map[string]string{}) {
			t.Fatalf("a pass whose Job is pending = false, want true (a verdict); log: %s", f.log.String())
		}
		if got := claimItems(t, f); got != 1 {
			t.Errorf("a pass whose Job is pending on the still-full disk left %d item(s), want the item the finished trim raised", got)
		}
		if reads != 1 {
			t.Errorf("the disk was read %d times, want the one read of the finished trim: a pending pass decides nothing", reads)
		}
	})

	t.Run("a finished trim under the percent clears the item", func(t *testing.T) {
		t.Parallel()
		f := newCacheTrimFixture(t, "", nil)
		f.d.diskMaint.readDisks = func(context.Context) []disks.Reading { return reading(50) }
		raise(f)
		if !viaJob(t, f, true, map[string]string{}) {
			t.Fatalf("a finished trim under the percent = false, want true; log: %s", f.log.String())
		}
		if got := claimItems(t, f); got != 0 {
			t.Errorf("a finished trim on a disk at 50%% left %d item(s), want none", got)
		}
	})

	for _, tc := range []struct {
		name   string
		raised bool
	}{
		{"an unreadable disk leaves the item raised", true},
		{"an unreadable disk raises nothing", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCacheTrimFixture(t, "", nil)
			f.d.diskMaint.readDisks = func(context.Context) []disks.Reading {
				return []disks.Reading{{Name: diskMaintDiskColima, Err: errors.New("df failed")}}
			}
			if tc.raised {
				raise(f)
			}
			if !viaJob(t, f, true, map[string]string{}) {
				t.Fatalf("%s: a finished trim = false, want true; log: %s", tc.name, f.log.String())
			}
			want := 0
			if tc.raised {
				want = 1
			}
			if got := claimItems(t, f); got != want {
				t.Errorf("%s: %d item(s) after the trim, want %d: an unreadable disk is neither full nor empty", tc.name, got, want)
			}
			if logged := f.log.String(); !strings.Contains(logged, "the attention item is left as it was") {
				t.Errorf("%s: the unreadable disk is not logged: %s", tc.name, logged)
			}
		})
	}

	t.Run("a late-completed trim under the percent clears a stale item", func(t *testing.T) {
		t.Parallel()
		f := newCacheTrimFixture(t, "", map[string]cliReply{
			cacheTrimExistingVerb:    {stdout: cacheTrimCompletedJSON},
			cacheTrimClaimJobLogVerb: {stdout: "removed 3 absent 1 kept 2\n"},
		})
		f.d.cacheTrimSetPending(cacheTrimNamespace, cacheTrimClaimName, true)
		// The new Job stays pending, so only the late trim's own decision can
		// clear the item in this pass.
		pending(f)
		f.d.diskMaint.readDisks = func(context.Context) []disks.Reading { return reading(50) }
		raise(f)
		if !viaJob(t, f, true, map[string]string{}) {
			t.Fatalf("a pass beside a late-completed trim = false, want true; log: %s", f.log.String())
		}
		if got := claimItems(t, f); got != 0 {
			t.Errorf("a trim that completed after its wait on a disk at 50%% left %d item(s), want the stale item cleared in that pass", got)
		}
	})
}

// TestCacheTrimDiskItemReadsAfterThePassBudgetEnds pins that a finished trim's
// disk read has its own budget: the item follows the disk after the pass ends.
func TestCacheTrimDiskItemReadsAfterThePassBudgetEnds(t *testing.T) {
	t.Parallel()
	key := cacheTrimNoOpKey(cacheTrimNamespace, cacheTrimClaimName)
	for _, tc := range []struct {
		name string
		used float64
		want int
	}{
		{"under the percent clears a raised item", 40, 0},
		{"at the percent raises the item", 80, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCacheTrimFixture(t, "", nil)
			// A real read handed a context that ended reports no reading.
			f.d.diskMaint.readDisks = func(ctx context.Context) []disks.Reading {
				if err := ctx.Err(); err != nil {
					return []disks.Reading{{Name: diskMaintDiskColima, Err: err}}
				}
				return []disks.Reading{{Name: diskMaintDiskColima, UsedPct: tc.used}}
			}
			if tc.want == 0 {
				f.d.cacheTrimNoOp.raise(attention.Item{Key: key})
			}
			pass, endPass := context.WithCancel(context.Background())
			endPass()
			if !f.d.cacheTrimClaimViaJob(pass, "/kubeconfig", cacheTrimClaim{ClaimName: cacheTrimClaimName},
				"gastown-polecat:dev", cacheTrimNamespace, 1<<30, true, map[string]string{}) {
				t.Fatalf("%s: the pass = false, want true; log: %s", tc.name, f.log.String())
			}
			var got int
			for _, it := range f.noOpItems(t) {
				if it.Key == key {
					got++
				}
			}
			if got != tc.want {
				t.Errorf("%s: %d item(s) after the trim, want %d", tc.name, got, tc.want)
			}
		})
	}
}

// TestCacheTrimLateResultDiskItemReadsAfterThePassBudgetEnds pins that the late
// result's disk read has its own budget too: a trim that completed after its
// wait still decides the item once the pass context has ended.
func TestCacheTrimLateResultDiskItemReadsAfterThePassBudgetEnds(t *testing.T) {
	t.Parallel()
	key := cacheTrimNoOpKey(cacheTrimNamespace, cacheTrimClaimName)
	f := newCacheTrimFixture(t, "", map[string]cliReply{
		cacheTrimExistingVerb:    {stdout: cacheTrimCompletedJSON},
		cacheTrimClaimJobLogVerb: {stdout: "removed 3 absent 1 kept 2\n"},
		// The new Job stays pending, so only the late trim's own read decides the
		// item in this pass.
		cacheTrimClaimJobWaitVerb: {stderr: "error: timed out waiting for the condition\n", code: 1},
		cacheTrimJobStateVerb:     {stdout: `{"status":{"active":1}}`},
	})
	// A real read handed a context that ended reports no reading.
	f.d.diskMaint.readDisks = func(ctx context.Context) []disks.Reading {
		if err := ctx.Err(); err != nil {
			return []disks.Reading{{Name: diskMaintDiskColima, Err: err}}
		}
		return []disks.Reading{{Name: diskMaintDiskColima, UsedPct: 50}}
	}
	f.d.cacheTrimSetPending(cacheTrimNamespace, cacheTrimClaimName, true)
	f.d.cacheTrimNoOp.raise(attention.Item{Key: key})
	pass, endPass := context.WithCancel(context.Background())
	endPass()
	if !f.d.cacheTrimClaimViaJob(pass, "/kubeconfig", cacheTrimClaim{ClaimName: cacheTrimClaimName},
		"gastown-polecat:dev", cacheTrimNamespace, 1<<30, true, map[string]string{}) {
		t.Fatalf("a pass beside a late-completed trim = false, want true; log: %s", f.log.String())
	}
	var got int
	for _, it := range f.noOpItems(t) {
		if it.Key == key {
			got++
		}
	}
	if got != 0 {
		t.Errorf("a late trim on a disk at 50%% left %d item(s), want the stale item cleared by the late result's own read", got)
	}
}

// TestCacheTrimSwitchPendingMark pins the pending mark the claim route keeps: a
// Job still running when its wait ends sets the claim's mark (and parks nothing),
// and a dry run neither sets a mark nor clears one the claim already carries.
func TestCacheTrimSwitchPendingMark(t *testing.T) {
	t.Parallel()
	// pendingOverrides answers the claim Job's wait as one that ran out with the
	// Job still active, the state a pass leaves pending.
	pendingOverrides := func() map[string]cliReply {
		return map[string]cliReply{
			cacheTrimClaimJobWaitVerb: {stderr: "error: timed out waiting for the condition\n", code: 1},
			cacheTrimJobStateVerb:     {stdout: `{"status":{"active":1}}`},
		}
	}
	t.Run("a pending pass leaves the mark set", func(t *testing.T) {
		t.Parallel()
		f := newCacheTrimFixture(t, "", pendingOverrides())
		if !viaJob(t, f, true, map[string]string{}) {
			t.Fatalf("a pending Job = false, want true (a verdict); log: %s", f.log.String())
		}
		if !f.d.cacheTrimIsPending(cacheTrimNamespace, cacheTrimClaimName) {
			t.Errorf("a pending Job left no mark")
		}
		if f.d.cacheTrimParked(cacheTrimNamespace, cacheTrimClaimName) {
			t.Errorf("a pending Job parked its claim")
		}
	})
	t.Run("a dry run sets no mark", func(t *testing.T) {
		t.Parallel()
		f := newCacheTrimFixture(t, "", pendingOverrides())
		viaJob(t, f, false, map[string]string{})
		if f.d.cacheTrimIsPending(cacheTrimNamespace, cacheTrimClaimName) {
			t.Errorf("a dry run set a mark")
		}
	})
	t.Run("a dry run leaves a mark the claim already carries", func(t *testing.T) {
		t.Parallel()
		f := newCacheTrimFixture(t, "", pendingOverrides())
		viaJob(t, f, true, map[string]string{})
		viaJob(t, f, false, map[string]string{})
		if !f.d.cacheTrimIsPending(cacheTrimNamespace, cacheTrimClaimName) {
			t.Errorf("a dry run cleared a pending mark")
		}
	})
}

// TestCacheTrimSwitchPendingMarkClears pins that the mark a pending pass left
// clears when the claim's run ends: a finished apply, a failed apply and an
// unreadable pod list each clear it, and a dry run clears nothing.
func TestCacheTrimSwitchPendingMarkClears(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		apply     bool
		overrides map[string]cliReply
		wantMark  bool
	}{
		{"a finished pass clears the mark", true, nil, false},
		{"a failed apply clears the mark", true, map[string]cliReply{cacheTrimApplyVerb: {stderr: "invalid manifest", code: 1}}, false},
		{"an unreadable pod list clears the mark", true, map[string]cliReply{cacheTrimPodsVerb: {stderr: "error: connection refused", code: 1}}, false},
		{"a dry run keeps the mark", false, nil, true},
		{"a dry run with an unreadable pod list keeps the mark", false, map[string]cliReply{cacheTrimPodsVerb: {stderr: "error: connection refused", code: 1}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCacheTrimFixture(t, "", tc.overrides)
			f.d.cacheTrimSetPending(cacheTrimNamespace, cacheTrimClaimName, true)
			viaJob(t, f, tc.apply, map[string]string{})
			if got := f.d.cacheTrimIsPending(cacheTrimNamespace, cacheTrimClaimName); got != tc.wantMark {
				t.Errorf("the mark after the pass = %v, want %v; log: %s", got, tc.wantMark, f.log.String())
			}
		})
	}
	t.Run("a dry run whose manifest is refused keeps the mark", func(t *testing.T) {
		t.Parallel()
		f := newCacheTrimFixture(t, "", nil)
		f.d.cacheTrimSetPending(cacheTrimNamespace, cacheTrimClaimName, true)
		// A dry run has no wait, so the direct call cannot hang; a negative cap is the
		// input the manifest builder refuses.
		if f.d.cacheTrimClaimViaJob(context.Background(), "/kubeconfig", cacheTrimClaim{ClaimName: cacheTrimClaimName},
			"gastown-polecat:dev", cacheTrimNamespace, -1, false, map[string]string{}) {
			t.Errorf("a refused manifest = true, want false (a failure)")
		}
		if !f.d.cacheTrimIsPending(cacheTrimNamespace, cacheTrimClaimName) {
			t.Errorf("a dry run's failure cleared the mark")
		}
	})
}

// TestCacheTrimLateResultOnlyForAPendingClaim pins that the late read runs only
// for a claim a pass left pending. A finished run leaves its Job in the cluster
// until the next apply deletes it, so a claim with no mark must not record that
// Job a second time; a claim with the mark records the Job's run, then the pass's
// own, and the mark is spent. The late read runs before cacheTrimClaimJobRun, so
// it sees the mark before any clear ends it: a result is never lost to the order.
func TestCacheTrimLateResultOnlyForAPendingClaim(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		mark     bool
		wantRuns int
	}{
		{"no mark records only the pass's own run", false, 1},
		{"the mark records the earlier Job's run and then the pass's own", true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCacheTrimFixture(t, "", map[string]cliReply{
				cacheTrimExistingVerb:    {stdout: cacheTrimCompletedJSON},
				cacheTrimClaimJobLogVerb: {stdout: "removed 3 absent 1 kept 2\n"},
			})
			f.d.cacheTrimSetPending(cacheTrimNamespace, cacheTrimClaimName, tc.mark)
			if !viaJob(t, f, true, map[string]string{}) {
				t.Fatalf("a pass beside a finished Job = false, want true; log: %s", f.log.String())
			}
			if runs := f.jobRuns(t); len(runs) != tc.wantRuns {
				t.Errorf("the ledger holds %d runs, want %d: %+v", len(runs), tc.wantRuns, runs)
			}
			if f.d.cacheTrimIsPending(cacheTrimNamespace, cacheTrimClaimName) {
				t.Errorf("the mark is still set after the pass")
			}
		})
	}
}

// TestCacheTrimSwitchParksAWedgedJob pins that a Job a pass left pending and that
// the Job controller then marked Failed (its backoff limit is exhausted) parks its
// claim instead of being deleted as stale and applied again. The rule reads the
// Job's conditions, never its failed-pod count: a Job retried and then Completed
// carries failed pods and is read, and a Job between two retries has failed pods,
// no active pod and no verdict, so neither parks.
func TestCacheTrimSwitchParksAWedgedJob(t *testing.T) {
	t.Parallel()
	const head = `{"items":[{"kind":"Job","metadata":{"name":"` + cacheTrimJob + `","namespace":"` + cacheTrimNamespace + `",` +
		`"labels":{"app.kubernetes.io/name":"polecat-cache-trim","app.kubernetes.io/managed-by":"gt"}},"status":`
	const (
		failedCond   = `{"conditions":[{"type":"Failed","status":"True"}]}`
		retriedThenC = `{"failed":1,"conditions":[{"type":"Complete","status":"True"}]}`
	)
	for _, tc := range []struct {
		name      string
		mark      bool
		status    string
		wantPark  bool
		wantApply bool
	}{
		{"a marked claim's Job with the Failed condition parks it", true, failedCond, true, false},
		{"an unmarked claim's Job with the Failed condition is still replaced", false, failedCond, false, true},
		{"a marked claim's Job that failed a pod and then Completed is read, not parked", true, retriedThenC, false, true},
		{"a marked claim's Job between two retries is not parked", true, `{"failed":1}`, false, true},
		{"a marked claim's Job whose Failed condition is not True is not parked", true, `{"conditions":[{"type":"Failed","status":"False"}]}`, false, true},
		{"a marked claim's Job with failed pods that still runs is left to finish", true, `{"active":1,"failed":1}`, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCacheTrimFixture(t, "", map[string]cliReply{
				cacheTrimExistingVerb:    {stdout: head + tc.status + `}]}`},
				cacheTrimClaimJobLogVerb: {stdout: "removed 3 absent 1 kept 2\n"},
			})
			f.d.cacheTrimSetPending(cacheTrimNamespace, cacheTrimClaimName, tc.mark)
			viaJob(t, f, true, map[string]string{})
			if got := f.d.cacheTrimParked(cacheTrimNamespace, cacheTrimClaimName); got != tc.wantPark {
				t.Errorf("parked = %v, want %v; log: %s", got, tc.wantPark, f.log.String())
			}
			if _, applied := f.indexOf(cacheTrimApplyVerb); applied != tc.wantApply {
				t.Errorf("the Job was applied again = %v, want %v; calls: %v", applied, tc.wantApply, f.verbs())
			}
			runs := f.jobRuns(t)
			if tc.wantPark && (len(runs) != 1 || runs[0].Outcome != cacheTrimRunFailed) {
				t.Errorf("the ledger holds %+v, want one run with outcome %q", runs, cacheTrimRunFailed)
			}
			if !tc.wantPark && slices.ContainsFunc(runs, func(r jobledger.Run) bool { return r.Outcome == cacheTrimRunFailed }) {
				t.Errorf("a failed run was recorded for a Job that did not fail: %+v", runs)
			}
		})
	}
}

// TestCacheTrimPendingMarkIsWritten pins that each change to the pending mark is
// persisted to <town>/.runtime/cache-trim-pending.json as the sorted keys still
// pending (gt-d4cxyx), and that a failed write is logged and the mark still
// changes.
func TestCacheTrimPendingMarkIsWritten(t *testing.T) {
	t.Parallel()
	t.Run("the file holds the sorted keys still pending", func(t *testing.T) {
		t.Parallel()
		f := newCacheTrimFixture(t, "", nil)
		// Marked out of order, and one cleared again, so order pins the sorted set.
		f.d.cacheTrimSetPending("zeta", "claim-z", true)
		f.d.cacheTrimSetPending("alpha", "claim-a", true)
		f.d.cacheTrimSetPending("mid", "claim-m", true)
		f.d.cacheTrimSetPending("mid", "claim-m", false)
		path := filepath.Join(f.d.config.TownRoot, ".runtime", "cache-trim-pending.json")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("the pending mark file was not written: %v; log: %s", err, f.log.String())
		}
		var got []string
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatalf("the pending mark file %q is not a list of keys: %v", data, err)
		}
		want := []string{"alpha/claim-a", "zeta/claim-z"}
		if !slices.Equal(got, want) {
			t.Errorf("the pending mark file holds %q, want the sorted keys still pending %q", got, want)
		}
	})
	t.Run("a write to an unwritable path is logged and the mark changes", func(t *testing.T) {
		t.Parallel()
		f := newCacheTrimFixture(t, "", nil)
		// A regular file where the .runtime directory must be: every write beneath
		// it fails with ENOTDIR for whoever runs the test, owner or root.
		if err := os.WriteFile(filepath.Join(f.d.config.TownRoot, ".runtime"), []byte("not a directory"), 0o644); err != nil {
			t.Fatalf("planting the unwritable path: %v", err)
		}

		f.d.cacheTrimSetPending(cacheTrimNamespace, cacheTrimClaimName, true)

		if !f.d.cacheTrimIsPending(cacheTrimNamespace, cacheTrimClaimName) {
			t.Errorf("the mark was not set because its file could not be written")
		}
		if got := f.log.String(); !strings.Contains(got, "cache-trim-pending.json") {
			t.Errorf("the failed write is not logged; log: %q", got)
		}
	})
}

// TestReadCacheTrimPending pins that the file the write produces reads back as
// the same set, that a missing file is the empty set with no error, and that an
// unreadable or corrupt file is the empty set and the error (gt-8cchus).
func TestReadCacheTrimPending(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		write   func(f *cacheTrimFixture)
		content string
		dir     bool
		want    map[string]bool
		wantErr bool
	}{
		{name: "a file the write produced reads back as the same set",
			write: func(f *cacheTrimFixture) {
				f.d.cacheTrimSetPending("zeta", "claim-z", true)
				f.d.cacheTrimSetPending("alpha", "claim-a", true)
			},
			want: map[string]bool{"alpha/claim-a": true, "zeta/claim-z": true}},
		{name: "a missing file is an empty set with no error", want: map[string]bool{}},
		{name: "a corrupt file returns an empty set and an error", content: "{not a list", want: map[string]bool{}, wantErr: true},
		{name: "an unreadable file returns an empty set and an error", dir: true, want: map[string]bool{}, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCacheTrimFixture(t, "", nil)
			if tc.write != nil {
				tc.write(f)
			}
			path := cacheTrimPendingPath(f.d.config.TownRoot)
			if tc.content != "" {
				mustMkdirAll(t, filepath.Dir(path))
				writeFile(t, path, tc.content)
			} else if tc.dir {
				// A directory at the file's path fails every read, owner or root.
				mustMkdirAll(t, path)
			}
			got, err := readCacheTrimPending(f.d.config.TownRoot)
			if tc.wantErr != (err != nil) {
				t.Fatalf("read = %v, %v; wantErr %v", got, err, tc.wantErr)
			}
			if got == nil || !maps.Equal(got, tc.want) {
				t.Errorf("the pending mark reads as %#v, want %#v", got, tc.want)
			}
		})
	}
}

// TestCacheTrimIsPendingLoadsOnce pins that a fresh daemon answers from the
// marks the town's file holds: the claim whose key it holds reads as pending and
// another does not, and the file is read once per daemon, so a key the file gains
// later is not seen (gt-wcz9tm).
func TestCacheTrimIsPendingLoadsOnce(t *testing.T) {
	t.Parallel()
	f := newCacheTrimFixture(t, "", nil)
	f.d.cacheTrimSetPending("alpha", "claim-a", true)
	// The marks on the town's disk and a daemon that has read nothing yet: what a
	// restart leaves behind.
	fresh := &Daemon{config: &Config{TownRoot: f.d.config.TownRoot}, logger: log.New(f.log, "", 0)}

	if !fresh.cacheTrimIsPending("alpha", "claim-a") {
		t.Errorf("the claim whose key the file holds = false, want true")
	}
	if fresh.cacheTrimIsPending("beta", "claim-b") {
		t.Errorf("a claim the file does not hold = true, want false")
	}

	writeFile(t, cacheTrimPendingPath(f.d.config.TownRoot), `["gamma/claim-g"]`)
	if fresh.cacheTrimIsPending("gamma", "claim-g") {
		t.Errorf("a key the file gained after the first read = true, want the daemon's one load kept")
	}
}

// TestCacheTrimSetPendingKeepsTheDiskMarks pins that a fresh daemon's first
// change to the pending mark loads the file's marks first, so a set and a clear
// before the first read keep the other claims' marks (gt-wcz9tm).
func TestCacheTrimSetPendingKeepsTheDiskMarks(t *testing.T) {
	t.Parallel()
	f := newCacheTrimFixture(t, "", nil)
	f.d.cacheTrimSetPending("alpha", "claim-a", true)
	fresh := func() *Daemon {
		return &Daemon{config: &Config{TownRoot: f.d.config.TownRoot}, logger: log.New(f.log, "", 0)}
	}

	fresh().cacheTrimSetPending("beta", "claim-b", true) // the set precedes any read
	if got, err := readCacheTrimPending(f.d.config.TownRoot); err != nil {
		t.Fatalf("reading the pending marks back: %v", err)
	} else if want := map[string]bool{"alpha/claim-a": true, "beta/claim-b": true}; !maps.Equal(got, want) {
		t.Errorf("after a set the file holds %v, want %v", got, want)
	}

	fresh().cacheTrimSetPending("beta", "claim-b", false) // the clear precedes any read
	if got, err := readCacheTrimPending(f.d.config.TownRoot); err != nil {
		t.Fatalf("reading the pending marks back: %v", err)
	} else if want := map[string]bool{"alpha/claim-a": true}; !maps.Equal(got, want) {
		t.Errorf("after a clear the file holds %v, want %v", got, want)
	}
}

// newCacheTrimRestartPair builds two daemons over one temp town: the fixture's
// daemon, and a second built as a restart of it — the same town and the
// fixture's log, with none of the first's in-memory state — so a row can show
// what a mark written to the town's disk keeps across a restart (gt-hgwad7).
func newCacheTrimRestartPair(t *testing.T) (before, after *Daemon) {
	t.Helper()
	f := newCacheTrimFixture(t, "", nil)
	restarted := &Daemon{
		config: &Config{TownRoot: f.d.config.TownRoot},
		logger: log.New(f.log, "", 0),
	}
	return f.d, restarted
}

// TestCacheTrimRestartPairPending pins the row the restart pair exists for: a
// claim the first daemon marked pending reads pending on a second daemon over
// the same town, so the mark survives a restart in the town's file rather than
// only in the first daemon's memory (gt-hgwad7).
func TestCacheTrimRestartPairPending(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		mark      func(d *Daemon)
		namespace string
		claim     string
		want      bool
	}{
		{
			name:      "a claim the first daemon marked pending reads pending on the restart",
			mark:      func(d *Daemon) { d.cacheTrimSetPending("alpha", "claim-a", true) },
			namespace: "alpha",
			claim:     "claim-a",
			want:      true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			before, after := newCacheTrimRestartPair(t)
			tc.mark(before)
			if got := after.cacheTrimIsPending(tc.namespace, tc.claim); got != tc.want {
				t.Errorf("the restarted daemon reports %s/%s pending = %v, want %v", tc.namespace, tc.claim, got, tc.want)
			}
		})
	}
}

// TestCacheTrimPendingMarkSurvivesARestart pins the late read the restart pair
// exists for: a claim the first daemon marked pending, whose Job completed after
// that daemon's wait, is read late by the second daemon over the same town —
// one run in the ledger, the completed Job's — because the mark is loaded from
// the town's file rather than held in the first daemon's memory (gt-agnw5h).
func TestCacheTrimPendingMarkSurvivesARestart(t *testing.T) {
	t.Parallel()
	before, after := newCacheTrimRestartPair(t)
	// The mark a pass leaves when its Job is still running at the wait; the row
	// gt-hgwad7 added proves it survives the town's file.
	before.cacheTrimSetPending(cacheTrimNamespace, cacheTrimClaimName, true)
	// The restarted daemon keeps the fixture's seams and settings, never its
	// state: its pending marks, parks and attention items are its own, as a new
	// process's are, and its logger is a buffer this test reads.
	var logs bytes.Buffer
	after.logger = log.New(&logs, "", 0)
	after.patrolConfig = before.patrolConfig
	after.notifier = before.notifier
	after.diskMaint = before.diskMaint
	// The cluster after the restart: the earlier Job has completed, and the Job
	// this pass applies is still running at its wait, so the late read is the
	// pass's only recorded run.
	after.execCmd = newFakeCLIFor(func(c cliCall) cliReply {
		switch verb := cacheTrimVerb(c.args); {
		case verb == cacheTrimExistingVerb:
			return cliReply{stdout: cacheTrimCompletedJSON}
		case verb == cacheTrimClaimJobLogVerb:
			return cliReply{stdout: "removed 3 absent 1 kept 2\n"}
		case verb == cacheTrimJobStateVerb:
			return cliReply{stdout: `{"status":{"active":1}}`}
		case strings.HasPrefix(verb, "wait --for=condition="):
			return cliReply{stderr: "error: timed out waiting for the condition\n", code: 1}
		case strings.HasPrefix(verb, "get pods "):
			return cliReply{stdout: cacheTrimPodsJSON}
		}
		return cliReply{}
	}).run

	if !after.cacheTrimClaimViaJob(context.Background(), "/kubeconfig", cacheTrimClaim{ClaimName: cacheTrimClaimName},
		"gastown-polecat:dev", cacheTrimNamespace, 1<<30, true, map[string]string{}) {
		t.Fatalf("the restarted daemon's pass = false, want true (a pending Job is a verdict); log: %s", logs.String())
	}
	want := "the earlier trim Job " + cacheTrimJob + " completed after its wait; recorded: removed 3 absent 1 kept 2"
	if !strings.Contains(logs.String(), want) {
		t.Errorf("the restarted daemon did not read the earlier Job late; log: %s", logs.String())
	}
	ledger, err := jobledger.NewLedger(before.config.TownRoot)
	if err != nil {
		t.Fatalf("jobledger.NewLedger: %v", err)
	}
	runs, err := ledger.Tail(cacheTrimLedgerJob, 10)
	if err != nil {
		t.Fatalf("ledger.Tail(%q): %v", cacheTrimLedgerJob, err)
	}
	if len(runs) != 1 || runs[0].Outcome != cacheTrimRunOK {
		t.Fatalf("the ledger holds %+v, want one run with outcome %q: the completed Job's", runs, cacheTrimRunOK)
	}
	if got := runs[0].Stats[cacheTrimStatTrimmedFiles]; got != 3 {
		t.Errorf("the late run's %s = %d, want 3", cacheTrimStatTrimmedFiles, got)
	}
}

// TestCacheTrimShutdownDuringTheJobRun pins that a claim Job run failed while the
// daemon shuts down records, parks and raises nothing, logs one line leaving the
// trim to the restarted daemon and marks an apply pass pending; live, it parks.
func TestCacheTrimShutdownDuringTheJobRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		apply    bool
		capBytes int64
		shutdown bool
		wantOK   bool
		wantRuns int
		wantPark bool
		wantMark bool
	}{
		{"an apply pass leaves the trim to the restarted daemon", true, 1 << 30, true, true, 0, false, true},
		{"a dry run marks nothing", false, -1, true, true, 0, false, false},
		{"the same failure with the daemon live still parks", true, 1 << 30, false, false, 1, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCacheTrimFixture(t, "", map[string]cliReply{cacheTrimApplyVerb: {stderr: "invalid manifest", code: 1}})
			if tc.shutdown {
				// The fake cluster still answers, so the failure lands as the daemon leaves.
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				f.d.ctx = ctx
			}
			// A negative cap is the failure a dry run can meet; the fake answers every call.
			ok := f.d.cacheTrimClaimViaJob(context.Background(), "/kubeconfig", cacheTrimClaim{ClaimName: cacheTrimClaimName},
				"gastown-polecat:dev", cacheTrimNamespace, tc.capBytes, tc.apply, map[string]string{})
			if ok != tc.wantOK {
				t.Fatalf("the pass = %v, want %v; log: %s", ok, tc.wantOK, f.log.String())
			}
			runs, items, parked := f.jobRuns(t), f.noOpItems(t), f.d.cacheTrimParked(cacheTrimNamespace, cacheTrimClaimName)
			if len(runs) != tc.wantRuns || len(items) != tc.wantRuns || parked != tc.wantPark {
				t.Errorf("runs %+v, items %+v, parked %v; want %d of each and parked %v; log: %s",
					runs, items, parked, tc.wantRuns, tc.wantPark, f.log.String())
			}
			if mark := f.d.cacheTrimIsPending(cacheTrimNamespace, cacheTrimClaimName); mark != tc.wantMark {
				t.Errorf("the pending mark = %v, want %v", mark, tc.wantMark)
			}
			want := "the daemon is shutting down; the trim is left for the restarted daemon"
			if n := strings.Count(f.log.String(), want); (n == 1) != tc.shutdown {
				t.Errorf("the shutdown line is logged %d times, want it logged exactly when shutting down (%v); log: %s", n, tc.shutdown, f.log.String())
			}
		})
	}
}

// TestCacheTrimShutdownDuringTheReads pins that a failed pod read and a failed
// late-result read while the daemon shuts down record, park and raise nothing,
// log one line leaving the trim to the restarted daemon, keep the pending mark
// and leave the stale Job and a new Job alone. The late read fails on a result
// line it cannot parse while the Job listing and the apply still answer, so a
// pass that went on after it failed would delete the stale Job and apply one.
func TestCacheTrimShutdownDuringTheReads(t *testing.T) {
	t.Parallel()
	for name, overrides := range map[string]map[string]cliReply{
		"a pod read":         {"get pods -n " + cacheTrimNamespace + " -o json": {stderr: "error: connection refused", code: 1}},
		"a late result read": {cacheTrimExistingVerb: {stdout: cacheTrimCompletedJSON}, cacheTrimClaimJobLogVerb: {stdout: "removed twelve absent 1 kept 3\n"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newCacheTrimFixture(t, "", overrides)
			f.d.cacheTrimSetPending(cacheTrimNamespace, cacheTrimClaimName, true)
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			f.d.ctx = ctx // the fake still answers, so the failure lands as the daemon leaves
			if !viaJob(t, f, true, map[string]string{}) {
				t.Fatalf("the pass = false, want true; log: %s", f.log.String())
			}
			runs, items, parked := f.jobRuns(t), f.noOpItems(t), f.d.cacheTrimParked(cacheTrimNamespace, cacheTrimClaimName)
			if applied, mark := f.applied(t), f.d.cacheTrimIsPending(cacheTrimNamespace, cacheTrimClaimName); len(runs) != 0 || len(items) != 0 || parked || len(applied) != 0 || !mark {
				t.Errorf("runs %+v, items %+v, parked %v, applied %v, mark %v; want none recorded, parked, raised or applied and the mark kept; log: %s",
					runs, items, parked, applied, mark, f.log.String())
			}
			for _, verb := range f.verbs() {
				if strings.HasPrefix(verb, "delete job ") {
					t.Errorf("the pass deleted the stale Job (%q); want it left in place", verb)
				}
			}
			if n := strings.Count(f.log.String(), "the daemon is shutting down; the trim is left for the restarted daemon"); n != 1 {
				t.Errorf("the shutdown line is logged %d times, want one; log: %s", n, f.log.String())
			}
		})
	}
}

// TestCacheTrimIsPendingLoadErrorIsLoggedOnce pins that a fresh daemon whose
// pending-mark file cannot be read answers not-pending and logs it once (gt-wcz9tm).
func TestCacheTrimIsPendingLoadErrorIsLoggedOnce(t *testing.T) {
	t.Parallel()
	f := newCacheTrimFixture(t, "", nil)
	mustMkdirAll(t, cacheTrimPendingPath(f.d.config.TownRoot)) // a directory fails every read
	fresh := &Daemon{config: &Config{TownRoot: f.d.config.TownRoot}, logger: log.New(f.log, "", 0)}

	if fresh.cacheTrimIsPending("alpha", "claim-a") {
		t.Errorf("an unreadable file reported a claim pending")
	}
	fresh.cacheTrimIsPending("beta", "claim-b")
	if got := strings.Count(f.log.String(), "reading the pending marks"); got != 1 {
		t.Errorf("the load failure is logged %d times, want once; log: %s", got, f.log)
	}
}

// cacheTrimDueAt reports whether the tick finds the cache trim due at now.
func cacheTrimDueAt(t *testing.T, f *cacheTrimFixture, now time.Time) bool {
	t.Helper()
	due, errs := f.d.diskMaintenanceDue(now)
	if len(errs) != 0 {
		t.Fatalf("the tick refused: %v", errs)
	}
	return due.cacheTrim
}

// cacheTrimReadAt is when a pending claim Job that began at start may be read:
// the start, the Job's deadline and the margin.
func cacheTrimReadAt(start time.Time) time.Time {
	return start.Add(cachevol.TrimClaimJobDeadlineSeconds*time.Second + cacheTrimReadMargin)
}

// cacheTrimFailedJobJSON is the pending claim's Job, which the controller then
// marked Failed.
const cacheTrimFailedJobJSON = `{"items":[{"kind":"Job","metadata":{"name":"` + cacheTrimJob + `","namespace":"` + cacheTrimNamespace + `",` +
	`"labels":{"app.kubernetes.io/name":"polecat-cache-trim","app.kubernetes.io/managed-by":"gt"}},` +
	`"status":{"conditions":[{"type":"Failed","status":"True"}]}}]}`

// TestCacheTrimReadDue pins that a pending apply run makes the trim due at the
// run's start plus the Job's deadline plus the margin and not a second before,
// that a conclusion recorded inside the interval keeps the read time and an
// interval due sooner still runs, and that a pass which reads the Job to a
// verdict clears the read time.
func TestCacheTrimReadDue(t *testing.T) {
	t.Parallel()
	now := diskMaintNow
	f := newCacheTrimFixture(t, "", map[string]cliReply{
		cacheTrimClaimJobWaitVerb: {stderr: "error: timed out waiting for the condition", code: 1},
		cacheTrimJobStateVerb:     {stdout: `{"status":{"active":1}}`},
	})
	f.d.diskMaint.now = func() time.Time { return now }
	// The last conclusion's interval runs out a minute before the read time.
	f.d.diskMaintSchedule.record(diskMaintCacheTrimName, diskMaintNow.Add(-90*time.Minute))
	if !viaJob(t, f, true, map[string]string{}) {
		t.Fatalf("a pending Job = false, want true; log: %s", f.log.String())
	}
	readAt := cacheTrimReadAt(diskMaintNow)
	if !cacheTrimDueAt(t, f, diskMaintNow.Add(30*time.Minute)) {
		t.Errorf("an interval due sooner did not run")
	}
	// A conclusion inside the interval leaves the read time to make it due.
	f.d.diskMaintSchedule.record(diskMaintCacheTrimName, diskMaintNow)
	if cacheTrimDueAt(t, f, readAt.Add(-time.Second)) {
		t.Errorf("the trim is due a second before the read time")
	}
	if !cacheTrimDueAt(t, f, readAt) {
		t.Errorf("the trim is not due at the read time")
	}
	// A second pending run starts later and must not push the read time out.
	now = diskMaintNow.Add(10 * time.Minute)
	if !viaJob(t, f, true, map[string]string{}) {
		t.Fatalf("a second pending Job = false, want true; log: %s", f.log.String())
	}
	if !cacheTrimDueAt(t, f, readAt) {
		t.Errorf("a later pending run pushed the read time past the first Job's deadline")
	}
	// A pass that reads the Job to a failed verdict clears the read time.
	f.setOverride(cacheTrimExistingVerb, cliReply{stdout: cacheTrimFailedJobJSON})
	if viaJob(t, f, true, map[string]string{}) {
		t.Fatalf("a failed Job = true, want false; log: %s", f.log.String())
	}
	if cacheTrimDueAt(t, f, readAt) {
		t.Errorf("the pass read the Job but did not clear the read time")
	}
}

// TestCacheTrimReadDueKeptWhenAnotherClaimConcludes pins that a conclusion
// clears only the concluding claim's read time: after one claim is left pending
// and another claim on the same trim concludes, the trim is still due at the
// first claim's Job deadline, so a second claim's finished trim cannot spend the
// first claim's read (gt-aeovm2).
func TestCacheTrimReadDueKeptWhenAnotherClaimConcludes(t *testing.T) {
	t.Parallel()
	f := newCacheTrimFixture(t, "", map[string]cliReply{
		cacheTrimClaimJobWaitVerb: {stderr: "error: timed out waiting for the condition", code: 1},
		cacheTrimJobStateVerb:     {stdout: `{"status":{"active":1}}`},
	})
	// The fixture pins the interval at two hours, well past either claim's read
	// time, so only a read time can make the trim due then.
	f.d.diskMaintSchedule.record(diskMaintCacheTrimName, diskMaintNow)
	// Claim A is left pending: its read time is armed.
	if !viaJob(t, f, true, map[string]string{}) {
		t.Fatalf("a pending Job = false, want true; log: %s", f.log.String())
	}
	readAt := cacheTrimReadAt(diskMaintNow)
	// Claim B then runs to a finished verdict. Its own run armed no read time,
	// so the clear it triggers must leave claim A's time alone.
	other := cacheTrimClaim{ClaimName: "gt-other-cache"}
	if !f.d.cacheTrimClaimViaJob(context.Background(), "/kubeconfig", other,
		"gastown-polecat:dev", cacheTrimNamespace, 1<<30, true, map[string]string{}) {
		t.Fatalf("claim B's finished Job = false, want true; log: %s", f.log.String())
	}
	if cacheTrimDueAt(t, f, readAt.Add(-time.Second)) {
		t.Errorf("the trim is due a second before claim A's read time")
	}
	if !cacheTrimDueAt(t, f, readAt) {
		t.Errorf("claim B's conclusion cleared the read time claim A's pending Job armed")
	}
}

// TestCacheTrimReadDueNotRecordedByOtherRuns pins that a dry run, a finished run
// and a failed run record no read time.
func TestCacheTrimReadDueNotRecordedByOtherRuns(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		apply   bool
		replies map[string]cliReply
		want    bool
	}{
		{"a dry run", false, nil, true},
		{"a finished run", true, map[string]cliReply{cacheTrimClaimJobLogVerb: {stdout: "removed 2 absent 0 kept 0\n"}}, true},
		{"a failed run", true, map[string]cliReply{cacheTrimClaimJobLogVerb: {stdout: ""}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCacheTrimFixture(t, "", tc.replies)
			f.d.diskMaintSchedule.record(diskMaintCacheTrimName, diskMaintNow)
			if got := viaJob(t, f, tc.apply, map[string]string{}); got != tc.want {
				t.Fatalf("%s: the pass = %v, want %v; log: %s", tc.name, got, tc.want, f.log.String())
			}
			if cacheTrimDueAt(t, f, cacheTrimReadAt(diskMaintNow)) {
				t.Errorf("%s recorded a read time", tc.name)
			}
		})
	}
}

// TestCacheTrimReadDueSurvivesAPassThatDoesNotRead pins that a pass which returns
// before the read, and a dry-run pass, leave the read time as it was: only a
// pass that reaches the pending Job spends it.
func TestCacheTrimReadDueSurvivesAPassThatDoesNotRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		mode  string
		setup func(*cacheTrimFixture)
	}{
		{"a pass that returns before the read", agentconfig.DiskMaintenanceModeApply, func(f *cacheTrimFixture) {
			f.setOverride(cacheTrimPreflightVerb, cliReply{stderr: "error: no configuration has been provided", code: 2})
		}},
		{"a dry-run pass", agentconfig.DiskMaintenanceModeDryRun, func(*cacheTrimFixture) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCacheTrimFixture(t, "", map[string]cliReply{
				cacheTrimClaimJobWaitVerb: {stderr: "error: timed out waiting for the condition", code: 1},
				cacheTrimJobStateVerb:     {stdout: `{"status":{"active":1}}`},
			})
			if !viaJob(t, f, true, map[string]string{}) {
				t.Fatalf("a pending Job = false, want true; log: %s", f.log.String())
			}
			readAt := cacheTrimReadAt(diskMaintNow)
			f.d.diskMaint.now = func() time.Time { return readAt }
			tc.setup(f)
			f.d.diskMaintenanceTrim(context.Background(), tc.mode)
			if !cacheTrimDueAt(t, f, readAt) {
				t.Errorf("the pass cleared a read time it did not read")
			}
		})
	}
}

// TestCacheTrimReadDueEndsWithTheWindow pins that a read time nothing reads keeps
// the trim due for the window only, and that a later pending run then arms its
// own time rather than keeping the spent one.
func TestCacheTrimReadDueEndsWithTheWindow(t *testing.T) {
	t.Parallel()
	now := diskMaintNow
	f := newCacheTrimFixture(t, "", map[string]cliReply{
		cacheTrimClaimJobWaitVerb: {stderr: "error: timed out waiting for the condition", code: 1},
		cacheTrimJobStateVerb:     {stdout: `{"status":{"active":1}}`},
	})
	f.d.diskMaint.now = func() time.Time { return now }
	f.d.diskMaintSchedule.record(diskMaintCacheTrimName, diskMaintNow)
	if !viaJob(t, f, true, map[string]string{}) {
		t.Fatalf("a pending Job = false, want true; log: %s", f.log.String())
	}
	readAt := cacheTrimReadAt(diskMaintNow)
	if !cacheTrimDueAt(t, f, readAt.Add(cacheTrimReadWindow-time.Second)) {
		t.Errorf("the trim is not due inside the read window")
	}
	if cacheTrimDueAt(t, f, readAt.Add(cacheTrimReadWindow)) {
		t.Errorf("a read time nothing read still makes the trim due past its window")
	}
	now = diskMaintNow.Add(cacheTrimReadWindow)
	if !viaJob(t, f, true, map[string]string{}) {
		t.Fatalf("a later pending Job = false, want true; log: %s", f.log.String())
	}
	if !cacheTrimDueAt(t, f, cacheTrimReadAt(now)) {
		t.Errorf("a later pending run kept the spent read time instead of arming its own")
	}
}

// cacheTrimCompletedJobJSON is the pending claim's Job, which then completed.
var cacheTrimCompletedJobJSON = strings.Replace(cacheTrimFailedJobJSON, `"type":"Failed"`, `"type":"Complete"`, 1)

// TestCacheTrimReadDueSpentByALateRead pins that a pass which reads the earlier
// Job's completed result spends its read time, so the Job that same pass leaves
// pending arms its own deadline.
func TestCacheTrimReadDueSpentByALateRead(t *testing.T) {
	t.Parallel()
	now := diskMaintNow
	f := newCacheTrimFixture(t, "", map[string]cliReply{
		cacheTrimClaimJobWaitVerb: {stderr: "error: timed out waiting for the condition", code: 1},
		cacheTrimJobStateVerb:     {stdout: `{"status":{"active":1}}`},
		cacheTrimClaimJobLogVerb:  {stdout: "removed 2 absent 0 kept 0\n"},
	})
	f.d.diskMaint.now = func() time.Time { return now }
	f.d.diskMaintSchedule.record(diskMaintCacheTrimName, diskMaintNow)
	if !viaJob(t, f, true, map[string]string{}) {
		t.Fatalf("a pending Job = false, want true; log: %s", f.log.String())
	}
	now = diskMaintNow.Add(10 * time.Minute)
	f.setOverride(cacheTrimExistingVerb, cliReply{stdout: cacheTrimCompletedJobJSON})
	if !viaJob(t, f, true, map[string]string{}) {
		t.Fatalf("the late read's pass = false, want true; log: %s", f.log.String())
	}
	if cacheTrimDueAt(t, f, cacheTrimReadAt(diskMaintNow)) {
		t.Errorf("the late read did not spend the earlier Job's read time")
	}
	if !cacheTrimDueAt(t, f, cacheTrimReadAt(now)) {
		t.Errorf("the new pending Job armed no read time of its own")
	}
}
