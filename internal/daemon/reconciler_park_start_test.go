package daemon

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/reconcile"
)

// parkStartDaemon is a live reconciler daemon on the gc fakes with a duty
// record holding the backup and archive duties, and one database to cycle over.
func parkStartDaemon(t *testing.T) (*Daemon, *bytes.Buffer, *[]string) {
	t.Helper()
	d, f, logs, seen := reconcilerStartDaemon(t, nil)
	f.sizes = map[string]gcMeasure{"hq": {mib, mib}}
	obs := []reconcile.Observation{
		{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOK},
		{Duty: config.ReconcilerDutyArchive, Verdict: reconcile.VerdictOK},
	}
	if err := WriteDutyState(d.config.TownRoot, gcTestNow, obs, nil); err != nil {
		t.Fatalf("seed the duty record: %v", err)
	}
	return d, logs, seen
}

// TestReconcilerParkStartRefusedWhileParked: a parked due duty starts no cycle,
// and another due duty still starts one.
func TestReconcilerParkStartRefusedWhileParked(t *testing.T) {
	t.Parallel()
	d, logs, seen := parkStartDaemon(t)
	if err := ParkDuty(d.config.TownRoot, config.ReconcilerDutyBackup, gcTestNow.Add(-time.Hour), "backup failed"); err != nil {
		t.Fatalf("park backup: %v", err)
	}
	backup := reconcile.Observation{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOverdue}
	archive := reconcile.Observation{Duty: config.ReconcilerDutyArchive, Verdict: reconcile.VerdictDue}

	if d.reconcilerStartCycle(gcTestNow, []reconcile.Observation{backup}) {
		t.Error("reconcilerStartCycle with only a parked duty due = true, want no cycle")
	}
	if len(*seen) != 0 {
		t.Errorf("list and dispatch calls for a parked duty = %q, want none", *seen)
	}
	if !d.reconcilerStartCycle(gcTestNow, []reconcile.Observation{backup, archive}) {
		t.Fatal("reconcilerStartCycle with another duty due = false, want a cycle")
	}
	if want := "reconciler: started the maintenance cycle: archive"; !strings.Contains(logs.String(), want) {
		t.Errorf("log = %q, want it to name the started duty %q", logs.String(), want)
	}
}

// TestReconcilerParkStartReleasedByAck: after an ack the next call starts a
// cycle for the duty.
func TestReconcilerParkStartReleasedByAck(t *testing.T) {
	t.Parallel()
	d, logs, _ := parkStartDaemon(t)
	parkAt := gcTestNow.Add(-time.Hour)
	if err := ParkDuty(d.config.TownRoot, config.ReconcilerDutyBackup, parkAt, "backup failed"); err != nil {
		t.Fatalf("park backup: %v", err)
	}
	if err := attention.Acknowledge(d.config.TownRoot, dutyFailedKey(config.ReconcilerDutyBackup), parkAt.Add(time.Minute)); err != nil {
		t.Fatalf("ack the park: %v", err)
	}

	backup := reconcile.Observation{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOverdue}
	if !d.reconcilerStartCycle(gcTestNow, []reconcile.Observation{backup}) {
		t.Fatal("reconcilerStartCycle after the ack = false, want a cycle")
	}
	if want := "reconciler: started the maintenance cycle: backup"; !strings.Contains(logs.String(), want) {
		t.Errorf("log = %q, want the started cycle to name %q", logs.String(), want)
	}
	if parked, err := DutyParked(d.config.TownRoot, config.ReconcilerDutyBackup); err != nil || parked != nil {
		t.Errorf("backup parked = %+v, %v; want it released", parked, err)
	}
}

// TestReconcilerParkStartRecordUnreadable: an unreadable duty record starts
// nothing and logs the error.
func TestReconcilerParkStartRecordUnreadable(t *testing.T) {
	t.Parallel()
	d, logs, seen := parkStartDaemon(t)
	if err := os.WriteFile(dutyStatePath(d.config.TownRoot), []byte("{not a record"), 0o644); err != nil {
		t.Fatalf("corrupt the duty record: %v", err)
	}

	backup := reconcile.Observation{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOverdue}
	if d.reconcilerStartCycle(gcTestNow, []reconcile.Observation{backup}) {
		t.Fatal("reconcilerStartCycle over an unreadable record = true, want no cycle")
	}
	if len(*seen) != 0 {
		t.Errorf("list and dispatch calls = %q, want none", *seen)
	}
	if want := "no maintenance cycle"; !strings.Contains(logs.String(), want) {
		t.Errorf("log = %q, want the start refused with %q", logs.String(), want)
	}
	if want := "duty state"; !strings.Contains(logs.String(), want) {
		t.Errorf("log = %q, want it to name the unreadable record", logs.String())
	}
}

// TestReconcilerParkStartReleaseFails: a failed release is logged and leaves
// the park standing, so the parked duty starts no cycle.
func TestReconcilerParkStartReleaseFails(t *testing.T) {
	t.Parallel()
	d, logs, seen := parkStartDaemon(t)
	key := dutyFailedKey(config.ReconcilerDutyBackup)
	if err := ParkDuty(d.config.TownRoot, config.ReconcilerDutyBackup, gcTestNow.Add(-time.Hour), "backup failed"); err != nil {
		t.Fatalf("park backup: %v", err)
	}
	// Acknowledge creates the acks directory; the corrupt file then fails the
	// release's read for every acked duty.
	if err := attention.Acknowledge(d.config.TownRoot, key, gcTestNow); err != nil {
		t.Fatalf("seed the acks file: %v", err)
	}
	if err := os.WriteFile(attention.AcksPath(d.config.TownRoot), []byte("{not acks"), 0o644); err != nil {
		t.Fatalf("corrupt the acks file: %v", err)
	}

	backup := reconcile.Observation{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOverdue}
	if d.reconcilerStartCycle(gcTestNow, []reconcile.Observation{backup}) {
		t.Fatal("reconcilerStartCycle with a failed release = true, want no cycle")
	}
	if len(*seen) != 0 {
		t.Errorf("list and dispatch calls = %q, want none", *seen)
	}
	if want := "reconciler: release acked duties"; !strings.Contains(logs.String(), want) {
		t.Errorf("log = %q, want it to name the release failure", logs.String())
	}
	if parked, err := DutyParked(d.config.TownRoot, config.ReconcilerDutyBackup); err != nil || parked == nil {
		t.Errorf("backup parked = %+v, %v; want the park standing", parked, err)
	}
}
