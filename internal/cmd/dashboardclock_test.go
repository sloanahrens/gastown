package cmd

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
)

// dashClockNow is the one time the clock tests poll at.
var dashClockNow = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// clockSeat polls the one gastown/nux seat with spawning fields, rec as its
// record, and an agent bead last written at beadAt (none when zero), and
// reports whether the row shows spawning.
func clockSeat(t *testing.T, rec intent.Record, recErr error, beadAt time.Time) bool {
	t.Helper()
	cache := newDashSeatCache()
	cache.now = func() time.Time { return dashClockNow }
	cache.seatRead = func(_, _, _ string, _ *beads.AgentFields) (*beads.AgentFields, error) {
		return &beads.AgentFields{AgentState: string(beads.AgentStateSpawning)}, nil
	}
	cache.clockRead = func(string, string, string) (intent.Record, error) { return rec, recErr }
	work := "[]"
	if !beadAt.IsZero() {
		work = fmt.Sprintf(`[{"id":%q,"updated_at":%q}]`, beads.PolecatBeadID("gastown", "nux"), beadAt.Format(time.RFC3339))
	}
	return recordPoll(t, cache, work).Item.Spawning
}

// TestDashboardClockSlung: a sling time inside the window gives grace with no
// agent bead, outranking the record's older last write.
func TestDashboardClockSlung(t *testing.T) {
	t.Parallel()
	if !clockSeat(t, intent.Record{SlungAt: dashClockNow.Add(-time.Minute), UpdatedAt: dashClockNow.Add(-time.Hour)}, nil, time.Time{}) {
		t.Error("no grace: want the record's sling time to count with no agent bead")
	}
}

// TestDashboardClockUpdated: a record with no sling time counts from its last
// write.
func TestDashboardClockUpdated(t *testing.T) {
	t.Parallel()
	if !clockSeat(t, intent.Record{UpdatedAt: dashClockNow.Add(-time.Minute)}, nil, time.Time{}) {
		t.Error("no grace: want the record's last write when no sling is recorded")
	}
}

// TestDashboardClockSilentRecordNoGrace: a record silent on both times gets no
// grace, even with a fresh agent bead. The seat's clock is its record's alone:
// the agent bead has no writers, so its last write is stale (agent bead
// retirement, 2026-12-01 ruling).
func TestDashboardClockSilentRecordNoGrace(t *testing.T) {
	t.Parallel()
	if clockSeat(t, intent.Record{}, nil, dashClockNow.Add(-time.Minute)) {
		t.Error("grace from a silent record's agent bead, want none")
	}
}

// TestDashboardClockError: an unreadable record gives no grace, even with a
// fresh agent bead.
func TestDashboardClockError(t *testing.T) {
	t.Parallel()
	if clockSeat(t, intent.Record{}, errors.New("malformed intent record"), dashClockNow.Add(-time.Minute)) {
		t.Error("grace past an unreadable record, want none")
	}
}
