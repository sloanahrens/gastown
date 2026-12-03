package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/testutil/seatrecord"
)

// A refusal is not a failure: the nuke did not happen, so the gate must return
// an error the exit-code mapper turns into NukeRefusedExitCode (3), and the
// human refusal text must be exactly what displaySafetyCheckBlockedTo prints —
// the same bytes this path printed before it was extracted (gt-vuiii).
func TestNukeSafetyRefusalExitsThree(t *testing.T) {
	t.Parallel()
	targets := []polecatTarget{{rigName: "gastown", polecatName: "basalt"}}
	blocked := []*SafetyCheckResult{{
		Polecat: "gastown/basalt",
		Blocked: true,
		Reasons: []string{"has 2 unpushed commit(s)", "has work on hook (gt-abc)"},
	}}
	check := func(polecatTarget) *SafetyCheckResult { return blocked[0] }

	var out bytes.Buffer
	err := nukeSafetyRefusal(&out, targets, false, false, check)
	if err == nil {
		t.Fatal("a blocked nuke returned nil, want a refusal error")
	}
	if got := exitCodeForError(err); got != NukeRefusedExitCode {
		t.Errorf("exit code = %d, want %d (NukeRefusedExitCode)", got, NukeRefusedExitCode)
	}
	if NukeRefusedExitCode == 1 {
		t.Errorf("NukeRefusedExitCode = 1, which is indistinguishable from an ordinary failure")
	}

	// The blocked-list output must be byte-identical to the canonical renderer.
	var want bytes.Buffer
	displaySafetyCheckBlockedTo(&want, blocked)
	if out.String() != want.String() {
		t.Errorf("refusal output drifted from displaySafetyCheckBlockedTo:\ngot  %q\nwant %q", out.String(), want.String())
	}
	wantErr := fmt.Sprintf("blocked: 1 polecat(s) failed nuke safety checks: %s", formatSafetyCheckBlockers(blocked))
	if err.Error() != wantErr {
		t.Errorf("refusal message = %q, want %q", err.Error(), wantErr)
	}
}

// --force and --dry-run bypass the gate: neither may consult the safety check
// or return a coding error, so both still exit 0 (gt-vuiii).
func TestNukeSafetyGateBypassedByForceAndDryRun(t *testing.T) {
	t.Parallel()
	targets := []polecatTarget{{rigName: "gastown", polecatName: "basalt"}}
	for _, tc := range []struct {
		name          string
		force, dryRun bool
	}{
		{name: "--force bypasses the gate", force: true},
		{name: "--dry-run bypasses the gate", dryRun: true},
		{name: "--force --dry-run bypasses the gate", force: true, dryRun: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			asked := 0
			check := func(polecatTarget) *SafetyCheckResult { asked++; return &SafetyCheckResult{Blocked: true} }
			var out bytes.Buffer
			if err := nukeSafetyRefusal(&out, targets, tc.force, tc.dryRun, check); err != nil {
				t.Fatalf("gate refused under %s: %v", tc.name, err)
			}
			if asked != 0 {
				t.Errorf("safety check consulted %d time(s), want 0", asked)
			}
			if out.Len() != 0 {
				t.Errorf("gate wrote %q, want nothing", out.String())
			}
		})
	}
}

// A clean pass returns nil and prints nothing, so a nuke with nothing blocked
// proceeds exactly as before.
func TestNukeSafetyGatePassesWhenNothingIsBlocked(t *testing.T) {
	t.Parallel()
	targets := []polecatTarget{{rigName: "gastown", polecatName: "basalt"}, {rigName: "gastown", polecatName: "granite"}}
	asked := 0
	check := func(polecatTarget) *SafetyCheckResult { asked++; return &SafetyCheckResult{} }
	var out bytes.Buffer
	if err := nukeSafetyRefusal(&out, targets, false, false, check); err != nil {
		t.Fatalf("gate refused a clean pass: %v", err)
	}
	if asked != len(targets) {
		t.Errorf("safety check consulted %d time(s), want %d", asked, len(targets))
	}
	if out.Len() != 0 {
		t.Errorf("gate wrote %q, want nothing", out.String())
	}
}

// Every non-refusal failure of the nuke still exits 1, so only the gate's coded
// error is read as a refusal. This is the contract the daemon relies on to map
// exit status to its verdict.
func TestNukeNonRefusalFailureExitsOne(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
	}{
		{name: "unknown polecat", err: errors.New("rig not found: nosuchrig")},
		{name: "nuke failed", err: fmt.Errorf("%d nuke(s) failed", 1)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := exitCodeForError(tc.err); got != 1 {
				t.Errorf("exit code for %v = %d, want 1", tc.err, got)
			}
		})
	}
}

// A finished seat whose record never recorded a cleanup_status (it was
// hand-slung and never ran gt done) is not blocked by that gap alone: its hook
// bead is closed, so the hook is stale, its work is terminal, and the live git
// probe is clean, so the nuke gate reads it as clear (gt-pojsio).
func TestNukeSafetyClearsAFinishedSeatWithAMissingCleanupStatus(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	r := &rig.Rig{Name: "gastown", Path: filepath.Join(town, "gastown")}
	fake := mrlessBeads{beadsfake.New()}
	writeSeatFacts(t, town, "gastown", "ember", "polecat/ember/gt-a+x", seatrecord.Fields{
		AgentState: "done", Agent: sandboxSeatAgent, LastSourceIssue: "gt-work", HookBead: "gt-work",
	})
	if _, err := fake.Create(beads.CreateOptions{ID: "gt-work", Title: "work", Priority: 2}); err != nil {
		t.Fatal(err)
	}
	closed := "closed"
	if err := fake.Update("gt-work", beads.UpdateOptions{Status: &closed}); err != nil {
		t.Fatal(err)
	}
	env := sandboxSeatEnv{
		probe: func(string, string) (polecat.LiveGitState, bool) {
			return polecat.SandboxSeatGitState("", false, nil, "gt-ember"), true
		},
		hostGitState: gatewayOnlySeat,
		remoteBranch: func(string, string) (bool, error) { return false, nil },
	}
	get := func(string) (*polecat.Polecat, error) {
		return &polecat.Polecat{Name: "ember", Branch: "polecat/ember/gt-a+x", ClonePath: filepath.Join(town, "gastown", "polecats", "ember", "gastown")}, nil
	}

	result := checkPolecatSafetyWith("gastown", "ember", r, get, fake, env)

	if result.Blocked || len(result.Reasons) != 0 {
		t.Fatalf("nuke refused a finished seat with a missing cleanup_status: blocked=%v reasons=%q", result.Blocked, strings.Join(result.Reasons, " | "))
	}
}

// A starting seat carries its hook_bead from spawn until its sling claim, so
// an open, unassigned bead under it is not a hand-back: the nuke gate keeps the
// hook blocker (gt-8aksz7). The paused state that marks a hand-back is one a
// seat record cannot hold, so that branch is pinned where the state is a plain
// string: TestNukeHookDisposition.
func TestNukeSafetyHandedBackHook(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	r := &rig.Rig{Name: "gastown", Path: filepath.Join(town, "gastown")}
	fake := mrlessBeads{beadsfake.New()}
	writeSeatFacts(t, town, "gastown", "ember", "", seatrecord.Fields{
		AgentState: "working", HookBead: "gt-work", CleanupStatus: string(polecat.CleanupClean),
	})
	// No Assignee: an open bead with no claim is what a hand-back leaves.
	if _, err := fake.Create(beads.CreateOptions{ID: "gt-work", Title: "work", Priority: 2}); err != nil {
		t.Fatal(err)
	}
	env := sandboxSeatEnv{
		probe: func(string, string) (polecat.LiveGitState, bool) { return polecat.LiveGitState{}, false },
	}
	get := func(string) (*polecat.Polecat, error) {
		return &polecat.Polecat{Name: "ember", ClonePath: filepath.Join(town, "gastown", "polecats", "ember", "gastown")}, nil
	}

	result := checkPolecatSafetyWith("gastown", "ember", r, get, fake, env)

	if !result.Blocked {
		t.Fatalf("nuke allowed a starting seat with an open unassigned hook: reasons=%q", strings.Join(result.Reasons, " | "))
	}
	if len(result.Reasons) != 1 || result.Reasons[0] != "hook_bead=gt-work status=open" {
		t.Errorf("refusal reasons = %q, want exactly [hook_bead=gt-work status=open]", strings.Join(result.Reasons, " | "))
	}
	if result.HookStale {
		t.Error("HookStale = true for a blocked hook, want false")
	}
	if result.HookBead != "gt-work" {
		t.Errorf("HookBead = %q, want gt-work", result.HookBead)
	}
}

// The same missing cleanup_status on a seat whose git state is not safe is a
// refusal, not a pass: with a terminal source and a closed hook the only thing
// standing between this seat and a nuke is the live git answer, and a sandbox
// the gateway still reports running cannot give one (gt-pojsio, om finding
// c957ede0ba41).
func TestNukeSafetyRefusesAMissingCleanupStatusWhenGitIsNotSafe(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	r := &rig.Rig{Name: "gastown", Path: filepath.Join(town, "gastown")}
	fake := mrlessBeads{beadsfake.New()}
	writeSeatFacts(t, town, "gastown", "ember", "polecat/ember/gt-a+x", seatrecord.Fields{
		AgentState: "done", Agent: sandboxSeatAgent, LastSourceIssue: "gt-work", HookBead: "gt-work",
	})
	if _, err := fake.Create(beads.CreateOptions{ID: "gt-work", Title: "work", Priority: 2}); err != nil {
		t.Fatal(err)
	}
	closed := "closed"
	if err := fake.Update("gt-work", beads.UpdateOptions{Status: &closed}); err != nil {
		t.Fatal(err)
	}
	env := sandboxSeatEnv{
		probe: func(string, string) (polecat.LiveGitState, bool) {
			// A running sandbox: its git state cannot be measured from the host.
			return polecat.SandboxSeatGitState("", true, nil, "gt-ember"), true
		},
		hostGitState: gatewayOnlySeat,
		remoteBranch: func(string, string) (bool, error) { return false, nil },
	}
	get := func(string) (*polecat.Polecat, error) {
		return &polecat.Polecat{Name: "ember", Branch: "polecat/ember/gt-a+x", ClonePath: filepath.Join(town, "gastown", "polecats", "ember", "gastown")}, nil
	}

	result := checkPolecatSafetyWith("gastown", "ember", r, get, fake, env)

	if !result.Blocked {
		t.Fatalf("nuke allowed a seat with a missing cleanup_status and unmeasured git state: reasons=%q", strings.Join(result.Reasons, " | "))
	}
	if len(result.Reasons) != 1 || result.Reasons[0] != "cleanup_status=<missing>" {
		t.Errorf("refusal reasons = %q, want exactly [cleanup_status=<missing>]", strings.Join(result.Reasons, " | "))
	}
}
