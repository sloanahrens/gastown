package daemon

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/dashboard"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/usageattrib"
)

// overrunUsageDaemon is the town the wiring tests write over: a fake
// usage_records store, and the seat's pinned prefix for its sandbox record.
func overrunUsageDaemon(t *testing.T) *Daemon {
	t.Helper()
	d, _ := newOverrunDaemon(t, false)
	store := beadsfake.New()
	d.openUsageRecords = func() usageRecordStore { return store }
	reg := session.NewPrefixRegistry()
	reg.Register(overrunStopPrefix, stopSeat.Rig)
	d.prefixRegistryFn = func() *session.PrefixRegistry { return reg }
	return d
}

// seedOverrunUsageSeat writes the sandbox record that stamps the seat's start.
func seedOverrunUsageSeat(t *testing.T, d *Daemon, start time.Time) {
	t.Helper()
	rec := session.SandboxRecord{Session: session.PolecatSessionName(overrunStopPrefix, stopSeat.Polecat),
		Rig: stopSeat.Rig, Polecat: stopSeat.Polecat, Gateway: "gw1", CreatedAt: start}
	if err := session.WriteSandboxRecord(d.config.TownRoot, rec); err != nil {
		t.Fatal(err)
	}
}

// TestOverrunStopUsageWiringWritesAnIncompleteRecord: the production stop's
// usage seam writes the stopped seat's work record from its transcript copy,
// marked incomplete because the run did not finish.
func TestOverrunStopUsageWiringWritesAnIncompleteRecord(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC)
	d := overrunUsageDaemon(t)
	seedOverrunUsageSeat(t, d, start)
	dir := filepath.Join(session.SandboxTranscriptCopyDir(d.config.TownRoot, stopSeat.Rig, stopSeat.Polecat), session.SandboxTranscriptFolder(stopSeat.Rig, stopSeat.Polecat))
	writeUsageTranscript(t, filepath.Join(dir, "seat.jsonl"), start.Add(30*time.Minute), seatCallLine("run", 100, 50, 20))

	seams := d.overrunStopSeams(overrunSeams{})
	if seams.writeUsage == nil {
		t.Fatal("overrunStopSeams left writeUsage nil: the stopped seat's usage is never written")
	}
	if err := seams.writeUsage(stopSeat); err != nil {
		t.Fatalf("writeUsage: %v", err)
	}
	stored, err := usageattrib.ReadWork(filepath.Join(constants.TownRuntimePath(d.config.TownRoot), "usage"), stopSeat.Bead)
	if err != nil {
		t.Fatalf("reading the record: %v", err)
	}
	if rec := stored.Record; rec.Complete || rec.Bead != stopSeat.Bead {
		t.Errorf("record = %+v, want bead %s incomplete", rec, stopSeat.Bead)
	}
}

// TestOverrunStopUsageWiringNoTranscriptIsLost: a stopped seat with no
// transcript copy returns the reason, which the stop saves as usage-lost.
func TestOverrunStopUsageWiringNoTranscriptIsLost(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC)
	d := overrunUsageDaemon(t)
	seedOverrunUsageSeat(t, d, start)

	err := d.overrunStopSeams(overrunSeams{}).writeUsage(stopSeat)
	if !errors.Is(err, errSeatNoTranscriptCopy) {
		t.Fatalf("write error = %v, want %v", err, errSeatNoTranscriptCopy)
	}
}

// TestOverrunStopUsageWiringLandingStaysComplete: the landing's end still calls
// writeSeatUsage without the stopped mark, so its record stays complete.
func TestOverrunStopUsageWiringLandingStaysComplete(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC)
	d, _ := newOverrunDaemon(t, false)
	path := filepath.Join(t.TempDir(), "landing.jsonl")
	writeUsageTranscript(t, path, start.Add(30*time.Minute), seatCallLine("run", 100, 50, 20))
	var wrote dashboard.UsageRecord
	h := &patrolScanHost{d: d, seatUsage: seatUsageHook{
		list:  func(string, string) ([]string, error) { return []string{path}, nil },
		write: func(_ string, rec dashboard.UsageRecord, _ []string) error { wrote = rec; return nil },
	}}
	if _, _, err := h.writeSeatUsage(stopSeat.Rig, stopSeat.Polecat, sandboxSeatLanding{BeadID: stopSeat.Bead}, start, nil); err != nil {
		t.Fatalf("writeSeatUsage: %v", err)
	}
	if !wrote.Complete {
		t.Error("the landing's record is incomplete, want complete: its run finished")
	}
}
