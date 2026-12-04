package daemon

import (
	"errors"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/session"
)

// landedTurnHost is a host on town whose clock reads now, with no rig prefix,
// so the seat reaches its record by rig, role and name alone.
func landedTurnHost(t *testing.T, town string, now time.Time) (*patrolScanHost, intent.Seat) {
	t.Helper()
	d := &Daemon{config: &Config{TownRoot: town}, clock: clockwork.NewFakeClockAt(now)}
	d.prefixRegistryFn = func() *session.PrefixRegistry { return session.NewPrefixRegistry() }
	return &patrolScanHost{d: d}, intent.Seat{Rig: "gastown", Role: "polecat", Name: "furiosa"}
}

// TestPatrolScanLandedTurnSeam pins the injected write: the method calls it with
// the town, the seat, the bead and the clock, and returns its error unchanged.
func TestPatrolScanLandedTurnSeam(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 4, 21, 0, 0, 0, time.UTC)
	h, seat := landedTurnHost(t, t.TempDir(), now)
	want := errors.New("recording the landed turn: no space left on device")
	var gotTown, gotBead string
	var gotSeat intent.Seat
	var gotNow time.Time
	h.landedTurnEnd = func(townRoot string, s intent.Seat, beadID string, at time.Time) error {
		gotTown, gotSeat, gotBead, gotNow = townRoot, s, beadID, at
		return want
	}
	if err := h.recordLandedTurn("gastown", "furiosa", "gt-abc"); err != want {
		t.Fatalf("recordLandedTurn = %v, want %v", err, want)
	}
	if gotTown != h.town() || gotSeat != seat || gotBead != "gt-abc" || !gotNow.Equal(now) {
		t.Errorf("seam got (%q, %+v, %q, %v), want (%q, %+v, gt-abc, %v)", gotTown, gotSeat, gotBead, gotNow, h.town(), seat, now)
	}
}

// TestPatrolScanLandedTurnDefault pins the nil seam: the method writes the
// landed seat's done turn through recordLandedTurnEnd.
func TestPatrolScanLandedTurnDefault(t *testing.T) {
	t.Parallel()
	slung := time.Date(2026, 12, 4, 20, 0, 0, 0, time.UTC)
	now := slung.Add(time.Hour)
	town := t.TempDir()
	h, seat := landedTurnHost(t, town, now)
	if err := intent.RecordSlungBead(town, seat, "gt-abc", "gt sling", slung); err != nil {
		t.Fatalf("seed the slung bead: %v", err)
	}
	if err := h.recordLandedTurn("gastown", "furiosa", "gt-abc"); err != nil {
		t.Fatalf("recordLandedTurn = %v, want nil", err)
	}
	rec, err := intent.Read(town, seat)
	if err != nil {
		t.Fatalf("read the record: %v", err)
	}
	if rec.TurnState != "done" || rec.ExitType != "COMPLETED" || rec.CleanupStatus != "clean" || rec.LastWorkBead != "gt-abc" || !rec.TurnEndedAt.Equal(now) {
		t.Errorf("turn = %q/%q/%q/%q at %v, want done/COMPLETED/clean/gt-abc at %v", rec.TurnState, rec.ExitType, rec.CleanupStatus, rec.LastWorkBead, rec.TurnEndedAt, now)
	}
}
