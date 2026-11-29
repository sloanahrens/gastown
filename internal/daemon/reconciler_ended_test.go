package daemon

import (
	"testing"
	"time"
)

var endedAt = time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
var endedDuties = []string{"backup", "gc:gt"}

// endedCycle seeds a duty record under a temp root and holds held for a cycle there.
func endedCycle(t *testing.T, held []string) (string, *Daemon) {
	t.Helper()
	root := t.TempDir()
	seedDutyRecord(t, root, endedAt)
	d := &Daemon{config: &Config{TownRoot: root}, maint: maintenanceSeams{now: func() time.Time { return endedAt }}}
	d.holdDuties(held)
	return root, d
}

// TestReconcilerParkEndedFailed: a failed cycle parks its held duties at the failure time and holds nothing after (gt-1d9l9g).
func TestReconcilerParkEndedFailed(t *testing.T) {
	t.Parallel()
	root, d := endedCycle(t, endedDuties)
	d.reconcilerCycleEnded(maintenanceGCResult{outcome: gcOutcomeFailed, reason: "gc failed"})
	for _, duty := range endedDuties {
		got, err := DutyParked(root, duty)
		if err != nil || got == nil || !got.Since.Equal(endedAt) || got.Reason != "gc failed" {
			t.Errorf("%s parked = %+v, %v; want since %v for %q", duty, got, err, endedAt, "gc failed")
		}
	}
	if held := d.takeHeldDuties(); len(held) != 0 {
		t.Errorf("held after the cycle = %v, want empty", held)
	}
}

// TestReconcilerParkEndedOtherOutcomes: completed, deferred and interrupted cycles park nothing and hold nothing after (gt-1d9l9g).
func TestReconcilerParkEndedOtherOutcomes(t *testing.T) {
	t.Parallel()
	for _, outcome := range []maintenanceGCOutcome{gcOutcomeCompleted, gcOutcomeDeferred, gcOutcomeInterrupted} {
		t.Run(outcome.String(), func(t *testing.T) {
			t.Parallel()
			root, d := endedCycle(t, endedDuties)
			d.reconcilerCycleEnded(maintenanceGCResult{outcome: outcome, reason: "cycle ended"})
			for _, duty := range endedDuties {
				if got, err := DutyParked(root, duty); err != nil || got != nil {
					t.Errorf("%s parked = %+v, %v; want unparked", duty, got, err)
				}
			}
			if held := d.takeHeldDuties(); len(held) != 0 {
				t.Errorf("held after the cycle = %v, want empty", held)
			}
		})
	}
}

// TestReconcilerParkEndedNothingHeld: a failed cycle that held no duties parks nothing and reads no failure time (gt-1d9l9g).
func TestReconcilerParkEndedNothingHeld(t *testing.T) {
	t.Parallel()
	root, d := endedCycle(t, nil)
	d.maint.now = func() time.Time { t.Fatalf("a failed cycle holding nothing read the failure clock"); return endedAt }
	d.reconcilerCycleEnded(maintenanceGCResult{outcome: gcOutcomeFailed, reason: "gc failed"})
	for _, duty := range endedDuties {
		if got, err := DutyParked(root, duty); err != nil || got != nil {
			t.Errorf("%s parked = %+v, %v; want unparked", duty, got, err)
		}
	}
}
