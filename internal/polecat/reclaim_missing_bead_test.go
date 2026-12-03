package polecat

import (
	"os"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/session"
)

// lostBeadSeat is toast with its agent bead lost, its branch recorded, and its worktree broken.
func lostBeadSeat(t *testing.T) *Manager {
	t.Helper()
	mgr, _, bd, added, _ := canonicalWithPolecats(t, true, "toast")
	mgr.tmux = newFakeProbe()
	bd.forgetAgent(mgr.agentBeadID("toast"))
	writeSandboxBranch(t, mgr, added["toast"].Branch)
	brokenWorktree(t, added["toast"])
	return mgr
}

// writeSandboxBranch records branch as toast's sandbox branch, the one fact a reclaim reads from the sandbox record (gt-9cglrh).
func writeSandboxBranch(t *testing.T, m *Manager, branch string) {
	t.Helper()
	if err := session.WriteSandboxRecord(m.townRoot, session.SandboxRecord{Session: m.sessionName("toast"), Rig: m.rig.Name, Polecat: "toast", Branch: branch}); err != nil {
		t.Fatalf("writing the sandbox record: %v", err)
	}
}

// refusedReclaim asserts the reclaim refused with every want and kept the polecat directory.
func refusedReclaim(t *testing.T, m *Manager, wants ...string) {
	t.Helper()
	err := m.ReclaimBrokenIdlePolecat("toast")
	if err == nil {
		t.Fatalf("ReclaimBrokenIdlePolecat = nil, want a refusal")
	}
	for _, want := range wants {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("ReclaimBrokenIdlePolecat = %v, want %q", err, want)
		}
	}
	if _, statErr := os.Stat(m.polecatDir("toast")); statErr != nil {
		t.Fatalf("polecat dir should be preserved after the refusal: %v", statErr)
	}
}

// TestReclaimMissingBeadRecordAnswers: a lost agent bead whose record answers a clean done turn reclaims the seat (gt-9cglrh).
func TestReclaimMissingBeadRecordAnswers(t *testing.T) {
	t.Parallel()
	mgr := lostBeadSeat(t)
	writeSeatRecord(t, mgr, "toast", intent.Record{TurnState: "done", CleanupStatus: "clean"})
	if err := mgr.ReclaimBrokenIdlePolecat("toast"); err != nil {
		t.Fatalf("ReclaimBrokenIdlePolecat = %v, want the reclaim to proceed", err)
	}
	if _, err := os.Stat(mgr.polecatDir("toast")); !os.IsNotExist(err) {
		t.Fatalf("polecat dir still exists after reclaim, stat err=%v", err)
	}
}

// TestAgentBeadRetireReclaimNeedsRecord: a silent record refuses the reclaim as a seat with no facts, whatever its agent bead says (gt-9cglrh).
func TestAgentBeadRetireReclaimNeedsRecord(t *testing.T) {
	t.Parallel()
	mgr, _, bd, added, _ := canonicalWithPolecats(t, true, "toast")
	bd.setAgent(t, mgr.agentBeadID("toast"), func(f *beads.AgentFields) { f.AgentState, f.HookBead = "working", "gt-work" })
	brokenWorktree(t, added["toast"])
	refusedReclaim(t, mgr, "not safe to reclaim: seat_record is silent")
}

// TestReclaimMissingBeadUnreadableRecordRefuses: an unreadable record refuses by naming it and keeps the directory (gt-9cglrh).
func TestReclaimMissingBeadUnreadableRecordRefuses(t *testing.T) {
	t.Parallel()
	mgr := lostBeadSeat(t)
	writeUnparseable(t, intentSeat(mgr.rig.Name, "toast").Path(mgr.townRoot))
	refusedReclaim(t, mgr, "not safe to reclaim: seat_record", "malformed intent record")
}

// TestBrokenIdleReclaimAgentBlockerDoneGoneWorktree: a done seat is settled once its worktree is structurally gone; another state and a hook still refuse (gt-9cglrh).
func TestBrokenIdleReclaimAgentBlockerDoneGoneWorktree(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, hook, want string
		state            beads.AgentState
	}{
		{"done does not block", "", "", beads.AgentStateDone},
		{"done with a hook refuses", "gt-work", "hook_bead=gt-work", beads.AgentStateDone},
		{"working blocks", "", "agent_state=working", beads.AgentStateWorking},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fields := &beads.AgentFields{AgentState: string(tt.state), CleanupStatus: string(CleanupClean), Branch: "polecat/toast/gt-x"}
			if got := brokenIdleReclaimAgentBlocker(fields, tt.hook, true); got != tt.want {
				t.Fatalf("brokenIdleReclaimAgentBlocker() = %q, want %q", got, tt.want)
			}
		})
	}
}
