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
func lostBeadSeat(t *testing.T) (*Manager, string) {
	t.Helper()
	mgr, _, bd, added, _ := canonicalWithPolecats(t, true, "toast")
	mgr.tmux = newFakeProbe()
	agentID := mgr.agentBeadID("toast")
	bd.forgetAgent(agentID)
	p := added["toast"]
	if err := session.WriteSandboxRecord(mgr.townRoot, session.SandboxRecord{Session: mgr.sessionName("toast"), Rig: mgr.rig.Name, Polecat: "toast", Branch: p.Branch}); err != nil {
		t.Fatalf("writing the sandbox record: %v", err)
	}
	brokenWorktree(t, p)
	return mgr, agentID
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
	mgr, _ := lostBeadSeat(t)
	writeSeatRecord(t, mgr, "toast", intent.Record{TurnState: "done", CleanupStatus: "clean"})
	if err := mgr.ReclaimBrokenIdlePolecat("toast"); err != nil {
		t.Fatalf("ReclaimBrokenIdlePolecat = %v, want the reclaim to proceed", err)
	}
}

// TestReclaimMissingBeadSilentRefuses: a silent record keeps today's refusal and the directory (gt-9cglrh).
func TestReclaimMissingBeadSilentRefuses(t *testing.T) {
	t.Parallel()
	mgr, agentID := lostBeadSeat(t)
	refusedReclaim(t, mgr, "agent_bead="+agentID+" missing")
}

// seatRecordCorrupter garbles the record on the first agent-bead read it sees: once armed after the load, that read is the reclaim's own.
type seatRecordCorrupter struct {
	beads.Client
	agentID, path string
	corrupted     bool
}

func (s *seatRecordCorrupter) Show(id string) (*beads.Issue, error) {
	if id == s.agentID && !s.corrupted {
		s.corrupted = true
		if err := os.WriteFile(s.path, []byte("{not json"), 0o644); err != nil {
			return nil, err
		}
	}
	return s.Client.Show(id)
}

// TestReclaimMissingBeadUnreadableRecordRefuses: an unreadable record refuses by naming it and keeps the directory (gt-9cglrh).
func TestReclaimMissingBeadUnreadableRecordRefuses(t *testing.T) {
	t.Parallel()
	mgr, agentID := lostBeadSeat(t)
	writeSeatRecord(t, mgr, "toast", intent.Record{TurnState: "done", CleanupStatus: "clean"})
	// The load reads the record while it is still valid; only then is the record garbled, before the reclaim's own read.
	if _, err := mgr.loadFromBeads("toast", nil); err != nil {
		t.Fatalf("loadFromBeads = %v, want the seat to load before its record is garbled", err)
	}
	mgr.agentBD = &seatRecordCorrupter{Client: mgr.agentBD, agentID: agentID, path: intentSeat(mgr.rig.Name, "toast").Path(mgr.townRoot)}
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
