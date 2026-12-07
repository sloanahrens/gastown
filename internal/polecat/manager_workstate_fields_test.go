package polecat

import (
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/session"
)

// workstateFieldsManager is a canonical clean rig with toast and a host-seat
// probe a caller may override.
func workstateFieldsManager(t *testing.T) (*Manager, *Polecat, *polecatDB, *world) {
	t.Helper()
	mgr, _, bd, added, w := canonicalWithPolecats(t, true, "toast")
	mgr.sandboxSeat = func(string, string) (LiveGitState, bool) { return LiveGitState{}, false }
	return mgr, added["toast"], bd, w
}

// TestManagerWorkstateFieldsRecord: a seat recorded only in the intent and
// sandbox records is judged by its recorded cleanup status and branch, not the
// agent bead's (gt-mmmycx).
func TestManagerWorkstateFieldsRecord(t *testing.T) {
	t.Parallel()
	mgr, p, bd, w := workstateFieldsManager(t)
	bd.forgetAgent(mgr.agentBeadID("toast"))
	w.Commit(t, p.ClonePath, p.Branch, "only the sandbox pushed this", map[string]string{"stale.txt": "x\n"})
	if err := w.repo(p.ClonePath).Push("origin", p.Branch, false); err != nil {
		t.Fatalf("push %s: %v", p.Branch, err)
	}
	w.checkout(t, p.ClonePath)
	writeSeatRecord(t, mgr, "toast", intent.Record{TurnState: "done", CleanupStatus: "clean"})
	if err := session.WriteSandboxRecord(mgr.townRoot, session.SandboxRecord{Session: mgr.sessionName("toast"), Rig: mgr.rig.Name, Polecat: "toast", Branch: p.Branch}); err != nil {
		t.Fatalf("writing the sandbox record: %v", err)
	}
	mgr.sandboxSeat = func(string, string) (LiveGitState, bool) { return SandboxSeatGitState("", false, nil, "sb"), true }
	d := mgr.WorkstateDispositionForPolecat("toast", StateIdle, "")
	if !d.Reusable || !d.SafeToNuke {
		t.Fatalf("verdict = %s reusable=%v safe=%v blockers=%v, want the record's cleanup status to clear the seat", d.Verdict, d.Reusable, d.SafeToNuke, d.Blockers)
	}
	if d.ReuseStatus != "idle-preserved" {
		t.Fatalf("reuse_status = %q, want the sandbox record's branch judged as preserved", d.ReuseStatus)
	}
}

// TestManagerWorkstateFieldsUnreadable: an unreadable sandbox record is never a
// free seat. The hold comes from the failed fields read (GitCheckFailed), so the
// blocker is the unknown git state, not the agent bead's clean status.
func TestManagerWorkstateFieldsUnreadable(t *testing.T) {
	t.Parallel()
	mgr, _, bd, _ := workstateFieldsManager(t)
	bd.setAgent(t, mgr.agentBeadID("toast"), func(f *beads.AgentFields) { f.CleanupStatus = "clean" })
	writeSeatRecord(t, mgr, "toast", intent.Record{TurnState: "done", CleanupStatus: "clean"})
	writeUnparseable(t, sandboxPath(mgr, "toast"))
	d := mgr.WorkstateDispositionForPolecat("toast", StateIdle, "")
	if blockers := strings.Join(d.Blockers, "\n"); d.Reusable || d.SafeToNuke || !strings.Contains(blockers, "git_state=unknown") {
		t.Fatalf("verdict = %s reusable=%v safe=%v blockers=%v, want an unreadable record to hold the seat on git_state=unknown", d.Verdict, d.Reusable, d.SafeToNuke, d.Blockers)
	}
}

// TestManagerWorkstateFieldsLastWorkBead: a record whose last work bead cannot be
// shown holds the seat with mq-lookup-failed. The reuse fixtures seed that bead
// so they do not trip this refusal (gt-mmmycx).
func TestManagerWorkstateFieldsLastWorkBead(t *testing.T) {
	t.Parallel()
	mgr, _, _, _ := workstateFieldsManager(t)
	writeSeatRecord(t, mgr, "toast", intent.Record{TurnState: "done", CleanupStatus: "clean", LastWorkBead: "gt-gone"})
	if d := mgr.WorkstateDispositionForPolecat("toast", StateIdle, ""); d.Reusable || d.Reason != "mq-lookup-failed" {
		t.Fatalf("verdict = %s reusable=%v reason=%q blockers=%v, want a last work bead that cannot be shown to hold the seat with mq-lookup-failed", d.Verdict, d.Reusable, d.Reason, d.Blockers)
	}
}

// workstateFieldsSandbox answers a gone sandbox for the recorded agent only.
func workstateFieldsSandbox(recorded string) func(string, string) (LiveGitState, bool) {
	return func(agent, _ string) (LiveGitState, bool) {
		if agent != "" && agent == recorded {
			return SandboxSeatGitState("", false, nil, "sb"), true
		}
		return LiveGitState{}, false
	}
}

// pushSandboxWork pushes a commit only the sandbox made, then checks the clone back out.
func pushSandboxWork(t *testing.T, w *world, p *Polecat) {
	t.Helper()
	w.Commit(t, p.ClonePath, p.Branch, "only the sandbox pushed this", map[string]string{"stale.txt": "x\n"})
	if err := w.repo(p.ClonePath).Push("origin", p.Branch, false); err != nil {
		t.Fatalf("push %s: %v", p.Branch, err)
	}
	w.checkout(t, p.ClonePath)
}

func writeSandboxBranch(t *testing.T, mgr *Manager, branch string) {
	t.Helper()
	if err := session.WriteSandboxRecord(mgr.townRoot, session.SandboxRecord{Session: mgr.sessionName("toast"), Rig: mgr.rig.Name, Polecat: "toast", Branch: branch}); err != nil {
		t.Fatalf("writing the sandbox record: %v", err)
	}
}

// TestManagerWorkstateFieldsSilentAgent: a silent record naming its agent judges
// the seat as that agent's sandbox seat, so pushed work with the sandbox gone is
// reusable; main holds it on mq-not-submitted (gt-lj5zue).
func TestManagerWorkstateFieldsSilentAgent(t *testing.T) {
	t.Parallel()
	mgr, p, bd, w := workstateFieldsManager(t)
	bd.forgetAgent(mgr.agentBeadID("toast"))
	pushSandboxWork(t, w, p)
	writeSeatRecord(t, mgr, "toast", intent.Record{Agent: "sb", CleanupStatus: "clean"})
	writeSandboxBranch(t, mgr, p.Branch)
	mgr.sandboxSeat = workstateFieldsSandbox("sb")
	if d := mgr.WorkstateDispositionForPolecat("toast", StateIdle, ""); !d.Reusable || !d.SafeToNuke {
		t.Fatalf("verdict = %s reusable=%v safe=%v reason=%q blockers=%v, want the silent record's agent to judge the seat as its sandbox seat", d.Verdict, d.Reusable, d.SafeToNuke, d.Reason, d.Blockers)
	}
}

// TestManagerWorkstateFieldsSilentNoAgent: no agent keeps the host verdict.
func TestManagerWorkstateFieldsSilentNoAgent(t *testing.T) {
	t.Parallel()
	mgr, p, bd, w := workstateFieldsManager(t)
	bd.forgetAgent(mgr.agentBeadID("toast"))
	pushSandboxWork(t, w, p)
	writeSeatRecord(t, mgr, "toast", intent.Record{CleanupStatus: "clean"})
	writeSandboxBranch(t, mgr, p.Branch)
	mgr.sandboxSeat = workstateFieldsSandbox("sb")
	if d := mgr.WorkstateDispositionForPolecat("toast", StateIdle, ""); d.Reusable || d.Reason != "mq-not-submitted" {
		t.Fatalf("verdict = %s reusable=%v reason=%q blockers=%v, want a record with no agent to keep the host verdict mq-not-submitted", d.Verdict, d.Reusable, d.Reason, d.Blockers)
	}
}

// TestManagerWorkstateFieldsSilentUnreadableSandbox: the same pushed work as the
// reusable case, held only by the unreadable sandbox record (gt-lj5zue).
func TestManagerWorkstateFieldsSilentUnreadableSandbox(t *testing.T) {
	t.Parallel()
	mgr, p, bd, w := workstateFieldsManager(t)
	bd.forgetAgent(mgr.agentBeadID("toast"))
	pushSandboxWork(t, w, p)
	writeSeatRecord(t, mgr, "toast", intent.Record{Agent: "sb", CleanupStatus: "clean"})
	writeUnparseable(t, sandboxPath(mgr, "toast"))
	mgr.sandboxSeat = workstateFieldsSandbox("sb")
	if d := mgr.WorkstateDispositionForPolecat("toast", StateIdle, ""); d.Reusable || d.SafeToNuke {
		t.Fatalf("verdict = %s reusable=%v safe=%v blockers=%v, want an unreadable sandbox record to hold the silent seat", d.Verdict, d.Reusable, d.SafeToNuke, d.Blockers)
	}
}
