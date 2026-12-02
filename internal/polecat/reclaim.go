package polecat

import (
	"fmt"
	"strings"

	"github.com/steveyegge/gastown/internal/beads"
)

func brokenIdleReclaimDispositionBlocker(d WorkstateDisposition) string {
	if d.Reason != "git-check-failed" {
		return fmt.Sprintf("workstate=%s reason=%s", d.Verdict, d.Reason)
	}
	if len(d.Blockers) != 1 || d.Blockers[0] != "git_state=unknown" {
		return fmt.Sprintf("workstate blockers=%s", strings.Join(d.Blockers, ","))
	}
	return ""
}

// brokenIdleReclaimAgentBlocker checks the agent bead fields, and the work
// bead the seat holds, for a reason the broken-idle polecat named by fields is
// not safe to reclaim.
//
// hookBead is the work bead the seat holds as seatWorkBead answers it from the
// seat's intent record; the caller passes it rather than leaving the check to
// read fields.HookBead, so a hook the agent bead no longer mirrors still
// blocks (gt-vlzitq). An empty hookBead is a seat holding no work.
//
// worktreeStructurallyMissing must be the caller's own
// IsStructuralWorktreeError(VerifyWorktreeExists(...)) proof for this same
// polecat, obtained before calling here (ReclaimBrokenIdlePolecat gathers it
// as its entry gate). gt-2h6: once that structural absence is proven, a
// missing/unknown cleanup_status can never become anything else — there is
// no worktree left to report on — so it must not block reclaim by itself.
// A RECORDED dirty status (has_uncommitted/has_stash/has_unpushed) still
// blocks unconditionally: that is real, historical evidence of work that is
// now unrecoverable, not an unresolvable unknown.
//
// Once that structural absence is proven, a done agent state does not block
// either: a done seat is settled (State.IsReuseEligible admits it), and with
// its worktree gone nothing local is left to lose (gt-9cglrh). Every other
// state still blocks, and the hook, MR and branch checks still refuse open or
// unlanded work. Without the proof, done blocks as it always has.
func brokenIdleReclaimAgentBlocker(fields *beads.AgentFields, hookBead string, worktreeStructurallyMissing bool) string {
	if fields == nil {
		return "agent_fields=<missing>"
	}
	if state := beads.AgentState(fields.AgentState); state != beads.AgentStateIdle {
		if state == "" {
			return "agent_state=<missing>"
		}
		if !(worktreeStructurallyMissing && state == beads.AgentStateDone) {
			return "agent_state=" + string(state)
		}
	}
	if status := CleanupStatus(fields.CleanupStatus); status != CleanupClean {
		missing := status == "" || status == CleanupUnknown
		if !(worktreeStructurallyMissing && missing) {
			if status == "" {
				return "cleanup_status=<missing>"
			}
			return "cleanup_status=" + string(status)
		}
	}
	if strings.TrimSpace(hookBead) != "" {
		return "hook_bead=" + hookBead
	}
	if strings.TrimSpace(fields.ActiveMR) != "" {
		return "active_mr=" + fields.ActiveMR
	}
	if strings.TrimSpace(fields.Branch) == "" {
		return "branch=<missing>"
	}
	return ""
}

func brokenIdleReclaimMRBlocker(branch string, mr *beads.Issue, err error) string {
	if strings.TrimSpace(branch) == "" {
		return "branch=<missing>"
	}
	if err != nil {
		return fmt.Sprintf("checking MR for branch %s: %v", branch, err)
	}
	if mr != nil {
		return fmt.Sprintf("branch %s has open MR %s status=%s", branch, mr.ID, mr.Status)
	}
	return ""
}

func (m *Manager) brokenIdleReclaimSessionBlocker(name string) string {
	if m.tmux == nil {
		return "session_state=unverified"
	}
	sessionName := m.sessionName(name)
	running, err := m.tmux.HasSession(sessionName)
	if err != nil {
		return fmt.Sprintf("session_state=lookup_error: %v", err)
	}
	if running {
		return "session_state=running"
	}
	return ""
}
