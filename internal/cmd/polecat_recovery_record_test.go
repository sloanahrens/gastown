package cmd

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/polecat"
)

// TestPolecatRecoveryRecord: a seat recorded only in its intent record is
// judged with the record's cleanup status and work bead (gt-y45njq).
func TestPolecatRecoveryRecord(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	r := rigWithBareRepo(t, town)
	if _, err := intent.Update(town, intent.Seat{Rig: "gastown", Role: "polecat", Name: "ember"}, func(rec *intent.Record) error {
		rec.TurnState, rec.CleanupStatus = "done", string(polecat.CleanupUnpushed)
		rec.WorkBead, rec.LastWorkBead = "gt-work", "gt-work"
		return nil
	}); err != nil {
		t.Fatalf("writing the intent record: %v", err)
	}
	env := sandboxSeatEnv{
		probe: func(string, string) (polecat.LiveGitState, bool) {
			return polecat.SandboxSeatGitState("", false, nil, "gt-ember"), true
		},
		hostGitState: gatewayOnlySeat,
	}
	p := &polecat.Polecat{Name: "ember", State: polecat.StateDone}
	status := checkRecoveryForPolecatWith(env, mrlessBeads{beadsfake.New()}, r, "gastown", "ember", p, false)
	if status.CleanupStatus != polecat.CleanupUnpushed {
		t.Errorf("cleanup status = %q, want the record's unpushed (verdict %s, blockers %v)", status.CleanupStatus, status.Verdict, status.Blockers)
	}
	if status.Issue != "gt-work" {
		t.Errorf("issue = %q, want the record's work bead (verdict %s)", status.Issue, status.Verdict)
	}
}

// TestPolecatRecoveryRecordUnreadable: an unreadable intent record blocks the
// seat instead of reading as safe to nuke (gt-y45njq).
func TestPolecatRecoveryRecordUnreadable(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	r := rigWithBareRepo(t, town)
	readErr := errors.New("the record cannot be parsed")
	env := sandboxSeatEnv{seatFields: func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error) { return nil, readErr }}
	p := &polecat.Polecat{Name: "ember", State: polecat.StateDone}
	status := checkRecoveryForPolecatWith(env, mrlessBeads{beadsfake.New()}, r, "gastown", "ember", p, false)
	if status.SafeToNuke || !status.NeedsRecovery {
		t.Errorf("an unreadable record is safe_to_nuke=%v needs_recovery=%v, want a refusal", status.SafeToNuke, status.NeedsRecovery)
	}
	if want := "seat_record lookup_error: " + readErr.Error(); !strings.HasPrefix(status.Reason, want) {
		t.Errorf("reason = %q, want it to start %q", status.Reason, want)
	}
}

// TestAgentBeadRetireRecoveryFullPinSilent: with no agent bead and an intent
// record that answers nothing, the full check has no seat fields and probes the
// worktree, so dropping the agent bead read leaves a silent-record seat judged
// by git as it is today (gt-4wqqpw).
func TestAgentBeadRetireRecoveryFullPinSilent(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	r := rigWithBareRepo(t, town)
	silent := func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error) { return nil, nil }
	// The host clone is gone, so the probe fails closed instead of measuring
	// whatever directory the test binary runs in.
	clonePath := filepath.Join(town, "gastown", "polecats", "ember", "gastown")
	p := &polecat.Polecat{Name: "ember", State: polecat.StateDone, Branch: "polecat/ember/gt-a+x", ClonePath: clonePath}

	status := checkRecoveryForPolecatWith(sandboxSeatEnv{seatFields: silent}, mrlessBeads{beadsfake.New()}, r, "gastown", "ember", p, false)

	if status.ActiveMR != "" {
		t.Errorf("active MR = %q, want none: a silent record gives the check no fields", status.ActiveMR)
	}
	if status.CleanupStatus != polecat.CleanupUnknown {
		t.Errorf("cleanup status = %q, want %q: no record answered", status.CleanupStatus, polecat.CleanupUnknown)
	}
	if status.GitStateSource != polecat.GitStateSourceUnknown || !strings.Contains(status.GitStateReason, clonePath) {
		t.Errorf("git state source = %q reason = %q, want the worktree %q probed and its failure named", status.GitStateSource, status.GitStateReason, clonePath)
	}
}

// TestAgentBeadRetireRecoveryFullPinRecord: a seat with no agent bead, whose
// intent record answers the facts its agent bead held, gets the workstate
// verdict those facts name, with no agent bead read (gt-grblcq).
func TestAgentBeadRetireRecoveryFullPinRecord(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		facts       beads.AgentFields
		wantVerdict string
		wantSafe    bool
		wantBlocker string
	}{
		{
			name:        "done clean seat",
			facts:       beads.AgentFields{AgentState: "done", CleanupStatus: string(polecat.CleanupClean)},
			wantVerdict: polecat.WorkstateVerdictSafeToNuke,
			wantSafe:    true,
		},
		{
			name:        "done unpushed seat",
			facts:       beads.AgentFields{AgentState: "done", CleanupStatus: string(polecat.CleanupUnpushed)},
			wantVerdict: polecat.WorkstateVerdictSafeToNuke,
			wantSafe:    true,
		},
		{
			name:        "working seat holding its bead",
			facts:       beads.AgentFields{AgentState: "working", HookBead: "gt-work", CleanupStatus: string(polecat.CleanupClean)},
			wantVerdict: polecat.WorkstateVerdictNeedsRecovery,
			wantBlocker: "has work on hook (gt-work)",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			r := rigWithBareRepo(t, town)
			record := func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error) {
				f := tt.facts
				return &f, nil
			}
			env := sandboxSeatEnv{
				probe: func(string, string) (polecat.LiveGitState, bool) {
					return polecat.SandboxSeatGitState("", false, nil, "gt-ember"), true
				},
				hostGitState: gatewayOnlySeat,
				remoteBranch: func(_, _ string) (bool, error) { return false, nil },
				seatFields:   record,
			}
			p := &polecat.Polecat{Name: "ember", State: polecat.StateDone}

			status := checkRecoveryForPolecatWith(env, mrlessBeads{beadsfake.New()}, r, "gastown", "ember", p, false)

			if status.Verdict != tt.wantVerdict || status.SafeToNuke != tt.wantSafe {
				t.Errorf("verdict = %s safe_to_nuke=%v, want %s safe_to_nuke=%v (blockers %v)",
					status.Verdict, status.SafeToNuke, tt.wantVerdict, tt.wantSafe, status.Blockers)
			}
			if tt.wantBlocker != "" && !strings.Contains(strings.Join(status.Blockers, "; "), tt.wantBlocker) {
				t.Errorf("blockers = %v, want one containing %q", status.Blockers, tt.wantBlocker)
			}
		})
	}
}

// TestAgentBeadRetireRecoveryFullHookFromRecord: a seat whose record answers
// takes its hook bead from the record's hook_bead, with no agent bead present
// and with one whose HookBead column is stale. The column is no longer written,
// so it must not override the record (ruling 2026-12-01). Only the stale-column
// row goes red on main: with no agent bead, main already reads the record hook.
func TestAgentBeadRetireRecoveryFullHookFromRecord(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		agentHook string
	}{
		{name: "no agent bead"},
		{name: "agent bead with a stale hook column", agentHook: "gt-stale-column"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			r := rigWithBareRepo(t, town)
			bd := mrlessBeads{beadsfake.New()}
			bd.Seed(beads.Issue{ID: "gt-record-hook", Title: "gt-record-hook", Type: "task", Status: "open"})
			if tt.agentHook != "" {
				id := polecatBeadIDForRig(r, "gastown", "ember")
				bd.Seed(beads.Issue{ID: id, Title: id, Type: "agent", HookBead: tt.agentHook,
					Description: beads.FormatAgentDescription(id, &beads.AgentFields{AgentState: "working"})})
			}
			record := func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error) {
				return &beads.AgentFields{AgentState: "working", HookBead: "gt-record-hook", CleanupStatus: string(polecat.CleanupClean)}, nil
			}
			// The host clone is gone, so the git read fails closed instead of
			// measuring whatever directory the test binary runs in.
			clonePath := filepath.Join(town, "gastown", "polecats", "ember", "gastown")
			p := &polecat.Polecat{Name: "ember", State: polecat.StateDone, Branch: "polecat/ember/gt-a+x", ClonePath: clonePath}

			status := checkRecoveryForPolecatWith(sandboxSeatEnv{seatFields: record}, bd, r, "gastown", "ember", p, false)

			blockers := strings.Join(status.Blockers, "\n")
			if !strings.Contains(blockers, "gt-record-hook") {
				t.Errorf("blockers %v do not name the record's hook bead gt-record-hook", status.Blockers)
			}
			if strings.Contains(blockers, "gt-stale-column") {
				t.Errorf("blockers %v name the agent bead's stale hook column gt-stale-column, which the record overrides", status.Blockers)
			}
		})
	}
}

// TestAgentBeadRetireRecoveryFullSilentIgnoresBead: a seat whose intent record
// is silent gets the same full check-recovery verdict whether or not a live
// agent bead exists for it. The bead's hook and cleanup fields would change the
// verdict if the full check read them, so equal verdicts pin that it reads
// neither (gt-9sputx; gt-ntvu2y stopped the full check reading the agent bead).
func TestAgentBeadRetireRecoveryFullSilentIgnoresBead(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	r := rigWithBareRepo(t, town)
	silent := func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error) { return nil, nil }
	// The host clone is gone, so the probe fails closed instead of measuring
	// whatever directory the test binary runs in.
	clonePath := filepath.Join(town, "gastown", "polecats", "ember", "gastown")
	p := &polecat.Polecat{Name: "ember", State: polecat.StateDone, Branch: "polecat/ember/gt-a+x", ClonePath: clonePath}
	env := sandboxSeatEnv{seatFields: silent}

	noBead := checkRecoveryForPolecatWith(env, mrlessBeads{beadsfake.New()}, r, "gastown", "ember", p, false)

	withBead := mrlessBeads{beadsfake.New()}
	id := polecatBeadIDForRig(r, "gastown", "ember")
	withBead.Seed(beads.Issue{ID: id, Title: id, Type: "agent", HookBead: "gt-work",
		Description: beads.FormatAgentDescription(id, &beads.AgentFields{AgentState: "working", HookBead: "gt-work", CleanupStatus: string(polecat.CleanupUnpushed)})})
	agentBead := checkRecoveryForPolecatWith(env, withBead, r, "gastown", "ember", p, false)

	if agentBead.Verdict != noBead.Verdict || agentBead.SafeToNuke != noBead.SafeToNuke {
		t.Errorf("silent record with an agent bead (hook gt-work, cleanup unpushed) gave verdict %s safe_to_nuke=%v, want the no-bead verdict %s safe_to_nuke=%v (agent-bead blockers %v)",
			agentBead.Verdict, agentBead.SafeToNuke, noBead.Verdict, noBead.SafeToNuke, agentBead.Blockers)
	}
}
