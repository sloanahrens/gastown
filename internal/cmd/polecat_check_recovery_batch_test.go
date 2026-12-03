package cmd

import (
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/polecat"
)

// TestRecoveryBatchIdle pins the one condition that lets the batch sweep
// answer a polecat from its seat record instead of paying for the
// per-directory bd and git probes (gt-uoez5). Each false row is a seat the
// shortcut must hand to the full check.
func TestRecoveryBatchIdle(t *testing.T) {
	t.Parallel()

	fields := func(state beads.AgentState, hook string) *beads.AgentFields {
		return &beads.AgentFields{AgentState: string(state), HookBead: hook, CleanupStatus: string(polecat.CleanupClean)}
	}
	with := func(f *beads.AgentFields, mutate func(*beads.AgentFields)) *beads.AgentFields {
		mutate(f)
		return f
	}

	tests := []struct {
		name       string
		fields     *beads.AgentFields
		hasSession bool
		want       bool
	}{
		{
			name:   "done, no hook, no session",
			fields: fields(beads.AgentStateDone, ""),
			want:   true,
		},
		{
			name:   "idle, no hook, no session",
			fields: fields(beads.AgentStateIdle, ""),
			want:   true,
		},
		{
			name:       "idle with a live session",
			fields:     fields(beads.AgentStateIdle, ""),
			hasSession: true,
			want:       false,
		},
		{
			name:   "done but still hooked",
			fields: fields(beads.AgentStateDone, "gt-abc"),
			want:   false,
		},
		{
			name:   "working with no session",
			fields: fields(beads.AgentStateWorking, ""),
			want:   false,
		},
		{
			name:   "no preloaded agent bead",
			fields: nil,
			want:   false,
		},
		{
			name:   "done with uncommitted work recorded",
			fields: with(fields(beads.AgentStateDone, ""), func(f *beads.AgentFields) { f.CleanupStatus = string(polecat.CleanupUncommitted) }),
			want:   false,
		},
		{
			name:   "idle with unpushed work recorded",
			fields: with(fields(beads.AgentStateIdle, ""), func(f *beads.AgentFields) { f.CleanupStatus = string(polecat.CleanupUnpushed) }),
			want:   false,
		},
		{
			name:   "done with no cleanup status recorded",
			fields: with(fields(beads.AgentStateDone, ""), func(f *beads.AgentFields) { f.CleanupStatus = "" }),
			want:   false,
		},
		{
			name:   "done with an active merge request",
			fields: with(fields(beads.AgentStateDone, ""), func(f *beads.AgentFields) { f.ActiveMR = "gt-mr1" }),
			want:   false,
		},
		{
			name:   "done after a failed merge request",
			fields: with(fields(beads.AgentStateDone, ""), func(f *beads.AgentFields) { f.MRFailed = true }),
			want:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := recoveryBatchIdle(tt.fields, tt.hasSession); got != tt.want {
				t.Fatalf("recoveryBatchIdle(%+v, hasSession=%v) = %v, want %v", tt.fields, tt.hasSession, got, tt.want)
			}
		})
	}
}

// TestAgentBeadRetireRecoveryBatchIdleIgnoresPushFailed: a done, clean seat
// whose fields say push_failed true still clears the batch shortcut, because
// recoveryBatchIdle reads no push_failed (gt-uaid4h). Without that change the
// shortcut sends the seat to the full check and ok is false.
func TestAgentBeadRetireRecoveryBatchIdleIgnoresPushFailed(t *testing.T) {
	t.Parallel()
	fields := &beads.AgentFields{AgentState: string(beads.AgentStateDone), CleanupStatus: string(polecat.CleanupClean), PushFailed: true}
	record := func(string, string, *beads.AgentFields) (*beads.AgentFields, error) { return fields, nil }
	if _, ok := recoveryBatchRecordShortcut(polecatSessionSet{}, "gastown", "toast", &polecat.Polecat{}, record); !ok {
		t.Fatal("recoveryBatchRecordShortcut ok = false, want a done, clean seat with push_failed cleared")
	}
}

// TestIdleRecoveryStatus holds the shortcut's report to the one the full check
// gives an idle, clean polecat: safe to nuke, reusable, and counted against no
// dispatch capacity, with the idle-from-agent-bead reason (gt-uoez5).
func TestIdleRecoveryStatus(t *testing.T) {
	t.Parallel()

	p := &polecat.Polecat{Name: "toast", Branch: "polecat/toast/gt-abc"}
	status := idleRecoveryStatus("gastown", "toast", p, &beads.AgentFields{
		AgentState:    string(beads.AgentStateDone),
		CleanupStatus: string(polecat.CleanupClean),
	})

	if status.Rig != "gastown" || status.Polecat != "toast" {
		t.Errorf("status names %s/%s, want gastown/toast", status.Rig, status.Polecat)
	}
	if status.Verdict != polecat.WorkstateVerdictSafeToNuke {
		t.Errorf("verdict = %q, want %q", status.Verdict, polecat.WorkstateVerdictSafeToNuke)
	}
	if status.Reason != "idle-from-agent-bead" {
		t.Errorf("reason = %q, want idle-from-agent-bead", status.Reason)
	}
	if !status.Reusable {
		t.Error("reusable = false, want true")
	}
	if !status.SafeToNuke {
		t.Error("safe_to_nuke = false, want true")
	}
	if status.NeedsRecovery {
		t.Error("needs_recovery = true, want false")
	}
	if status.CountsTowardCapacity {
		t.Error("counts_toward_capacity = true, want false")
	}
	if status.ReuseStatus != "idle-clean" {
		t.Errorf("reuse_status = %q, want idle-clean", status.ReuseStatus)
	}
	if status.MQStatus != "not_required" {
		t.Errorf("mq_status = %q, want not_required", status.MQStatus)
	}
	if status.Branch != p.Branch {
		t.Errorf("branch = %q, want %q from the polecat", status.Branch, p.Branch)
	}

	// A polecat whose branch could not be read from its worktree still names
	// the branch its seat record recorded.
	noBranch := idleRecoveryStatus("gastown", "toast", &polecat.Polecat{Name: "toast"}, &beads.AgentFields{
		AgentState:    string(beads.AgentStateIdle),
		CleanupStatus: string(polecat.CleanupClean),
		Branch:        "polecat/toast/gt-abc",
	})
	if noBranch.Branch != "polecat/toast/gt-abc" {
		t.Errorf("branch = %q, want the agent bead's branch", noBranch.Branch)
	}
}
