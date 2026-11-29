package daemon

import (
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/reconcile"
)

// writeUnobserved writes obs at root and returns the record the write left.
func writeUnobserved(t *testing.T, root string, at time.Time, obs []reconcile.Observation) DutyState {
	t.Helper()
	if err := WriteDutyState(root, at, obs, nil); err != nil {
		t.Fatalf("WriteDutyState = %v", err)
	}
	state, err := ReadDutyState(root)
	if err != nil {
		t.Fatalf("ReadDutyState = %v", err)
	}
	return state
}

// TestDutyStateUnobservedParkKept: a parked gc:gt survives a pass that observes
// only a duty-wide gc, unknown verdict, and the next pass that observes it again
// keeps it (gt-afqoa0).
func TestDutyStateUnobservedParkKept(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	failedAt := now.Add(-time.Minute)
	root := t.TempDir()
	seedDutyRecord(t, root, now)
	if err := ParkDuty(root, "gc:gt", failedAt, "gc failed"); err != nil {
		t.Fatalf("ParkDuty = %v", err)
	}
	state := writeUnobserved(t, root, now.Add(time.Hour),
		[]reconcile.Observation{{Duty: "gc", Verdict: reconcile.VerdictUnknown}})
	kept := state.find("gc:gt")
	if kept == nil || kept.Parked == nil || !kept.Parked.Since.Equal(failedAt) || kept.Parked.Reason != "gc failed" {
		t.Fatalf("after an unobserving pass gc:gt = %+v, want its park since %v for %q: %+v", kept, failedAt, "gc failed", state.Duties)
	}
	if kept.Verdict != reconcile.VerdictUnknown {
		t.Errorf("kept gc:gt verdict = %v, want unknown", kept.Verdict)
	}
	state = writeUnobserved(t, root, now.Add(2*time.Hour),
		[]reconcile.Observation{{Duty: "gc:gt", Verdict: reconcile.VerdictOverdue}})
	got := state.find("gc:gt")
	if got == nil || len(state.Duties) != 1 || got.Verdict != reconcile.VerdictOverdue {
		t.Fatalf("after observing gc:gt the record = %+v, want only it, overdue", state.Duties)
	}
	if got.Parked == nil || !got.Parked.Since.Equal(failedAt) || got.Parked.Reason != "gc failed" {
		t.Errorf("observed gc:gt = %+v, want its park since %v for %q", got, failedAt, "gc failed")
	}
}

// TestDutyStateUnobservedDropped: a pass drops an omitted record holding no park, never parked or released (gt-afqoa0).
func TestDutyStateUnobservedDropped(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	onlyBackup := []reconcile.Observation{{Duty: "backup", Verdict: reconcile.VerdictOK}}
	root := t.TempDir()
	seedDutyRecord(t, root, now)
	if state := writeUnobserved(t, root, now.Add(time.Hour), onlyBackup); state.find("gc:gt") != nil {
		t.Errorf("the unparked omitted gc:gt = %+v, want it dropped", state.find("gc:gt"))
	}
	seedDutyRecord(t, root, now)
	if err := ParkDuty(root, "gc:gt", now.Add(-time.Minute), "gc failed"); err != nil {
		t.Fatalf("ParkDuty = %v", err)
	}
	if err := ReleaseDuty(root, "gc:gt"); err != nil {
		t.Fatalf("ReleaseDuty = %v", err)
	}
	if state := writeUnobserved(t, root, now.Add(time.Hour), onlyBackup); state.find("gc:gt") != nil {
		t.Errorf("the released omitted gc:gt = %+v, want it dropped", state.find("gc:gt"))
	}
}
