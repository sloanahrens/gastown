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

// TestOverrunStopUsageAfterRecordRemoved: with the record removed and only the
// ledger line left, writeUsage writes the stopped seat's record from its start.
func TestOverrunStopUsageAfterRecordRemoved(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC)
	d := overrunUsageDaemon(t)
	seedOverrunUsageSeat(t, d, start)
	if err := session.RemoveSandboxRecordAt(d.config.TownRoot, session.PolecatSessionName(overrunStopPrefix, stopSeat.Polecat), func() time.Time { return start.Add(25 * time.Minute) }); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(session.SandboxTranscriptCopyDir(d.config.TownRoot, stopSeat.Rig, stopSeat.Polecat), session.SandboxTranscriptFolder(stopSeat.Rig, stopSeat.Polecat))
	writeUsageTranscript(t, filepath.Join(dir, "seat.jsonl"), start.Add(30*time.Minute), seatCallLine("run", 100, 50, 20))
	seat := stopSeat
	seat.StopBeganAt = start.Add(20 * time.Minute)
	if err := d.overrunStopSeams(overrunSeams{}).writeUsage(seat); err != nil {
		t.Fatalf("writeUsage: %v", err)
	}
	stored, err := usageattrib.ReadWork(filepath.Join(constants.TownRuntimePath(d.config.TownRoot), "usage"), stopSeat.Bead)
	if err != nil {
		t.Fatalf("reading the record: %v", err)
	}
	if rec := stored.Record; rec.Complete || rec.Bead != stopSeat.Bead || !rec.Start.Equal(start) {
		t.Errorf("record = %+v, want bead %s start %v incomplete", rec, stopSeat.Bead, start)
	}
}

// TestOverrunStopUsageCarriesStopTime: overrunStop calls writeUsage with the
// stop's saved begin time, on a first tick and a resumed stop.
func TestOverrunStopUsageCarriesStopTime(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		resume bool
	}{{"first tick", false}, {"resumed stop", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _ := newOverrunDaemon(t, false)
			f := newOverrunFake(20*time.Minute, stopSeat)
			if tc.resume {
				f.removeSandbox = func(overrunSeat) error { return errors.New("sandbox busy") }
				d.runOverrunGuard(f.seams())
				f.seats, f.calls = nil, nil
				f.removeSandbox = func(overrunSeat) error { return nil }
				f.now = f.now.Add(time.Minute)
			}
			d.runOverrunGuard(f.seams())
			if len(f.usageWrites) != 1 {
				t.Fatalf("usage writes = %d, want 1", len(f.usageWrites))
			}
			if got, want := f.usageWrites[0].StopBeganAt, overrunSlung.Add(20*time.Minute); !got.Equal(want) {
				t.Errorf("StopBeganAt = %v, want the stop's begin %v", got, want)
			}
		})
	}
}

// TestOverrunStopUsageIgnoresPredecessor: an earlier seat's ledger line ended
// before the stop is not its start, so the write is refused and recorded lost.
func TestOverrunStopUsageIgnoresPredecessor(t *testing.T) {
	t.Parallel()
	d := overrunUsageDaemon(t)
	f := newOverrunFake(20*time.Minute, stopSeat)
	stopBegan := f.now
	seedOverrunUsageSeat(t, d, stopBegan.Add(-2*time.Hour))
	if err := session.RemoveSandboxRecordAt(d.config.TownRoot, session.PolecatSessionName(overrunStopPrefix, stopSeat.Polecat), func() time.Time { return stopBegan.Add(-time.Hour) }); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(session.SandboxTranscriptCopyDir(d.config.TownRoot, stopSeat.Rig, stopSeat.Polecat), session.SandboxTranscriptFolder(stopSeat.Rig, stopSeat.Polecat))
	writeUsageTranscript(t, filepath.Join(dir, "seat.jsonl"), stopBegan.Add(10*time.Minute), seatCallLine("run", 100, 50, 20))
	seams := f.seams()
	seams.writeUsage = d.overrunStopSeams(overrunSeams{}).writeUsage
	d.runOverrunGuard(seams)
	st, err := readOverrunState(d.config.TownRoot, stopSeat.Bead)
	if err != nil {
		t.Fatal(err)
	}
	if st.UsageLost != errNoSeatStart.Error() || !st.UsageWrittenAt.IsZero() {
		t.Errorf("usage-lost = %q, written = %v; want %q and no write", st.UsageLost, st.UsageWrittenAt, errNoSeatStart)
	}
}
