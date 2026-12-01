package polecat

import (
	"os"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
)

// The work-state decision folds a seat's record in before classifying the
// hook (gt-r6dlhx): the record's bead decides, and survives a lost agent bead;
// a silent record keeps the bead's answer; an unreadable one holds the seat.

func TestManagerWorkstateRecordHook(t *testing.T) {
	t.Parallel()
	mgr, _, bd, _, _ := canonicalWithPolecats(t, true, "toast")
	bd.setAgent(t, mgr.agentBeadID("toast"), func(f *beads.AgentFields) { f.HookBead = "gt-agent" })
	writeSeatRecord(t, mgr, "toast", intent.Record{WorkBead: "gt-record"})
	d := mgr.WorkstateDispositionForPolecat("toast", StateIdle, "")
	if blockers := strings.Join(d.Blockers, "\n"); d.Reusable || d.SafeToNuke || !strings.Contains(blockers, "gt-record") || strings.Contains(blockers, "gt-agent") {
		t.Fatalf("verdict = %s reusable=%v safe=%v blockers = %v, want gt-record held, never gt-agent", d.Verdict, d.Reusable, d.SafeToNuke, d.Blockers)
	}
}

func TestManagerWorkstateRecordNoBead(t *testing.T) {
	t.Parallel()
	mgr, _, bd, _, _ := canonicalWithPolecats(t, true, "toast")
	bd.forgetAgent(mgr.agentBeadID("toast"))
	writeSeatRecord(t, mgr, "toast", intent.Record{WorkBead: "gt-record"})
	d := mgr.WorkstateDispositionForPolecat("toast", StateIdle, "")
	if blockers := strings.Join(d.Blockers, "\n"); !strings.Contains(blockers, "gt-record") {
		t.Fatalf("blockers = %v, want gt-record judged with no agent bead", d.Blockers)
	}
}

func TestManagerWorkstateRecordSilent(t *testing.T) {
	t.Parallel()
	mgr, _, bd, _, _ := canonicalWithPolecats(t, true, "toast")
	bd.setAgent(t, mgr.agentBeadID("toast"), func(f *beads.AgentFields) { f.HookBead = "gt-agent" })
	writeSeatRecord(t, mgr, "toast", intent.Record{LastWorkBead: "gt-last"})
	d := mgr.WorkstateDispositionForPolecat("toast", StateIdle, "")
	if blockers := strings.Join(d.Blockers, "\n"); !strings.Contains(blockers, "gt-agent") {
		t.Fatalf("blockers = %v, want a silent record to keep the agent bead's gt-agent", d.Blockers)
	}
}

func TestManagerWorkstateRecordUnreadable(t *testing.T) {
	t.Parallel()
	mgr, _, _, _, _ := canonicalWithPolecats(t, true, "toast")
	writeSeatRecord(t, mgr, "toast", intent.Record{}) // creates the record's directory
	path := intentSeat(mgr.rig.Name, "toast").Path(mgr.townRoot)
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := mgr.WorkstateDispositionForPolecat("toast", StateIdle, "")
	if d.Verdict != WorkstateVerdictNeedsRecovery || d.Reusable || d.SafeToNuke {
		t.Fatalf("verdict = %s reusable=%v safe=%v, want NEEDS_RECOVERY: an unreadable record must not read as free", d.Verdict, d.Reusable, d.SafeToNuke)
	}
}
