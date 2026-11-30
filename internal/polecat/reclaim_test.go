package polecat

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
)

func TestBrokenIdleReclaimDispositionBlocker(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		d    WorkstateDisposition
		want string
	}{
		{
			name: "only git unknown passes",
			d:    WorkstateDisposition{Verdict: WorkstateVerdictNeedsRecovery, Reason: "git-check-failed", Blockers: []string{"git_state=unknown"}},
			want: "",
		},
		{
			name: "wrong reason blocks",
			d:    WorkstateDisposition{Verdict: WorkstateVerdictNeedsRecovery, Reason: "cleanup-unknown", Blockers: []string{"cleanup_status=<missing>"}},
			want: "workstate=NEEDS_RECOVERY reason=cleanup-unknown",
		},
		{
			name: "extra blocker blocks",
			d:    WorkstateDisposition{Verdict: WorkstateVerdictNeedsRecovery, Reason: "git-check-failed", Blockers: []string{"cleanup_status=<missing>", "git_state=unknown"}},
			want: "workstate blockers=cleanup_status=<missing>,git_state=unknown",
		},
		{
			name: "missing blocker blocks",
			d:    WorkstateDisposition{Verdict: WorkstateVerdictNeedsRecovery, Reason: "git-check-failed"},
			want: "workstate blockers=",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := brokenIdleReclaimDispositionBlocker(tt.d); got != tt.want {
				t.Fatalf("brokenIdleReclaimDispositionBlocker() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestBrokenIdleReclaimMRBlocker(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		branch string
		mr     *beads.Issue
		err    error
		want   string
	}{
		{name: "no open mr passes", branch: "polecat/toast/gt-work@abc123", want: ""},
		{name: "missing branch blocks", want: "branch=<missing>"},
		{name: "lookup error blocks", branch: "polecat/toast/gt-work@abc123", err: errors.New("dolt locked"), want: "checking MR for branch polecat/toast/gt-work@abc123: dolt locked"},
		{name: "open mr blocks", branch: "polecat/toast/gt-work@abc123", mr: &beads.Issue{ID: "gt-mr", Status: "open"}, want: "branch polecat/toast/gt-work@abc123 has open MR gt-mr status=open"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := brokenIdleReclaimMRBlocker(tt.branch, tt.mr, tt.err); got != tt.want {
				t.Fatalf("brokenIdleReclaimMRBlocker() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestBrokenIdleReclaimAgentBlocker(t *testing.T) {
	t.Parallel()
	base := func() *beads.AgentFields {
		return &beads.AgentFields{
			AgentState:    string(beads.AgentStateIdle),
			CleanupStatus: string(CleanupClean),
			Branch:        "polecat/toast/gt-work@abc123",
		}
	}

	tests := []struct {
		name     string
		hookBead string
		mutate   func(*beads.AgentFields) *beads.AgentFields
		want     string
	}{
		{name: "clean idle passes", want: ""},
		{name: "nil fields block", mutate: func(*beads.AgentFields) *beads.AgentFields { return nil }, want: "agent_fields=<missing>"},
		{name: "missing agent state blocks", mutate: func(f *beads.AgentFields) *beads.AgentFields { f.AgentState = ""; return f }, want: "agent_state=<missing>"},
		{name: "done state blocks", mutate: func(f *beads.AgentFields) *beads.AgentFields { f.AgentState = string(beads.AgentStateDone); return f }, want: "agent_state=done"},
		{name: "missing cleanup blocks", mutate: func(f *beads.AgentFields) *beads.AgentFields { f.CleanupStatus = ""; return f }, want: "cleanup_status=<missing>"},
		{name: "dirty cleanup blocks", mutate: func(f *beads.AgentFields) *beads.AgentFields { f.CleanupStatus = string(CleanupUncommitted); return f }, want: "cleanup_status=has_uncommitted"},
		{name: "hook blocks", hookBead: "gt-work", want: "hook_bead=gt-work"},
		{name: "active mr blocks", mutate: func(f *beads.AgentFields) *beads.AgentFields { f.ActiveMR = "gt-mr"; return f }, want: "active_mr=gt-mr"},
		{name: "push failed does not block", mutate: func(f *beads.AgentFields) *beads.AgentFields { f.PushFailed = true; return f }, want: ""},
		{name: "mr failed does not block", mutate: func(f *beads.AgentFields) *beads.AgentFields { f.MRFailed = true; return f }, want: ""},
		{name: "missing branch blocks", mutate: func(f *beads.AgentFields) *beads.AgentFields { f.Branch = ""; return f }, want: "branch=<missing>"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fields := base()
			if tt.mutate != nil {
				fields = tt.mutate(fields)
			}
			if got := brokenIdleReclaimAgentBlocker(fields, tt.hookBead, false); got != tt.want {
				t.Fatalf("brokenIdleReclaimAgentBlocker() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestBrokenIdleReclaimAgentBlockerGoneWorktree is the gt-2h6 regression
// test: a polecat whose worktree has been structurally verified gone can
// never self-report a fresh cleanup_status again, so a missing/unknown
// status must not block reclaim once the caller has proven the worktree is
// gone. A RECORDED dirty status (e.g. has_uncommitted) is real historical
// evidence, not an unknown, and must still block even with the worktree
// gone — that data existed and is now unrecoverable.
func TestBrokenIdleReclaimAgentBlockerGoneWorktree(t *testing.T) {
	t.Parallel()
	base := func() *beads.AgentFields {
		return &beads.AgentFields{
			AgentState:    string(beads.AgentStateIdle),
			CleanupStatus: "",
			Branch:        "polecat/toast/gt-work@abc123",
		}
	}

	tests := []struct {
		name     string
		hookBead string
		mutate   func(*beads.AgentFields) *beads.AgentFields
		want     string
	}{
		{name: "missing cleanup no longer blocks once worktree is proven gone", want: ""},
		{
			name:   "unknown cleanup no longer blocks once worktree is proven gone",
			mutate: func(f *beads.AgentFields) *beads.AgentFields { f.CleanupStatus = string(CleanupUnknown); return f },
			want:   "",
		},
		{
			name:   "recorded dirty cleanup still blocks despite gone worktree",
			mutate: func(f *beads.AgentFields) *beads.AgentFields { f.CleanupStatus = string(CleanupUncommitted); return f },
			want:   "cleanup_status=has_uncommitted",
		},
		{
			name:     "hook still blocks despite gone worktree",
			hookBead: "gt-work",
			want:     "hook_bead=gt-work",
		},
		{
			name:   "active mr still blocks despite gone worktree",
			mutate: func(f *beads.AgentFields) *beads.AgentFields { f.ActiveMR = "gt-mr"; return f },
			want:   "active_mr=gt-mr",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fields := base()
			if tt.mutate != nil {
				fields = tt.mutate(fields)
			}
			if got := brokenIdleReclaimAgentBlocker(fields, tt.hookBead, true); got != tt.want {
				t.Fatalf("brokenIdleReclaimAgentBlocker() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestAgentBeadRetireReclaimWorkBead holds ReclaimBrokenIdlePolecat to taking
// the seat's work bead from its intent record: a record naming the hook blocks
// the reclaim with the same answer the agent bead's own hook_bead gives, the
// record decides when the two disagree, and a record with no work bead falls
// back to the agent bead's hook. The record-only row is red without the
// change: the reclaim used to read the agent bead alone and remove the seat.
func TestAgentBeadRetireReclaimWorkBead(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		record   *intent.Record
		hookBead string
		want     string
	}{
		{name: "a hook on the agent bead alone blocks", hookBead: "gt-work", want: "hook_bead=gt-work"},
		{name: "the record's work bead blocks with the agent bead naming no hook", record: &intent.Record{WorkBead: "gt-work"}, want: "hook_bead=gt-work"},
		{name: "an agreeing record answers the same hook", record: &intent.Record{WorkBead: "gt-work"}, hookBead: "gt-work", want: "hook_bead=gt-work"},
		{name: "the record's work bead decides over a different agent hook", record: &intent.Record{WorkBead: "gt-record"}, hookBead: "gt-agent", want: "hook_bead=gt-record"},
		{name: "a record with no work bead and no agent hook reclaims", record: &intent.Record{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			mgr, _, bd, added, _ := canonicalWithPolecats(t, true, "toast")
			mgr.tmux = newFakeProbe()
			p := added["toast"]
			bd.setAgent(t, mgr.agentBeadID("toast"), func(f *beads.AgentFields) { f.HookBead = tt.hookBead })
			if tt.record != nil {
				writeSeatRecord(t, mgr, "toast", *tt.record)
			}
			if err := os.Remove(filepath.Join(p.ClonePath, ".git")); err != nil {
				t.Fatalf("break worktree .git: %v", err)
			}
			err := mgr.ReclaimBrokenIdlePolecat("toast")
			if tt.want == "" {
				if err != nil {
					t.Fatalf("ReclaimBrokenIdlePolecat = %v, want the reclaim to proceed", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("ReclaimBrokenIdlePolecat error = %v, want %s", err, tt.want)
			}
		})
	}
}

// TestAgentBeadRetireReclaimUnreadableRecord: an intent record that exists but
// cannot be parsed refuses the reclaim, because the hook it would name cannot
// be verified, and the seat stays in place. Red without the change: no record
// read happens, so the reclaim proceeds on the agent bead alone.
func TestAgentBeadRetireReclaimUnreadableRecord(t *testing.T) {
	t.Parallel()
	mgr, _, _, added, _ := canonicalWithPolecats(t, true, "toast")
	mgr.tmux = newFakeProbe()
	p := added["toast"]
	seat := intentSeat(mgr.rig.Name, "toast")
	if err := os.MkdirAll(filepath.Dir(seat.Path(mgr.townRoot)), 0o755); err != nil {
		t.Fatalf("create intent record dir: %v", err)
	}
	if err := os.WriteFile(seat.Path(mgr.townRoot), []byte("{not json"), 0o644); err != nil {
		t.Fatalf("write malformed intent record: %v", err)
	}
	if err := os.Remove(filepath.Join(p.ClonePath, ".git")); err != nil {
		t.Fatalf("break worktree .git: %v", err)
	}
	err := mgr.ReclaimBrokenIdlePolecat("toast")
	if err == nil || !strings.Contains(err.Error(), "malformed intent record") {
		t.Fatalf("ReclaimBrokenIdlePolecat = %v, want a refusal naming the unreadable record", err)
	}
	if _, statErr := os.Stat(mgr.polecatDir("toast")); statErr != nil {
		t.Fatalf("polecat dir should be preserved after the refused reclaim: %v", statErr)
	}
}
