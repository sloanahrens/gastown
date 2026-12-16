package landworker

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/dispatch"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/shelltier"
)

const (
	greenSHA  = "6666666666666666666666666666666666666666"
	redSHA    = "7777777777777777777777777777777777777777"
	revertSHA = "8888888888888888888888888888888888888888"
)

type revertHarness struct {
	*redMainHarness
	state    *MemoryMainState
	files    *fakeLandings
	reverts  []string
	buildErr error
	// changed is what the culprit's landing is reported to have changed;
	// diffErr makes reading it fail, diffCalls counts the reads.
	changed   []string
	diffErr   error
	diffCalls int
}

// newRevertHarness is a red-main owner that last saw main green at greenSHA,
// with gt-cul's landing recorded at redSHA on top of baseOfCulprit. The
// landing changed a Go file, so a Go package that stayed red is its doing.
func newRevertHarness(t *testing.T, baseOfCulprit string) *revertHarness {
	t.Helper()
	h := &revertHarness{redMainHarness: newRedMainHarness(t), state: &MemoryMainState{}, files: &fakeLandings{},
		changed: []string{"internal/a/a.go"}}
	h.r.State, h.r.Landings = h.state, h.files
	h.r.Revert = func(_ context.Context, rec land.LandingRecord, branch string) (string, error) {
		h.reverts = append(h.reverts, rec.LandedCommit+" on "+branch)
		return revertSHA, h.buildErr
	}
	h.r.Diff = func(_ context.Context, _ land.LandingRecord) ([]string, error) {
		h.diffCalls++
		return h.changed, h.diffErr
	}
	h.r.Green(context.Background(), "make test-slow", PostLand{BeadID: "gt-prev", Commit: greenSHA}, PostLandResult{})
	h.bd.Seed(beads.Issue{ID: "gt-cul", Title: "culprit work", Status: "closed", Type: "task", Assignee: "gastown/polecats/opal"})
	h.files.recs = []land.LandingRecord{{BeadID: "gt-cul", Rig: "gastown", Branch: "polecat/opal/gt-cul", Target: "main", Base: baseOfCulprit, LandedCommit: redSHA}}
	h.rerunExit[pkgA] = 1
	return h
}

func (h *revertHarness) red(ctx context.Context, pl PostLand) {
	h.r.Red(ctx, "make test-slow", pl, PostLandResult{ExitCode: 2, Packages: pkgs(map[string]bool{pkgA: false})})
}

// redShell is a red run the post-land shell tier caused: it names no Go
// package, only the script that failed, so nothing is rerun.
func (h *revertHarness) redShell(ctx context.Context, pl PostLand, script string) {
	h.redShells(ctx, pl, script)
}

// redShells is redShell for a run whose tier sweep named several scripts.
func (h *revertHarness) redShells(ctx context.Context, pl PostLand, scripts ...string) {
	h.r.Red(ctx, "bash scripts/post-land-shell.sh", pl, PostLandResult{ExitCode: 1, ShellFailures: scripts})
}

func (h *revertHarness) revertBeads(t *testing.T) []*beads.Issue {
	t.Helper()
	issues, err := h.bd.List(beads.ListOptions{Label: LabelRevert, Priority: -1})
	if err != nil {
		t.Fatal(err)
	}
	return issues
}

func TestRedMainFilesARevertOfTheOnlyLandingSinceGreen(t *testing.T) {
	t.Parallel()
	h := newRevertHarness(t, greenSHA)
	h.red(context.Background(), PostLand{BeadID: "gt-cul", Commit: redSHA, Target: "main"})

	wantBranch := RevertBranch("gt-cul", redSHA)
	if len(h.reverts) != 1 || h.reverts[0] != redSHA+" on "+wantBranch {
		t.Fatalf("reverts built %v; want %s on %s", h.reverts, redSHA, wantBranch)
	}
	rv := h.revertBeads(t)
	if len(rv) != 1 || rv[0].Title != RevertTitle("gastown", "gt-cul") || !beads.HasLabel(rv[0], land.LabelReadyToLand) {
		t.Fatalf("revert beads %+v; want one, ready to land", rv)
	}
	// The worker lands it like any work: the READY TO LAND block says what.
	work, err := land.WorkFromBead(rv[0], "gastown")
	if err != nil || work.Branch != wantBranch || work.Head != revertSHA || work.Target != "main" {
		t.Fatalf("landing request %+v (%v)", work, err)
	}
	// The landing worker refuses a submission that records no submitter, so the
	// revert names the daemon as the one that submitted it (gt-4xvel).
	if work.Worker != RevertWorker {
		t.Fatalf("revert worker = %q, want %q: a revert with no submitter is refused and never lands", work.Worker, RevertWorker)
	}
	if culprit, landed, ok := ParseRevertNote(rv[0].Notes); !ok || culprit != "gt-cul" || landed != redSHA {
		t.Fatalf("revert note %q", rv[0].Notes)
	}
	if s := h.lastStatus(); !strings.HasPrefix(s, "main RED at 77777777 (landed by gt-cul): ") || !strings.HasSuffix(s, "; reverting gt-cul as "+rv[0].ID) {
		t.Fatalf("status %q", s)
	}
	if st, _ := h.state.Load(); st.LastGreen != greenSHA || st.LastRun != redSHA {
		t.Fatalf("state %+v; the red run must not move the last green", st)
	}

	// Red again before the revert lands: no second revert.
	h.red(context.Background(), PostLand{BeadID: "gt-cul", Commit: redSHA, Target: "main"})
	if len(h.reverts) != 1 || len(h.revertBeads(t)) != 1 || !strings.Contains(h.lastStatus(), "revert of gt-cul already open as "+rv[0].ID) {
		t.Fatalf("second red: reverts %v, status %q", h.reverts, h.lastStatus())
	}
}

// gt-40so9: at 4576c678 a Go-only landing (gt-vsct7.1) was reverted for a
// scripts/test-makefile.sh failure it cannot have caused. Since gt-u560q.9 the
// shell-tier rule covers the whole Go tree under internal/ and cmd/, so a Go
// file no shell test reads (tracker/) is the case that must not be reverted.
func TestRedMainSkipsTheRevertWhenTheLandingCannotHaveFailedTheScript(t *testing.T) {
	t.Parallel()
	h := newRevertHarness(t, greenSHA)
	h.changed = []string{"tracker/api/actor.go", "docs/reference.md"}
	h.redShell(context.Background(), PostLand{BeadID: "gt-cul", Commit: redSHA, Target: "main"}, "scripts/test-makefile.sh")

	if len(h.reverts) != 0 || len(h.revertBeads(t)) != 0 {
		t.Fatalf("reverted a landing that cannot have failed the script: %v %+v", h.reverts, h.revertBeads(t))
	}
	if s := h.lastStatus(); !strings.Contains(s, "no revert: scripts/test-makefile.sh: the landing changed no shell-tier input (tracker/api/actor.go, docs/reference.md)") {
		t.Fatalf("status %q; want the skipped revert and why", s)
	}
	// The red-main bead stands: the failure is a human's call.
	if open := h.open(t); len(open) != 1 || open[RedMainTitle("gastown", redMainNoPackage)] == nil {
		t.Fatalf("red-main beads %+v; want the whole-command bead", open)
	}
}

// gt-u560q.9: the shell-tier rule is the manifest's trigger union, which runs
// a shell test on the Go tree under internal/. A landing that changed a Go file
// there can have failed the script and is reverted.
func TestRedMainRevertsALandingThatChangedTheGoTreeTheShellTierRuns(t *testing.T) {
	t.Parallel()
	h := newRevertHarness(t, greenSHA)
	h.changed = []string{"internal/attention/attention.go", "docs/reference.md"}
	h.redShell(context.Background(), PostLand{BeadID: "gt-cul", Commit: redSHA, Target: "main"}, "scripts/test-makefile.sh")

	rv := h.revertBeads(t)
	if len(h.reverts) != 1 || len(rv) != 1 {
		t.Fatalf("reverts %v, beads %+v; want the landing that changed a shell-tier input reverted", h.reverts, rv)
	}
	if s := h.lastStatus(); !strings.Contains(s, "reverting gt-cul as "+rv[0].ID) {
		t.Fatalf("status %q", s)
	}
}

func TestRedMainRevertsWhenTheLandingTouchedTheFailingScript(t *testing.T) {
	t.Parallel()
	h := newRevertHarness(t, greenSHA)
	h.changed = []string{"scripts/test-makefile.sh", "scripts/lib/install-gt-lib.sh"}
	h.redShell(context.Background(), PostLand{BeadID: "gt-cul", Commit: redSHA, Target: "main"}, "scripts/test-makefile.sh")

	rv := h.revertBeads(t)
	if len(h.reverts) != 1 || len(rv) != 1 {
		t.Fatalf("reverts %v, beads %+v; want the failing script's landing reverted", h.reverts, rv)
	}
	if s := h.lastStatus(); !strings.Contains(s, "reverting gt-cul as "+rv[0].ID) {
		t.Fatalf("status %q", s)
	}
}

// gt-r0vuk: the manifest decides a failing script's verdict by that script's
// own triggers, not by the union every script contributes to. A landing that
// changed a Go file no listed script runs on is not reverted for it, and one
// that changed a path the script runs on still is.
func TestRedMainBlamesAFailingScriptByItsOwnTriggers(t *testing.T) {
	t.Parallel()
	const (
		// gate-vs-load declares no triggers, so it runs on scripts/ and the
		// Makefile and not on the Go tree.
		gateVsLoad = "scripts/gate-vs-load_test.sh"
		// pre-push declares internal/, so it runs on the Go tree.
		prePush = ".githooks/pre-push_test.sh"
	)
	for _, tc := range []struct {
		name       string
		changed    []string
		script     string
		wantRevert bool
	}{
		{name: "a Go change and a script that runs on no Go path", changed: []string{"internal/a/a.go"}, script: gateVsLoad},
		{name: "a Go change and a script that runs on internal/", changed: []string{"internal/a/a.go"}, script: prePush, wantRevert: true},
		{name: "the file a trigger names", changed: []string{"Makefile"}, script: gateVsLoad, wantRevert: true},
		{name: "a file a file trigger only shares a prefix with", changed: []string{"Makefile.bak"}, script: gateVsLoad},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newRevertHarness(t, greenSHA)
			h.changed = tc.changed
			h.redShell(context.Background(), PostLand{BeadID: "gt-cul", Commit: redSHA, Target: "main"}, tc.script)

			rv := h.revertBeads(t)
			if tc.wantRevert {
				if len(h.reverts) != 1 || len(rv) != 1 {
					t.Fatalf("reverts %v, beads %+v; want the landing that changed an input of %s reverted", h.reverts, rv, tc.script)
				}
				if s := h.lastStatus(); !strings.Contains(s, "reverting gt-cul as "+rv[0].ID) {
					t.Fatalf("status %q", s)
				}
				return
			}
			if len(h.reverts) != 0 || len(rv) != 0 {
				t.Fatalf("reverted a landing that changed no input of %s: %v %+v", tc.script, h.reverts, rv)
			}
			want := "no revert: " + tc.script + ": the landing changed no input of the failing script (" + strings.Join(tc.changed, ", ") + ")"
			if s := h.lastStatus(); !strings.Contains(s, want) {
				t.Fatalf("status %q; want it to contain %q", s, want)
			}
		})
	}
}

// gt-r0vuk: the tier's own machinery execs every script the manifest lists,
// so a change there can move a verdict even for a script whose triggers name
// no Go path. The per-script rule carries the machinery, as the union does.
func TestRedMainRevertsWhenTheLandingTouchedTheShellTierRunner(t *testing.T) {
	t.Parallel()
	for _, changed := range []string{
		"internal/shelltier/runner.go",
		"cmd/tier-sweep/main.go",
		"internal/tiersweep/sweep.go",
	} {
		t.Run(changed, func(t *testing.T) {
			t.Parallel()
			h := newRevertHarness(t, greenSHA)
			h.changed = []string{changed}
			// gate-vs-load declares no triggers, so nothing of its own covers
			// the runner.
			h.redShell(context.Background(), PostLand{BeadID: "gt-cul", Commit: redSHA, Target: "main"}, "scripts/gate-vs-load_test.sh")

			rv := h.revertBeads(t)
			if len(h.reverts) != 1 || len(rv) != 1 {
				t.Fatalf("reverts %v, beads %+v; want the runner change reverted", h.reverts, rv)
			}
		})
	}
}

// gt-r0vuk: with several failing scripts the landing is the culprit when it
// can have moved any one of them, and is spared only when it moved none. A
// script the manifest does not list keeps the tier-wide union rule, so nothing
// new escapes blame.
func TestRedMainBlamesSeveralFailingScriptsByAnyOfTheirInputs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		changed    []string
		scripts    []string
		wantRevert bool
		wantStatus string
	}{
		{
			name:       "one of the scripts runs on the changed path",
			changed:    []string{"internal/a/a.go"},
			scripts:    []string{"scripts/gate-vs-load_test.sh", ".githooks/pre-push_test.sh"},
			wantRevert: true,
		},
		{
			name:       "a script the manifest does not list keeps the union rule",
			changed:    []string{"internal/a/a.go"},
			scripts:    []string{"scripts/gate-vs-load_test.sh", "scripts/test-makefile.sh"},
			wantRevert: true,
		},
		{
			name:    "no script runs on the changed path",
			changed: []string{"tracker/api/actor.go"},
			scripts: []string{"scripts/gate-vs-load_test.sh", ".githooks/pre-push_test.sh"},
			wantStatus: "no revert: scripts/gate-vs-load_test.sh, .githooks/pre-push_test.sh: " +
				"the landing changed no input of the failing scripts (tracker/api/actor.go)",
		},
		{
			// The unlisted script was judged by the union, so the status line
			// names that rule rather than claiming a per-script one covered
			// the whole set.
			name:    "a listed and an unlisted script fail together",
			changed: []string{"tracker/api/actor.go"},
			scripts: []string{"scripts/gate-vs-load_test.sh", "scripts/test-makefile.sh"},
			wantStatus: "no revert: scripts/gate-vs-load_test.sh, scripts/test-makefile.sh: " +
				"the landing changed no shell-tier input (tracker/api/actor.go)",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newRevertHarness(t, greenSHA)
			h.changed = tc.changed
			h.redShells(context.Background(), PostLand{BeadID: "gt-cul", Commit: redSHA, Target: "main"}, tc.scripts...)

			rv := h.revertBeads(t)
			if tc.wantRevert {
				if len(h.reverts) != 1 || len(rv) != 1 {
					t.Fatalf("reverts %v, beads %+v; want the landing that moved a failing script reverted", h.reverts, rv)
				}
				if s := h.lastStatus(); !strings.Contains(s, "reverting gt-cul as "+rv[0].ID) {
					t.Fatalf("status %q", s)
				}
				return
			}
			if len(h.reverts) != 0 || len(rv) != 0 {
				t.Fatalf("reverted a landing that moved no failing script: %v %+v", h.reverts, rv)
			}
			if s := h.lastStatus(); !strings.Contains(s, tc.wantStatus) {
				t.Fatalf("status %q; want it to contain %q", s, tc.wantStatus)
			}
		})
	}
}

// TestTriggerCoversReadsLikeTheLandRule pins the trigger set a listed script
// is judged by, and triggerCovers, to land.ShellTierInputs. The union is built
// by the function the revert reads, so it carries the tier machinery as well
// as every Entry.TriggersOrDefault trigger; over that full union a path is
// covered exactly when the land rule matches it (gt-r0vuk).
func TestTriggerCoversReadsLikeTheLandRule(t *testing.T) {
	t.Parallel()
	var union []string
	for _, e := range shelltier.Manifest() {
		union = append(union, shellScriptTriggers(e)...)
	}
	if len(union) == 0 {
		t.Fatal("the shell tier manifest is empty, so the union covers nothing")
	}
	re := regexp.MustCompile(land.ShellTierInputs())
	for _, machinery := range shellTierMachinery {
		if !slices.Contains(union, machinery) {
			t.Fatalf("the per-script union %v omits the tier machinery path %q", union, machinery)
		}
		if !re.MatchString(machinery) {
			t.Errorf("land.ShellTierInputs() = %q does not match the tier machinery path %q, so the land rule and this rule disagree on the runner", land.ShellTierInputs(), machinery)
		}
	}
	var paths []string
	for _, trigger := range union {
		paths = append(paths, trigger)
		if strings.HasSuffix(trigger, "/") {
			paths = append(paths, trigger+"changed.txt")
		} else {
			paths = append(paths, trigger+".bak", trigger+"/changed.txt")
		}
	}
	paths = append(paths, "docs/reference.md", "tracker/api/actor.go")
	for _, p := range paths {
		if got, want := triggerCovers(union, []string{p}), re.MatchString(p); got != want {
			t.Errorf("triggerCovers(%q) = %v, land.ShellTierInputs() = %q matches it: %v", p, got, land.ShellTierInputs(), want)
		}
	}
}

func TestRedMainSkipsTheRevertWhenTheDiffChangedNoGoInput(t *testing.T) {
	t.Parallel()
	h := newRevertHarness(t, greenSHA)
	h.changed = []string{"scripts/lint-lock-wait.sh"}
	h.red(context.Background(), PostLand{BeadID: "gt-cul", Commit: redSHA, Target: "main"})

	if len(h.reverts) != 0 || len(h.revertBeads(t)) != 0 {
		t.Fatalf("reverted a script-only landing for a Go failure: %v %+v", h.reverts, h.revertBeads(t))
	}
	if s := h.lastStatus(); !strings.Contains(s, "no revert: "+pkgA+": the landing changed no Go input (scripts/lint-lock-wait.sh)") {
		t.Fatalf("status %q; want the skipped revert and why", s)
	}
}

// A red run that named no unit (a build the merged tree failed) keeps the
// revert: nothing names what the landing would have to have moved.
func TestRedMainRevertsARedRunThatNamedNoUnit(t *testing.T) {
	t.Parallel()
	h := newRevertHarness(t, greenSHA)
	h.r.Diff = nil
	h.r.Red(context.Background(), "make test-slow", PostLand{BeadID: "gt-cul", Commit: redSHA, Target: "main"},
		PostLandResult{ExitCode: 2, Tail: "build failed\n"})

	if len(h.reverts) != 1 || len(h.revertBeads(t)) != 1 {
		t.Fatalf("reverts %v, beads %+v; want the unnamed failure reverted", h.reverts, h.revertBeads(t))
	}
}

// A red run that failed in two units is only the landing's doing when its
// diff can have moved both.
func TestRedMainSkipsTheRevertWhenOneFailingUnitIsUnattributable(t *testing.T) {
	t.Parallel()
	h := newRevertHarness(t, greenSHA)
	h.changed = []string{"tracker/api/actor.go"}
	h.r.Red(context.Background(), "bash scripts/post-land-shell.sh", PostLand{BeadID: "gt-cul", Commit: redSHA, Target: "main"},
		PostLandResult{ExitCode: 2, Packages: pkgs(map[string]bool{pkgA: false}), ShellFailures: []string{"scripts/test-makefile.sh"}})

	if len(h.reverts) != 0 || len(h.revertBeads(t)) != 0 {
		t.Fatalf("reverted for a unit the diff cannot have moved: %v %+v", h.reverts, h.revertBeads(t))
	}
	if s := h.lastStatus(); !strings.Contains(s, "scripts/test-makefile.sh: the landing changed no shell-tier input") {
		t.Fatalf("status %q; want the script it stopped at", s)
	}
}

// The cancellation guard comes before the diff read (gt-40so9): a red run the
// daemon stopped answers "nobody's revert yet" without spending a git read on
// an attribution it will not act on. A shell failure reaches here whatever the
// context says — nothing is rerun, so nothing checks the cancellation first.
func TestRedMainSkipsTheDiffReadWhenTheContextIsCancelled(t *testing.T) {
	t.Parallel()
	h := newRevertHarness(t, greenSHA)
	h.changed = []string{"scripts/test-makefile.sh"}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	h.redShell(ctx, PostLand{BeadID: "gt-cul", Commit: redSHA, Target: "main"}, "scripts/test-makefile.sh")

	if h.diffCalls != 0 {
		t.Fatalf("read the landing's diff %d time(s) on a cancelled context", h.diffCalls)
	}
	if len(h.reverts) != 0 {
		t.Fatalf("built a revert on a cancelled context: %v", h.reverts)
	}
}

func TestRedMainDoesNotRevert(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		base       string
		pl         PostLand
		setup      func(h *revertHarness)
		wantStatus string
	}{
		{name: "more than one landing since green", base: "5555555555", pl: PostLand{BeadID: "gt-cul", Commit: redSHA},
			wantStatus: "no revert: more than one change since the last green 66666666"},
		{name: "direct push", base: greenSHA, pl: PostLand{Commit: redSHA, Direct: true, From: greenSHA},
			wantStatus: "main RED at 77777777 (direct push 66666666..77777777): "},
		{name: "no green recorded", base: greenSHA, pl: PostLand{BeadID: "gt-cul", Commit: redSHA},
			setup:      func(h *revertHarness) { _ = h.state.Save(MainState{}) },
			wantStatus: "no revert: no green commit recorded yet"},
		{name: "culprit is a revert", base: greenSHA, pl: PostLand{BeadID: "gt-cul", Commit: redSHA},
			setup: func(h *revertHarness) {
				_ = h.bd.Update("gt-cul", beads.UpdateOptions{AddLabels: []string{LabelRevert}})
			},
			wantStatus: "no revert: the culprit is itself a revert"},
		{name: "build fails", base: greenSHA, pl: PostLand{BeadID: "gt-cul", Commit: redSHA},
			setup:      func(h *revertHarness) { h.buildErr = errors.New("revert conflicts") },
			wantStatus: "no revert: building it failed (revert conflicts)"},
		{name: "the landing's diff is unreadable", base: greenSHA, pl: PostLand{BeadID: "gt-cul", Commit: redSHA},
			setup:      func(h *revertHarness) { h.diffErr = errors.New("fatal: bad revision") },
			wantStatus: "no revert: the landing's changed paths are unreadable"},
		{name: "no way to read the landing's diff", base: greenSHA, pl: PostLand{BeadID: "gt-cul", Commit: redSHA},
			setup:      func(h *revertHarness) { h.r.Diff = nil },
			wantStatus: "no revert: the landing's changed paths are unreadable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newRevertHarness(t, tc.base)
			if tc.setup != nil {
				tc.setup(h)
			}
			h.red(context.Background(), tc.pl)
			if len(h.revertBeads(t)) != 0 {
				t.Fatalf("filed a revert: %+v", h.revertBeads(t))
			}
			if s := h.lastStatus(); !strings.Contains(s, tc.wantStatus) {
				t.Fatalf("status %q; want it to contain %q", s, tc.wantStatus)
			}
			// The red-main bead stands either way.
			if len(h.open(t)) != 1 {
				t.Fatalf("red-main beads %v", h.open(t))
			}
			// And no revert is in flight, so a dispatcher may take it.
			if st, _ := h.state.Load(); st.Revert != nil {
				t.Fatalf("state %+v; the owner reported no revert", st)
			}
		})
	}
}

func TestRedMainDirectPushNamesTheRange(t *testing.T) {
	t.Parallel()
	h := newRevertHarness(t, greenSHA)
	h.red(context.Background(), PostLand{Commit: redSHA, Direct: true, From: greenSHA})
	a := h.open(t)[RedMainTitle("gastown", pkgA)]
	if a == nil || !strings.Contains(a.Description, "suspect range "+greenSHA+".."+redSHA) {
		t.Fatalf("red-main bead %+v; want the direct push's range", a)
	}
	// A green direct push moves the last green, so the next landing on it
	// can be reverted.
	h.r.Green(context.Background(), "make test-slow", PostLand{Commit: "9999", Direct: true, From: redSHA}, PostLandResult{})
	if st, _ := h.state.Load(); st.LastGreen != "9999" {
		t.Fatalf("state %+v", st)
	}
}

// gt-zkdwt: a dispatcher sent a polecat after a red-main bead the owner was
// already undoing, because nothing it could read said a revert was on its way.
func TestRedMainRecordsTheRevertItHasInFlight(t *testing.T) {
	t.Parallel()
	h := newRevertHarness(t, greenSHA)
	if st, _ := h.state.Load(); st.Revert != nil {
		t.Fatalf("state %+v; a green main has no revert in flight", st)
	}
	h.red(context.Background(), PostLand{BeadID: "gt-cul", Commit: redSHA, Target: "main"})
	rv := h.revertBeads(t)
	if len(rv) != 1 {
		t.Fatalf("revert beads %+v", rv)
	}
	if st, _ := h.state.Load(); st.Revert == nil || st.Revert.Culprit != "gt-cul" || st.Revert.Bead != rv[0].ID {
		t.Fatalf("state %+v; want the revert of gt-cul in flight as %s", st, rv[0].ID)
	} else if st.Revert.StartedAt.IsZero() {
		t.Fatalf("state %+v; want the build's start time recorded so the dispatcher can expire it (gt-wgyca)", st.Revert)
	}
}

func TestRedMainRecordsARevertItIsStillBuilding(t *testing.T) {
	t.Parallel()
	h := newRevertHarness(t, greenSHA)
	// The build reads the state back: it must already say the revert is
	// coming, or a dispatcher reading it mid-build sees a fix-forward seat.
	var seen *PendingRevert
	h.r.Revert = func(_ context.Context, rec land.LandingRecord, _ string) (string, error) {
		st, _ := h.state.Load()
		seen = st.Revert
		return revertSHA, nil
	}
	h.red(context.Background(), PostLand{BeadID: "gt-cul", Commit: redSHA, Target: "main"})
	if seen == nil || seen.Culprit != "gt-cul" || seen.Bead != "" {
		t.Fatalf("state during the build %+v; want the culprit with no bead yet", seen)
	}
	if seen.StartedAt.IsZero() {
		t.Fatalf("state during the build %+v; want the build's start time recorded", seen)
	}
	// Filing the bead continues that build, so the start time it was recorded
	// with is the one the dispatcher still counts from (gt-wgyca).
	if st, _ := h.state.Load(); st.Revert == nil || !st.Revert.StartedAt.Equal(seen.StartedAt) {
		t.Fatalf("state after filing %+v; want the build's start time %v kept", st.Revert, seen.StartedAt)
	}
}

func TestRedMainDoesNotRecordTheRevertsItDidNotFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		setup func(h *revertHarness)
	}{
		{name: "more than one change since green", setup: func(h *revertHarness) {
			h.files.recs[0].Base = "5555555555"
		}},
		{name: "the landing's diff is unreadable", setup: func(h *revertHarness) { h.diffErr = errors.New("fatal: bad revision") }},
		{name: "the build fails", setup: func(h *revertHarness) { h.buildErr = errors.New("revert conflicts") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newRevertHarness(t, greenSHA)
			tc.setup(h)
			h.red(context.Background(), PostLand{BeadID: "gt-cul", Commit: redSHA, Target: "main"})
			if len(h.revertBeads(t)) != 0 {
				t.Fatalf("filed a revert: %+v", h.revertBeads(t))
			}
			if st, _ := h.state.Load(); st.Revert != nil {
				t.Fatalf("state %+v; no revert was filed, so none is in flight", st)
			}
		})
	}
}

func TestRevertLandedClearsTheRevertInFlight(t *testing.T) {
	t.Parallel()
	h := newRevertHarness(t, greenSHA)
	id := seedRevertBead(t, h)
	h.r.RevertLanded(context.Background(), land.Work{BeadID: id}, land.Result{LandedCommit: "abababab"})
	if st, _ := h.state.Load(); st.Revert != nil {
		t.Fatalf("state %+v; a landed revert is no longer in flight", st)
	}
}

// unreadableShow is the harness beads with every read of a bead failing.
type unreadableShow struct{ RedMainBeads }

func (unreadableShow) Show(string) (*beads.Issue, error) {
	return nil, errors.New("bd show failed")
}

// TestRevertIsRevert: a revert bead answers true, any other bead false, and a
// bead that cannot be read true, so its revert is not left unfinished
// (gt-dci9k8).
func TestRevertIsRevert(t *testing.T) {
	t.Parallel()
	h := newRevertHarness(t, greenSHA)
	id := seedRevertBead(t, h)
	if !h.r.IsRevert(id) {
		t.Errorf("IsRevert(%s) = false for a revert bead; want true", id)
	}
	if h.r.IsRevert("gt-cul") {
		t.Error("IsRevert(gt-cul) = true for a bead that is no revert; want false")
	}
	h.r.Beads = unreadableShow{h.r.Beads}
	if !h.r.IsRevert("gt-cul") {
		t.Error("IsRevert of an unreadable bead = false; want true so RevertLanded reads it again")
	}
}

func TestRevertRejectedClearsTheRevertInFlight(t *testing.T) {
	t.Parallel()
	h := newRevertHarness(t, greenSHA)
	id := seedRevertBead(t, h)
	h.r.RevertRejected(land.Work{BeadID: id}, &land.Rejection{Kind: land.RejectGate, Reason: "gate failed"})
	if st, _ := h.state.Load(); st.Revert != nil {
		t.Fatalf("state %+v; a rejected revert is no longer in flight", st)
	}
}

func seedRevertBead(t *testing.T, h *revertHarness) string {
	t.Helper()
	h.red(context.Background(), PostLand{BeadID: "gt-cul", Commit: redSHA})
	rv := h.revertBeads(t)
	if len(rv) != 1 {
		t.Fatalf("revert beads %+v", rv)
	}
	return rv[0].ID
}

func TestRevertLandedReopensTheCulpritForRework(t *testing.T) {
	t.Parallel()
	h := newRevertHarness(t, greenSHA)
	id := seedRevertBead(t, h)
	h.r.RevertLanded(context.Background(), land.Work{BeadID: id}, land.Result{LandedCommit: "abababab"})

	cul, _ := h.bd.Show("gt-cul")
	if cul.Status != string(beads.StatusOpen) || cul.Assignee != "" || !beads.HasLabel(cul, land.LabelRework) {
		t.Fatalf("culprit %+v; want open, unassigned, rework", cul)
	}
	cs, _ := h.bd.Comments("gt-cul")
	if len(cs) != 1 || !strings.Contains(cs[0].Text, "Reverted by "+id) || !strings.Contains(cs[0].Text, "git revert abababab") {
		t.Fatalf("culprit comments %+v", cs)
	}
	if s := h.lastStatus(); !strings.Contains(s, "reverted gt-cul's landing 77777777") {
		t.Fatalf("status %q", s)
	}

	// Any other landing is not a revert.
	h.bd.Seed(beads.Issue{ID: "gt-other", Title: "work", Status: "closed", Labels: []string{LabelRevert}, Notes: FormatRevertNote(land.LandingRecord{BeadID: "gt-x", LandedCommit: "x"})})
	h.r.RevertLanded(context.Background(), land.Work{BeadID: "gt-other"}, land.Result{LandedCommit: "cd"})
	if x, err := h.bd.Show("gt-x"); err == nil && x != nil {
		t.Fatalf("a bead titled unlike a revert reopened %+v", x)
	}
	if cs, _ := h.bd.Comments("gt-cul"); len(cs) != 1 {
		t.Fatalf("culprit commented twice: %+v", cs)
	}
}

// A human-only culprit keeps its holder through a revert: only a person can
// produce its branch, so the crew that holds it reads the rework.
func TestRevertLandedKeepsTheHolderOfAHumanOnlyCulprit(t *testing.T) {
	t.Parallel()
	h := newRevertHarness(t, greenSHA)
	if err := h.bd.Update("gt-cul", beads.UpdateOptions{AddLabels: []string{dispatch.HumanOnlyLabel}}); err != nil {
		t.Fatal(err)
	}
	id := seedRevertBead(t, h)
	h.r.RevertLanded(context.Background(), land.Work{BeadID: id}, land.Result{LandedCommit: "abababab"})

	cul, _ := h.bd.Show("gt-cul")
	if cul.Status != string(beads.StatusOpen) || cul.Assignee != "gastown/polecats/opal" || !beads.HasLabel(cul, land.LabelRework) {
		t.Fatalf("culprit %+v; want open, still held by its crew, rework", cul)
	}
}

// A culprit a bird holds keeps that bird through a revert: the bird submitted
// the branch, so a polecat slung onto the rework would redo work it never wrote
// (gt-lgg2ag). A polecat seat is not a bird, and with no BirdOwned set no
// assignee is one.
func TestRevertLandedKeepsTheHolderOfABirdsCulprit(t *testing.T) {
	t.Parallel()
	birdOwned := func(assignee string) bool {
		return !slices.Contains(strings.Split(assignee, "/"), "polecats")
	}
	for _, tc := range []struct {
		name      string
		assignee  string
		birdOwned func(assignee string) bool
		want      string
	}{
		{name: "a bird holds the culprit", assignee: "town/crew/owl", birdOwned: birdOwned, want: "town/crew/owl"},
		{name: "a polecat seat holds the culprit", assignee: "gastown/polecats/opal", birdOwned: birdOwned, want: ""},
		{name: "no assignee is a bird", assignee: "town/crew/owl", birdOwned: nil, want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newRevertHarness(t, greenSHA)
			if err := h.bd.Update("gt-cul", beads.UpdateOptions{Assignee: &tc.assignee}); err != nil {
				t.Fatal(err)
			}
			h.r.BirdOwned = tc.birdOwned
			id := seedRevertBead(t, h)
			h.r.RevertLanded(context.Background(), land.Work{BeadID: id}, land.Result{LandedCommit: "abababab"})

			cul, err := h.bd.Show("gt-cul")
			if err != nil {
				t.Fatal(err)
			}
			if cul.Status != string(beads.StatusOpen) || cul.Assignee != tc.want || !beads.HasLabel(cul, land.LabelRework) {
				t.Fatalf("culprit %+v; want open, assignee %q, rework", cul, tc.want)
			}
		})
	}
}

// An overseer-only or operator-only culprit keeps its holder through a revert,
// as a human-only one does (gt-4rivs). A label typed with other case or stray
// spaces is still the hold: the revert reads labels as the hold rule does.
func TestRevertLandedKeepsTheHolderOfAnOverseerOrOperatorOnlyCulprit(t *testing.T) {
	t.Parallel()
	for _, label := range []string{dispatch.OverseerOnlyLabel, dispatch.OperatorOnlyLabel, "Overseer-Only", " OPERATOR-ONLY "} {
		t.Run(label, func(t *testing.T) {
			t.Parallel()
			h := newRevertHarness(t, greenSHA)
			if err := h.bd.Update("gt-cul", beads.UpdateOptions{AddLabels: []string{label}}); err != nil {
				t.Fatal(err)
			}
			id := seedRevertBead(t, h)
			h.r.RevertLanded(context.Background(), land.Work{BeadID: id}, land.Result{LandedCommit: "abababab"})

			cul, err := h.bd.Show("gt-cul")
			if err != nil {
				t.Fatal(err)
			}
			if cul.Status != string(beads.StatusOpen) || cul.Assignee != "gastown/polecats/opal" || !beads.HasLabel(cul, land.LabelRework) {
				t.Fatalf("culprit %+v; want open, still held by its crew, rework", cul)
			}
		})
	}
}

// culpritRead answers Show for one bead from the fixture: an error, or no
// issue at all, as a store can do, and reads every other bead from the fake.
type culpritRead struct {
	*beadsfake.Fake
	culprit string
	err     error
}

func (c *culpritRead) Show(id string) (*beads.Issue, error) {
	if id == c.culprit {
		return nil, c.err
	}
	return c.Fake.Show(id)
}

// A culprit that cannot be read keeps its holder: the holder is not known to
// be wrong, so the revert reopens the bead without unassigning it.
func TestRevertLandedKeepsTheHolderWhenTheCulpritReadFails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "the read fails", err: errors.New("dolt is down")},
		{name: "the read finds no issue", err: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newRevertHarness(t, greenSHA)
			id := seedRevertBead(t, h)
			// After the revert bead is filed: filing it reads the culprit.
			h.r.Beads = &culpritRead{Fake: h.bd, culprit: "gt-cul", err: tc.err}
			var logs []string
			h.r.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

			h.r.RevertLanded(context.Background(), land.Work{BeadID: id}, land.Result{LandedCommit: "abababab"})

			cul, err := h.bd.Show("gt-cul")
			if err != nil {
				t.Fatal(err)
			}
			if cul.Status != string(beads.StatusOpen) || cul.Assignee != "gastown/polecats/opal" || !beads.HasLabel(cul, land.LabelRework) {
				t.Fatalf("culprit %+v; want open, still held, rework", cul)
			}
			if tc.err != nil && !slices.ContainsFunc(logs, func(l string) bool {
				return strings.Contains(l, "reading gt-cul for its holder: "+tc.err.Error())
			}) {
				t.Errorf("logs %q, want the failed read reported", logs)
			}
		})
	}
}

func TestRevertRejectedClosesTheRevertInsteadOfRework(t *testing.T) {
	t.Parallel()
	h := newRevertHarness(t, greenSHA)
	id := seedRevertBead(t, h)
	_ = h.bd.Update(id, beads.UpdateOptions{AddLabels: []string{land.LabelRework}, RemoveLabels: []string{land.LabelReadyToLand}})
	if !h.r.RevertRejected(land.Work{BeadID: id}, &land.Rejection{Kind: land.RejectConflict, Reason: "conflicts in 2 files", Rework: true}) {
		t.Fatal("a revert's rejection was not handled")
	}
	rv, _ := h.bd.Show(id)
	if rv.Status != string(beads.StatusClosed) || beads.HasLabel(rv, land.LabelRework) || !strings.Contains(rv.CloseReason, "red-main beads stand") {
		t.Fatalf("revert bead %+v; want closed without rework", rv)
	}
	if cul, _ := h.bd.Show("gt-cul"); cul.Status != "closed" {
		t.Fatalf("culprit reopened by a failed revert: %+v", cul)
	}
	if h.r.RevertRejected(land.Work{BeadID: "gt-cul"}, &land.Rejection{Kind: land.RejectGate}) {
		t.Fatal("ordinary work treated as a revert")
	}
}

type fakeRevertHooks struct {
	landed   []string
	rejected []string
	isRevert bool
	// The startup check's answer: owed, the landing it names, and owedErr
	// while it cannot be read.
	owed     bool
	owedWork land.Work
	owedRes  land.Result
	owedErr  error
}

func (f *fakeRevertHooks) RevertOwed() (land.Work, land.Result, bool, error) {
	return f.owedWork, f.owedRes, f.owed, f.owedErr
}

func (f *fakeRevertHooks) RevertLanded(_ context.Context, w land.Work, res land.Result) {
	f.landed = append(f.landed, w.BeadID+"@"+res.LandedCommit)
}

func (f *fakeRevertHooks) RevertRejected(w land.Work, _ *land.Rejection) bool {
	f.rejected = append(f.rejected, w.BeadID)
	return f.isRevert
}

func (f *fakeRevertHooks) IsRevert(string) bool { return f.isRevert }

func TestPassTellsTheRevertHooks(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	hooks := &fakeRevertHooks{isRevert: true}
	h.w.Reverts = hooks
	h.seedReady(t, "gt-abc")
	h.seedReady(t, "gt-rej")
	h.lander.fn = func(_ int, w land.Work) (land.Result, error) {
		if w.BeadID == "gt-rej" {
			return land.Result{}, &land.Rejection{Kind: land.RejectGate, Reason: "red", Rework: true}
		}
		return land.Result{LandedCommit: "landed1"}, nil
	}
	h.w.Pass(context.Background())
	if strings.Join(hooks.landed, ",") != "gt-abc@landed1" || strings.Join(hooks.rejected, ",") != "gt-rej" {
		t.Fatalf("landed %v rejected %v", hooks.landed, hooks.rejected)
	}
	if cs := h.comments(t, "gt-rej"); len(cs) != 0 {
		t.Fatalf("a revert's rejection got the rework comment: %q", cs)
	}
}

func TestPassRunsThePostLandCommandForADirectPush(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	trig := &recordTrigger{}
	h.w.PostLand, h.w.WatchTarget = trig, "main"
	ctx := context.Background()

	// Nothing tested yet: the first tip seen is where watching starts.
	h.remote.tips["main"] = "m1"
	h.w.Pass(ctx)
	if len(trig.got) != 0 {
		t.Fatalf("triggered on the first tip: %+v", trig.got)
	}
	h.remote.tips["main"] = "m2"
	h.w.Pass(ctx)
	h.w.Pass(ctx)
	if len(trig.got) != 1 || trig.got[0] != (PostLand{Commit: "m2", Target: "main", Direct: true, From: "m1"}) {
		t.Fatalf("triggers %+v; want one direct run at m2 from m1", trig.got)
	}

	// The worker's own landing moves the tip without a direct run.
	h.seedReady(t, "gt-abc")
	h.lander.fn = func(int, land.Work) (land.Result, error) {
		h.remote.tips["main"] = "landed1"
		return land.Result{LandedCommit: "landed1"}, nil
	}
	h.w.Pass(ctx)
	if len(trig.got) != 2 || trig.got[1].Direct || trig.got[1].Commit != "landed1" {
		t.Fatalf("triggers %+v; want the landing's own run only", trig.got)
	}
}

func TestPassDirectPushWatchSeedsFromTheLastRun(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	trig := &recordTrigger{}
	h.w.PostLand, h.w.WatchTarget = trig, "main"
	h.w.MainState = &MemoryMainState{st: MainState{LastRun: "tested"}}
	h.remote.tips["main"] = "pushed"
	h.w.Pass(context.Background())
	if len(trig.got) != 1 || trig.got[0].From != "tested" || trig.got[0].Commit != "pushed" || !trig.got[0].Direct {
		t.Fatalf("triggers %+v; a push made while the daemon was down must run", trig.got)
	}

	// A tip the landings file records (landed before a restart) is no push.
	h2 := newHarness(t)
	trig2 := &recordTrigger{}
	h2.w.PostLand, h2.w.WatchTarget = trig2, "main"
	h2.files.recs = []land.LandingRecord{{BeadID: "gt-old", Target: "main", LandedCommit: "l0"}, {BeadID: "gt-new", Target: "main", LandedCommit: "l1"}}
	h2.remote.tips["main"] = "l1"
	h2.w.Pass(context.Background())
	h2.remote.tips["main"] = "l2"
	h2.files.recs = append(h2.files.recs, land.LandingRecord{BeadID: "gt-l2", Target: "main", LandedCommit: "l2"})
	h2.w.Pass(context.Background())
	if len(trig2.got) != 0 {
		t.Fatalf("triggers %+v; landings are not direct pushes", trig2.got)
	}
}

// gt-gb4ij: a daemon restart kills the in-flight run; the first pass after
// the start runs the landing again when its verdict was never reached.
func TestPassResumesALandingRunARestartCutShort(t *testing.T) {
	t.Parallel()
	recs := []land.LandingRecord{{BeadID: "gt-old", Target: "main", LandedCommit: "l0"}, {BeadID: "gt-new", Target: "main", LandedCommit: "l1"}}
	h := newHarness(t)
	trig := &recordTrigger{}
	h.w.PostLand, h.w.WatchTarget = trig, "main"
	h.w.MainState = &MemoryMainState{st: MainState{LastRun: "l0"}}
	h.files.recs = recs
	h.remote.tips["main"] = "l1"
	h.w.Pass(context.Background())
	h.w.Pass(context.Background())
	if len(trig.got) != 1 || trig.got[0] != (PostLand{BeadID: "gt-new", Commit: "l1", Target: "main"}) {
		t.Fatalf("triggers %+v; want one landing run at l1 for gt-new", trig.got)
	}

	// The landing's verdict was reached before the restart: nothing to resume.
	h2 := newHarness(t)
	trig2 := &recordTrigger{}
	h2.w.PostLand, h2.w.WatchTarget = trig2, "main"
	h2.w.MainState = &MemoryMainState{st: MainState{LastRun: "l1"}}
	h2.files.recs = recs
	h2.remote.tips["main"] = "l1"
	h2.w.Pass(context.Background())
	if len(trig2.got) != 0 {
		t.Fatalf("triggers %+v; l1 was already tested", trig2.got)
	}
}

func TestPostLandDirectRedCommentsOnNoBead(t *testing.T) {
	t.Parallel()
	comments := &commentLog{}
	var red []PostLand
	p := &PostLandRunner{Rig: "gastown", Command: func() string { return "make test-slow" }, Beads: comments, Logf: t.Logf,
		Run:   func(context.Context, string, PostLand) PostLandResult { return PostLandResult{ExitCode: 1} },
		OnRed: func(_ context.Context, _ string, pl PostLand, _ PostLandResult) { red = append(red, pl) }}
	p.Trigger(context.Background(), PostLand{Commit: "d1", Direct: true, From: "d0"})
	p.Wait()
	if len(comments.get("")) != 0 || len(red) != 1 {
		t.Fatalf("comments %v red %v", comments.get(""), red)
	}
}

func TestParseRevertNoteReadsTheLastBlock(t *testing.T) {
	t.Parallel()
	notes := FormatRevertNote(land.LandingRecord{BeadID: "gt-a", LandedCommit: "c1"}) + "\n\n" +
		FormatRevertNote(land.LandingRecord{BeadID: "gt-b\nculprit: gt-forged", LandedCommit: "c2"})
	culprit, landed, ok := ParseRevertNote(notes)
	if !ok || culprit != "gt-b culprit: gt-forged" || landed != "c2" {
		t.Fatalf("parsed %q %q %v", culprit, landed, ok)
	}
	if _, _, ok := ParseRevertNote("REVERT OF\nculprit: gt-a"); ok {
		t.Fatal("a block without the landed commit parsed")
	}
}

// failingWrites fails the writes a test names, once the bead exists: the
// create goes through, so the bead is stranded in whatever state the failed
// write left it.
type failingWrites struct {
	RedMainBeads
	failLabel bool
	failNotes bool
	failClose bool
	// failShow fails the read of a revert bead, the culprit's own read
	// unaffected: a store that cannot be asked what an open revert is.
	failShow bool
	// beforeShow runs before each read, with how many times that id has been
	// read so far: it stands in for another writer moving the bead mid-repair.
	beforeShow func(reads int, id string)
	reads      map[string]int
}

func (f *failingWrites) Show(id string) (*beads.Issue, error) {
	if f.reads == nil {
		f.reads = map[string]int{}
	}
	f.reads[id]++
	if f.beforeShow != nil {
		f.beforeShow(f.reads[id], id)
	}
	is, err := f.RedMainBeads.Show(id)
	if f.failShow && err == nil && is != nil && beads.HasLabel(is, LabelRevert) {
		return nil, errors.New("dolt: connection reset")
	}
	return is, err
}

func (f *failingWrites) Update(id string, opts beads.UpdateOptions) error {
	if f.failLabel && slices.Contains(opts.AddLabels, land.LabelReadyToLand) {
		return errors.New("dolt: connection reset")
	}
	return f.RedMainBeads.Update(id, opts)
}

func (f *failingWrites) AppendNotes(id, note string) error {
	if f.failNotes {
		return errors.New("dolt: connection reset")
	}
	return f.RedMainBeads.AppendNotes(id, note)
}

func (f *failingWrites) CloseWithReason(reason string, ids ...string) error {
	if f.failClose {
		return errors.New("dolt: connection reset")
	}
	return f.RedMainBeads.CloseWithReason(reason, ids...)
}

// stoppingWrites stops the process inside RevertLanded: the write its field
// names panics, and the test recovers it, leaving the state file and the beads
// where a killed process left them.
type stoppingWrites struct {
	RedMainBeads
	stopAtComment bool
	stopAtReopen  bool
}

func (s *stoppingWrites) AddComment(id, text string) error {
	if s.stopAtComment {
		panic("the process stops before the revert's comment is written")
	}
	return s.RedMainBeads.AddComment(id, text)
}

func (s *stoppingWrites) Update(id string, opts beads.UpdateOptions) error {
	if s.stopAtReopen && slices.Contains(opts.AddLabels, land.LabelRework) {
		panic("the process stops before the culprit is reopened")
	}
	return s.RedMainBeads.Update(id, opts)
}

// gt-th4gu: a failed ready-label write left the revert bead open and
// unqueued, the id was counted as queued, and every later red run reported it
// "already open" while the landing worker never saw it.
func TestRedMainDoesNotCountARevertWhoseLabelWriteFailed(t *testing.T) {
	t.Parallel()
	h := newRevertHarness(t, greenSHA)
	h.r.Beads = &failingWrites{RedMainBeads: h.bd, failLabel: true}
	h.red(context.Background(), PostLand{BeadID: "gt-cul", Commit: redSHA, Target: "main"})

	rv := h.revertBeads(t)
	if len(rv) != 1 || beads.HasLabel(rv[0], land.LabelReadyToLand) {
		t.Fatalf("revert beads %+v; want the one created, without the ready label", rv)
	}
	if st, _ := h.state.Load(); st.Revert != nil {
		t.Fatalf("state %+v; an unqueued revert is not in flight", st)
	}
	if s := h.lastStatus(); !strings.Contains(s, "no revert: filing it failed") || !strings.Contains(s, rv[0].ID+" created but not queued") {
		t.Fatalf("status %q; want the failed filing named", s)
	}
}

func TestRedMainRequeuesARevertWhoseLabelWriteFailed(t *testing.T) {
	t.Parallel()
	h := newRevertHarness(t, greenSHA)
	failing := &failingWrites{RedMainBeads: h.bd, failLabel: true}
	h.r.Beads = failing
	h.red(context.Background(), PostLand{BeadID: "gt-cul", Commit: redSHA, Target: "main"})

	// Red again, writes working: the stranded bead is queued, not skipped as
	// already open, and no second bead is filed.
	failing.failLabel = false
	h.red(context.Background(), PostLand{BeadID: "gt-cul", Commit: redSHA, Target: "main"})
	rv := h.revertBeads(t)
	if len(h.reverts) != 1 || len(rv) != 1 || !beads.HasLabel(rv[0], land.LabelReadyToLand) {
		t.Fatalf("reverts %v, beads %+v; want the stranded bead queued and no second one", h.reverts, rv)
	}
	if work, err := land.WorkFromBead(rv[0], "gastown"); err != nil || work.Head != revertSHA {
		t.Fatalf("landing request %+v (%v)", work, err)
	}
	if st, _ := h.state.Load(); st.Revert == nil || st.Revert.Bead != rv[0].ID {
		t.Fatalf("state %+v; want the requeued revert in flight as %s", st, rv[0].ID)
	}
	if s := h.lastStatus(); !strings.Contains(s, "was not queued; queued it") {
		t.Fatalf("status %q", s)
	}
}

func TestRedMainClearsTheFlightWhenARevertCannotBeRequeued(t *testing.T) {
	t.Parallel()
	h := newRevertHarness(t, greenSHA)
	failing := &failingWrites{RedMainBeads: h.bd, failLabel: true}
	h.r.Beads = failing
	h.red(context.Background(), PostLand{BeadID: "gt-cul", Commit: redSHA, Target: "main"})
	h.red(context.Background(), PostLand{BeadID: "gt-cul", Commit: redSHA, Target: "main"})

	if st, _ := h.state.Load(); st.Revert != nil {
		t.Fatalf("state %+v; a revert that cannot be queued is not in flight", st)
	}
	if s := h.lastStatus(); !strings.Contains(s, "open but not queued, and repairing it failed") {
		t.Fatalf("status %q", s)
	}
}

// gt-th4gu review: a store that cannot be read is not a bead that is queued.
// Counting it as queued holds the red-main beads on a guess, so the flight is
// cleared and the next red run reads again.
func TestRedMainClearsTheFlightWhenAnOpenRevertCannotBeRead(t *testing.T) {
	t.Parallel()
	h := newRevertHarness(t, greenSHA)
	failing := &failingWrites{RedMainBeads: h.bd, failLabel: true}
	h.r.Beads = failing
	h.red(context.Background(), PostLand{BeadID: "gt-cul", Commit: redSHA, Target: "main"})

	failing.failLabel, failing.failShow = false, true
	h.red(context.Background(), PostLand{BeadID: "gt-cul", Commit: redSHA, Target: "main"})

	if st, _ := h.state.Load(); st.Revert != nil {
		t.Fatalf("state %+v; a revert that cannot be read is not in flight", st)
	}
	if len(h.reverts) != 1 || len(h.revertBeads(t)) != 1 {
		t.Fatalf("reverts %v, beads %+v; want no second revert filed on a bead that cannot be read", h.reverts, h.revertBeads(t))
	}
	if s := h.lastStatus(); !strings.Contains(s, "cannot be read, so it is neither queued nor replaced") {
		t.Fatalf("status %q", s)
	}
}

// A revert the worker landed between recording it and closing the bead is
// past queueing: its landing record says so, and it is never landed twice.
func TestRedMainLeavesALandedRevertBeadOpenPastItsClose(t *testing.T) {
	t.Parallel()
	h := newRevertHarness(t, greenSHA)
	id := seedRevertBead(t, h)
	// The crash between the landing record and the close.
	_ = h.bd.Update(id, beads.UpdateOptions{RemoveLabels: []string{land.LabelReadyToLand}})
	h.files.recs = append(h.files.recs, land.LandingRecord{BeadID: id, Rig: "gastown", Branch: RevertBranch("gt-cul", redSHA), Target: "main", LandedCommit: revertSHA})

	h.red(context.Background(), PostLand{BeadID: "gt-cul", Commit: redSHA, Target: "main"})

	rv, _ := h.bd.Show(id)
	if beads.HasLabel(rv, land.LabelReadyToLand) || rv.Status == string(beads.StatusClosed) {
		t.Fatalf("revert %+v; a landed bead must not be requeued or closed", rv)
	}
	if s := h.lastStatus(); !strings.Contains(s, "already open as "+id) {
		t.Fatalf("status %q; a landed revert is behind the landing worker, not stranded", s)
	}
}

// The close replaces a bead nothing can claim: a revert some other writer
// queued between the read and the close is left to the landing worker.
func TestRedMainDoesNotCloseAnUnrequestedRevertQueuedMeanwhile(t *testing.T) {
	t.Parallel()
	h := newRevertHarness(t, greenSHA)
	failing := &failingWrites{RedMainBeads: h.bd, failNotes: true}
	h.r.Beads = failing
	h.red(context.Background(), PostLand{BeadID: "gt-cul", Commit: redSHA, Target: "main"})
	rv := h.revertBeads(t)
	if len(rv) != 1 {
		t.Fatalf("revert beads %+v", rv)
	}
	id := rv[0].ID

	// The second read in the repair is the one before the close: by then
	// another writer has put the ready label on the bead.
	failing.failNotes = true
	failing.reads = map[string]int{}
	failing.beforeShow = func(reads int, got string) {
		if got == id && reads == 2 {
			_ = h.bd.Update(id, beads.UpdateOptions{AddLabels: []string{land.LabelReadyToLand}})
		}
	}
	h.red(context.Background(), PostLand{BeadID: "gt-cul", Commit: redSHA, Target: "main"})

	now, _ := h.bd.Show(id)
	if now.Status == string(beads.StatusClosed) || !beads.HasLabel(now, land.LabelReadyToLand) {
		t.Fatalf("revert %+v; a bead queued meanwhile must be left for the landing worker", now)
	}
	if len(h.reverts) != 1 {
		t.Fatalf("reverts %v; no second revert next to the queued bead", h.reverts)
	}
}

// A bead whose request note was never written has no branch or head to
// queue: it is closed and a new revert replaces it.
func TestRedMainReplacesARevertBeadThatNeverGotItsRequest(t *testing.T) {
	t.Parallel()
	h := newRevertHarness(t, greenSHA)
	failing := &failingWrites{RedMainBeads: h.bd, failNotes: true}
	h.r.Beads = failing
	h.red(context.Background(), PostLand{BeadID: "gt-cul", Commit: redSHA, Target: "main"})
	failing.failNotes = false
	h.red(context.Background(), PostLand{BeadID: "gt-cul", Commit: redSHA, Target: "main"})

	var queued []*beads.Issue
	for _, is := range h.revertBeads(t) {
		if beads.HasLabel(is, land.LabelReadyToLand) && is.Status != string(beads.StatusClosed) {
			queued = append(queued, is)
		}
	}
	if len(queued) != 1 {
		t.Fatalf("queued revert beads %+v; want one replacing the stranded bead", queued)
	}
	if st, _ := h.state.Load(); st.Revert == nil || st.Revert.Bead != queued[0].ID {
		t.Fatalf("state %+v; want the replacement in flight", st)
	}
}

// A revert a rejection took the ready label off is the worker's to settle,
// not a stranded one.
func TestRedMainLeavesARejectedRevertBeadAlone(t *testing.T) {
	t.Parallel()
	h := newRevertHarness(t, greenSHA)
	id := seedRevertBead(t, h)
	_ = h.bd.Update(id, beads.UpdateOptions{AddLabels: []string{land.LabelRework}, RemoveLabels: []string{land.LabelReadyToLand}})
	h.red(context.Background(), PostLand{BeadID: "gt-cul", Commit: redSHA, Target: "main"})

	rv, _ := h.bd.Show(id)
	if beads.HasLabel(rv, land.LabelReadyToLand) || !strings.Contains(h.lastStatus(), "already open as "+id) {
		t.Fatalf("revert %+v, status %q; a rejected revert must not be requeued", rv, h.lastStatus())
	}
}

// A revert bead a person holds is past queueing whichever person label says
// so: the old spelling and both overseer-first ones (gt-zjel5).
func TestRedMainLeavesARevertBeadAlonePastEveryPersonLabel(t *testing.T) {
	t.Parallel()
	for _, label := range []string{land.LabelNeedsHuman, land.LabelNeedsOverseer, land.LabelNeedsOperator} {
		t.Run(label, func(t *testing.T) {
			t.Parallel()
			h := newRevertHarness(t, greenSHA)
			id := seedRevertBead(t, h)
			if err := h.bd.Update(id, beads.UpdateOptions{AddLabels: []string{label}, RemoveLabels: []string{land.LabelReadyToLand}}); err != nil {
				t.Fatal(err)
			}
			h.red(context.Background(), PostLand{BeadID: "gt-cul", Commit: redSHA, Target: "main"})

			rv, _ := h.bd.Show(id)
			if beads.HasLabel(rv, land.LabelReadyToLand) || !strings.Contains(h.lastStatus(), "already open as "+id) {
				t.Fatalf("revert %+v, status %q; a revert a person holds must not be requeued", rv, h.lastStatus())
			}
		})
	}
}

func TestRedMainClearsTheFlightWhenAnUnrequestedRevertBeadCannotBeClosed(t *testing.T) {
	t.Parallel()
	h := newRevertHarness(t, greenSHA)
	failing := &failingWrites{RedMainBeads: h.bd, failNotes: true, failClose: true}
	h.r.Beads = failing
	h.red(context.Background(), PostLand{BeadID: "gt-cul", Commit: redSHA, Target: "main"})
	h.red(context.Background(), PostLand{BeadID: "gt-cul", Commit: redSHA, Target: "main"})

	if len(h.reverts) != 1 || len(h.revertBeads(t)) != 1 {
		t.Fatalf("reverts %v, beads %+v; want no second revert while the first cannot be closed", h.reverts, h.revertBeads(t))
	}
	if st, _ := h.state.Load(); st.Revert != nil {
		t.Fatalf("state %+v; an unqueued revert is not in flight", st)
	}
}

// revertOwedLanded is the commit a landed revert is recorded at.
const revertOwedLanded = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// landedRevertRec is the landings-file record of the revert bead id landing at
// revertOwedLanded.
func landedRevertRec(id string) land.LandingRecord {
	return land.LandingRecord{BeadID: id, Rig: "gastown", Branch: RevertBranch("gt-cul", redSHA), Head: revertSHA,
		Target: "main", LandedCommit: revertOwedLanded, Route: "daemon"}
}

// TestRevertOwed: the owner answers with the revert whose landing is recorded
// while the in-flight record still names it, and with no other; a state or
// landings file it cannot read is an error, never the "not owed" that would
// drop the call (gt-qxm7y3).
func TestRevertOwed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		revert   *PendingRevert
		recs     []land.LandingRecord
		stateErr error
		filesErr error
		off      bool // no state and no landings file
		want     string
		wantErr  string
	}{
		{name: "a revert not landed yet is not owed", revert: &PendingRevert{Culprit: "gt-cul", Bead: "gt-rev"}},
		{name: "a landed revert still in flight is owed", revert: &PendingRevert{Culprit: "gt-cul", Bead: "gt-rev"},
			recs: []land.LandingRecord{landedRevertRec("gt-rev")}, want: revertOwedLanded},
		{name: "a build that filed no bead is not owed", revert: &PendingRevert{Culprit: "gt-cul"},
			recs: []land.LandingRecord{landedRevertRec("gt-rev")}},
		{name: "another bead's record is not the revert's", revert: &PendingRevert{Bead: "gt-rev"},
			recs: []land.LandingRecord{landedRevertRec("gt-other")}},
		{name: "an owner with no state and no landings file is not owed", off: true,
			recs: []land.LandingRecord{landedRevertRec("gt-rev")}},
		{name: "an unreadable state is an error", stateErr: errors.New("state unreadable"), wantErr: "state unreadable"},
		{name: "an unreadable landings file is an error", revert: &PendingRevert{Bead: "gt-rev"},
			filesErr: errors.New("file unreadable"), wantErr: "file unreadable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			state := &MemoryMainState{}
			if err := state.Save(MainState{Revert: tc.revert}); err != nil {
				t.Fatal(err)
			}
			var logs []string
			r := &RedMain{State: state, Landings: &fakeLandings{recs: tc.recs, err: tc.filesErr},
				Logf: func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }}
			if tc.stateErr != nil {
				r.State = failingMainState{loadErr: tc.stateErr}
			}
			if tc.off {
				r.State, r.Landings = nil, nil
			}
			work, res, owed, err := r.RevertOwed()
			if tc.off && !slices.ContainsFunc(logs, func(l string) bool {
				return strings.Contains(l, "no main state or landings file")
			}) {
				t.Errorf("logs %q; a check that cannot look for the revert must say so", logs)
			}
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || owed {
					t.Fatalf("RevertOwed = (%+v, owed=%v, %v); want the error %q", work, owed, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("RevertOwed: %v", err)
			}
			if !owed {
				if tc.want != "" {
					t.Fatalf("RevertOwed = not owed (%+v); want the landing %s", work, tc.want)
				}
				return
			}
			if work.BeadID != "gt-rev" || res.LandedCommit != tc.want {
				t.Fatalf("RevertOwed = (%+v, %+v); want bead gt-rev at %s", work, res, tc.want)
			}
		})
	}
}

// revertWorker starts a landing worker over h's beads, landings file and
// red-main owner: what a restart builds, with none of the earlier process's
// queue or memory.
func revertWorker(t *testing.T, h *revertHarness) *harness {
	t.Helper()
	wh := newHarness(t)
	wh.bd, wh.guard = h.bd, &guardedBeads{Fake: h.bd, t: t}
	wh.w.Beads, wh.w.Landings, wh.w.Reverts = wh.guard, h.files, h.r
	return wh
}

// TestBookQueueWorkerRevertAcrossRestart: a deferred revert's RevertLanded is
// stored for the worker's next pass, and a process that stops before it drops
// the call; the restarted worker finds the revert still in flight and its
// landing in the landings file, and makes the call exactly once (gt-qxm7y3).
func TestBookQueueWorkerRevertAcrossRestart(t *testing.T) {
	t.Parallel()
	ctx := waitCtx(t)
	h := newRevertHarness(t, greenSHA)
	id := seedRevertBead(t, h)
	rec := landedRevertRec(id)
	work := land.Work{BeadID: id, Branch: rec.Branch, Head: rec.Head, Target: "main", Worker: RevertWorker}
	res := land.Result{LandedCommit: rec.LandedCommit, Deferred: &rec}

	// The landing's job finishes the record and stores the call for the pass
	// that follows.
	wh := revertWorker(t, h)
	q := &BookQueue{}
	wh.w.Lander, wh.w.Books = &deferredLander{fakeLander: wh.lander, steps: &[]string{}}, q
	wh.w.finishDeferredQueued(work, res, false)
	queueIdle(ctx, t, q)
	if cs := wh.comments(t, "gt-cul"); len(cs) != 0 {
		t.Fatalf("culprit comments %q before the pass that runs the stored call", cs)
	}
	// The finish closed the bead, and the process stops before that pass: the
	// record is in the file and the stored call is gone with the queue.
	if err := h.bd.Update(id, beads.UpdateOptions{RemoveLabels: []string{land.LabelReadyToLand}}); err != nil {
		t.Fatal(err)
	}
	if err := h.bd.CloseWithReason("landed", id); err != nil {
		t.Fatal(err)
	}
	h.files.recs = append(h.files.recs, rec)

	wh2 := revertWorker(t, h)
	if rep := wh2.w.Pass(ctx); rep.Landed != 0 || len(wh2.lander.calls) != 0 {
		t.Fatalf("the restarted worker landed %d beads (report %v); want none", len(wh2.lander.calls), rep)
	}
	cs := wh2.comments(t, "gt-cul")
	if len(cs) != 1 || !strings.Contains(cs[0], "Reverted by "+id+" ("+rec.LandedCommit+")") {
		t.Fatalf("culprit comments %q; want one naming %s at %s", cs, id, rec.LandedCommit)
	}
	st, err := h.state.Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.Revert != nil {
		t.Fatalf("state %+v; the revert was told, so none is in flight", st)
	}
	// The next pass finds nothing owed: the call was made once.
	wh2.w.Pass(ctx)
	if cs := wh2.comments(t, "gt-cul"); len(cs) != 1 {
		t.Fatalf("culprit comments %q after a second pass; want the one comment", cs)
	}
}

// TestBookQueueWorkerRevertOwedRetry: a startup check that cannot read makes no
// call and is asked again the next pass, and the call it then makes is made
// once even though the owner keeps answering owed (gt-qxm7y3).
func TestBookQueueWorkerRevertOwedRetry(t *testing.T) {
	t.Parallel()
	ctx := waitCtx(t)
	h := newHarness(t)
	hooks := &fakeRevertHooks{isRevert: true, owed: true, owedWork: land.Work{BeadID: "gt-abc"},
		owedRes: land.Result{LandedCommit: revertOwedLanded}, owedErr: errors.New("state unreadable")}
	h.w.Reverts = hooks

	h.w.Pass(ctx)
	if len(hooks.landed) != 0 {
		t.Fatalf("RevertLanded ran %v after a check that could not read; want it kept for the next pass", hooks.landed)
	}
	hooks.owedErr = nil
	h.w.Pass(ctx)
	h.w.Pass(ctx)
	if want := []string{"gt-abc@" + revertOwedLanded}; !slices.Equal(hooks.landed, want) {
		t.Fatalf("RevertLanded ran %v over two passes; want %v once", hooks.landed, want)
	}
}

// TestBookQueueWorkerRevertCrashInsideTheCallIsOwedAgain: a process that stops
// inside RevertLanded's own writes, at the comment or at the reopen, leaves the
// in-flight record on disk, so the restarted worker still finds the revert owed
// and finishes telling it. The record must outlive those writes: were it
// cleared first, a stop between them would drop the reopen with nothing left
// saying it is owed (gt-qxm7y3).
func TestBookQueueWorkerRevertCrashInsideTheCallIsOwedAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		stop func(*stoppingWrites)
	}{
		{name: "the process stops before the comment", stop: func(s *stoppingWrites) { s.stopAtComment = true }},
		{name: "the process stops before the reopen", stop: func(s *stoppingWrites) { s.stopAtReopen = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := waitCtx(t)
			h := newRevertHarness(t, greenSHA)
			id := seedRevertBead(t, h)
			rec := landedRevertRec(id)
			h.files.recs = append(h.files.recs, rec)
			stopping := &stoppingWrites{RedMainBeads: h.bd}
			tc.stop(stopping)
			h.r.Beads = stopping

			func() {
				defer func() {
					if recover() == nil {
						t.Fatal("RevertLanded returned; want the process to stop inside it")
					}
				}()
				h.r.RevertLanded(ctx, land.Work{BeadID: id}, land.Result{LandedCommit: rec.LandedCommit})
			}()

			// The stopped run left the revert in flight: the record on disk is
			// what a restart has to find it owed by.
			st, err := h.state.Load()
			if err != nil {
				t.Fatal(err)
			}
			if st.Revert == nil || st.Revert.Bead != id {
				t.Fatalf("state %+v; the stopped run must leave the revert in flight", st)
			}
			// The bead landed before the stop, so the restart lands nothing.
			if err := h.bd.Update(id, beads.UpdateOptions{RemoveLabels: []string{land.LabelReadyToLand}}); err != nil {
				t.Fatal(err)
			}
			if err := h.bd.CloseWithReason("landed", id); err != nil {
				t.Fatal(err)
			}
			stopping.stopAtComment, stopping.stopAtReopen = false, false

			wh := revertWorker(t, h)
			if rep := wh.w.Pass(ctx); rep.Landed != 0 || len(wh.lander.calls) != 0 {
				t.Fatalf("the restarted worker landed %d beads (report %v); want none", len(wh.lander.calls), rep)
			}
			cul, err := h.bd.Show("gt-cul")
			if err != nil {
				t.Fatal(err)
			}
			if cul.Status != string(beads.StatusOpen) || !beads.HasLabel(cul, land.LabelRework) {
				t.Fatalf("culprit %+v; the restarted worker must reopen it for rework", cul)
			}
			cs := wh.comments(t, "gt-cul")
			if len(cs) == 0 || !strings.Contains(cs[len(cs)-1], "Reverted by "+id+" ("+rec.LandedCommit+")") {
				t.Fatalf("culprit comments %q; want the revert told after the restart", cs)
			}
			if st, err := h.state.Load(); err != nil || st.Revert != nil {
				t.Fatalf("state %+v, %v; the tell finished, so none is in flight", st, err)
			}
		})
	}
}
