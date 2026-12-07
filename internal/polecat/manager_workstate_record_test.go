package polecat

import (
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
)

// The work-state decision folds a seat's record in before classifying the
// hook (gt-r6dlhx): the record's bead decides. A silent record is a seat with
// no facts (agent bead retirement, 2026-12-01), and an unreadable one holds
// the seat.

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
	blockers := strings.Join(d.Blockers, "\n")
	if d.Reusable || d.SafeToNuke || strings.Contains(blockers, "gt-agent") {
		t.Fatalf("verdict = %s reusable=%v safe=%v blockers = %v, want a silent record to ignore the agent bead's gt-agent and hold the seat", d.Verdict, d.Reusable, d.SafeToNuke, d.Blockers)
	}
}

// TestAgentBeadRetireWorkstateInputRecordOnly: a silent record beside a clean
// agent bead is a seat with no facts, so the work-state input reads
// CleanupUnknown with AgentBeadRead false — IgnoreCleanupStatus, which the
// agentBeadRead hatch would grant on a live-clean probe, stays false (agent
// bead retirement, 2026-12-01).
func TestAgentBeadRetireWorkstateInputRecordOnly(t *testing.T) {
	t.Parallel()
	mgr, _, bd, _, _ := canonicalWithPolecats(t, true, "toast")
	bd.setAgent(t, mgr.agentBeadID("toast"), func(f *beads.AgentFields) { f.CleanupStatus = "clean" })

	in := mgr.workstateInputForPolecat("toast", StateIdle, "")
	if in.CleanupStatus != CleanupUnknown {
		t.Fatalf("CleanupStatus = %q, want %q for a silent record beside a clean bead", in.CleanupStatus, CleanupUnknown)
	}
	if in.IgnoreCleanupStatus {
		t.Fatal("IgnoreCleanupStatus = true, want false: a silent record is a seat with no facts")
	}
}

func TestManagerWorkstateRecordUnreadable(t *testing.T) {
	t.Parallel()
	mgr, _, _, _, _ := canonicalWithPolecats(t, true, "toast")
	seat := intentSeat(mgr.rig.Name, "toast")
	writeUnparseable(t, seat.Path(mgr.townRoot))
	d := mgr.WorkstateDispositionForPolecat("toast", StateIdle, "")
	if d.Verdict != WorkstateVerdictNeedsRecovery || d.Reusable || d.SafeToNuke {
		t.Fatalf("verdict = %s reusable=%v safe=%v, want NEEDS_RECOVERY: an unreadable record must not read as free", d.Verdict, d.Reusable, d.SafeToNuke)
	}
}

// TestManagerWorkstateRecordReuse drives the reuse gate itself: a settled seat
// whose record still names its finished work bead is reusable only while that
// bead is closed; an open one holds it (gt-r6dlhx).
func TestManagerWorkstateRecordReuse(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		status string
		held   bool
	}{
		{name: "a closed work bead frees the seat", status: "closed"},
		{name: "an open work bead holds the seat", status: "open", held: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			mgr, _, bd, _, _ := canonicalWithPolecats(t, true, "toast")
			bd.Seed(beads.Issue{ID: "gt-old", Title: "old work", Status: tt.status})
			bd.Seed(beads.Issue{ID: "gt-done", Title: "done work", Status: "closed"})
			writeSeatRecord(t, mgr, "toast", intent.Record{Agent: "sbx-haiku", WorkBead: "gt-old", LastWorkBead: "gt-done"})
			_, err := mgr.ReuseIdlePolecat("toast", AddOptions{HookBead: "gt-next", Agent: "sbx-flash"})
			if !tt.held {
				if err != nil {
					t.Fatalf("ReuseIdlePolecat on a closed work bead: %v", err)
				}
				return
			}
			if !errors.Is(err, ErrPolecatNeedsRecovery) || !strings.Contains(err.Error(), "hook-still-set") {
				t.Fatalf("ReuseIdlePolecat on an open work bead = %v, want a hook-still-set refusal", err)
			}
		})
	}
}

// TestManagerWorkstateRecordAgentReadFails: the bead at the seat's agent id is
// not an agent bead, but the record names the hook, so the reuse gate holds the
// seat on it. The bead itself is no longer read (agent bead retirement, 2026-12-01).
func TestManagerWorkstateRecordAgentReadFails(t *testing.T) {
	t.Parallel()
	mgr, _, bd, _, _ := canonicalWithPolecats(t, true, "toast")
	// A non-agent bead at the agent bead's id: Show succeeds, and reading the
	// agent fields from it fails, the read-error path rather than a missing bead.
	bd.Seed(beads.Issue{ID: mgr.agentBeadID("toast"), Title: "not an agent", Type: "task"})
	bd.Seed(beads.Issue{ID: "gt-record", Title: "record work", Status: "open"})
	writeSeatRecord(t, mgr, "toast", intent.Record{WorkBead: "gt-record"})
	_, err := mgr.ReuseIdlePolecat("toast", AddOptions{HookBead: "gt-next", Agent: "sbx-flash"})
	if !errors.Is(err, ErrPolecatNeedsRecovery) || !strings.Contains(err.Error(), "hook-still-set") {
		t.Fatalf("ReuseIdlePolecat with a failed agent bead read = %v, want a hook-still-set refusal from the record's work", err)
	}
}

// TestManagerWorkstateRecordSubmittedNoBead: with no agent bead, the record
// still names work submitted for landing, so the hook disposition and landing
// lookup run on it and the seat reads SUBMITTED rather than free (gt-r6dlhx).
func TestManagerWorkstateRecordSubmittedNoBead(t *testing.T) {
	t.Parallel()
	mgr, _, bd, _, _ := canonicalWithPolecats(t, true, "toast")
	bd.forgetAgent(mgr.agentBeadID("toast"))
	bd.Seed(beads.Issue{ID: "gt-sub", Title: "submitted work", Status: "hooked", Labels: []string{"gt:ready-to-land"}})
	writeSeatRecord(t, mgr, "toast", intent.Record{WorkBead: "gt-sub"})
	d := mgr.WorkstateDispositionForPolecat("toast", StateIdle, "")
	if d.Verdict != WorkstateVerdictSubmitted {
		t.Fatalf("verdict = %s blockers = %v, want SUBMITTED: a submitted record bead must read as landing work with no agent bead", d.Verdict, d.Blockers)
	}
}

// TestSilentRecordCleanupStatus: a silent record (no turn, sling or work bead)
// still carries the cleanup_status its last run recorded, so the work-state
// input reads it instead of cleanup-unknown (gt-mtjo0h). The record is the
// one the daemon leaves: agent and cleanup_status, nothing else, and the agent
// bead is gone, so only the record can answer.
func TestSilentRecordCleanupStatus(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		status string
		want   CleanupStatus
	}{
		{name: "a clean status reads clean", status: "clean", want: CleanupClean},
		{name: "a dirty status reads as recorded", status: "has_unpushed", want: CleanupUnpushed},
		{name: "an empty status stays unknown", status: "", want: CleanupUnknown},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			mgr, _, bd, _, _ := canonicalWithPolecats(t, true, "toast")
			bd.forgetAgent(mgr.agentBeadID("toast"))
			writeSeatRecord(t, mgr, "toast", intent.Record{Agent: "sbx-haiku", CleanupStatus: tt.status})
			in := mgr.workstateInputForPolecat("toast", StateIdle, "")
			if in.CleanupStatus != tt.want {
				t.Fatalf("CleanupStatus = %q, want %q: a silent record's recorded status is its last run's", in.CleanupStatus, tt.want)
			}
			if in.HookBead != "" {
				t.Fatalf("HookBead = %q, want no hook from a silent record", in.HookBead)
			}
		})
	}
}

// TestSilentRecordReuseDecision writes the record the way a rejected seat's end
// does: it records the slung bead, releases the claim, then records a clean
// status. The reuse gate must read that status and answer reusable, so the
// rework can take the seat (gt-mtjo0h).
func TestSilentRecordReuseDecision(t *testing.T) {
	t.Parallel()
	mgr, _, bd, _, _ := canonicalWithPolecats(t, true, "toast")
	bd.forgetAgent(mgr.agentBeadID("toast"))
	seat := intentSeat(mgr.rig.Name, "toast")
	if err := intent.RecordSlungBead(mgr.townRoot, seat, "gt-rejected", "toast", testEpoch); err != nil {
		t.Fatalf("RecordSlungBead: %v", err)
	}
	if cleared, err := intent.ClearClaim(mgr.townRoot, seat, "gt-rejected", "toast", testEpoch); err != nil || !cleared {
		t.Fatalf("ClearClaim = %v, %v, want the claim released", cleared, err)
	}
	if err := intent.SetCleanupStatus(mgr.townRoot, seat, "clean", "toast", testEpoch); err != nil {
		t.Fatalf("SetCleanupStatus: %v", err)
	}
	if decision := mgr.reuseDecisionForPolecat("toast", StateIdle); !decision.Reusable {
		t.Fatalf("reusable = false (%s), want reusable: the reuse gate must read the clean status a rejected seat's record keeps", decision.Reason)
	}
}
