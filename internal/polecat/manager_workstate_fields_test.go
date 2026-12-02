package polecat

import (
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
// free seat.
func TestManagerWorkstateFieldsUnreadable(t *testing.T) {
	t.Parallel()
	mgr, _, bd, _ := workstateFieldsManager(t)
	bd.setAgent(t, mgr.agentBeadID("toast"), func(f *beads.AgentFields) { f.CleanupStatus = "clean" })
	writeSeatRecord(t, mgr, "toast", intent.Record{TurnState: "done", CleanupStatus: "clean"})
	writeUnparseable(t, sandboxPath(mgr, "toast"))
	if d := mgr.WorkstateDispositionForPolecat("toast", StateIdle, ""); d.Reusable || d.SafeToNuke {
		t.Fatalf("verdict = %s reusable=%v safe=%v blockers=%v, want an unreadable record to hold the seat", d.Verdict, d.Reusable, d.SafeToNuke, d.Blockers)
	}
}
