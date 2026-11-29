package daemon

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/reconcile"
)

// parkStepsAt is the fake clock both steps' parks are dated at.
var parkStepsAt = time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

// parkStepsDaemon is a daemon on a fresh town whose record holds the two step
// duties and backup, whose clock is parkStepsAt, and that holds held as the
// duties its cycle was started for.
func parkStepsDaemon(t *testing.T, held ...string) (*Daemon, string) {
	t.Helper()
	root := t.TempDir()
	obs := []reconcile.Observation{
		{Duty: config.ReconcilerDutyArchive, Verdict: reconcile.VerdictDue},
		{Duty: config.ReconcilerDutyTownState, Verdict: reconcile.VerdictDue},
		{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOK},
	}
	if err := WriteDutyState(root, parkStepsAt, obs, nil); err != nil {
		t.Fatalf("seed the duty record: %v", err)
	}
	d, _, _ := parkRememberDaemon(t, root)
	d.maint.now = func() time.Time { return parkStepsAt }
	d.holdDuties(held)
	return d, root
}

// assertRunning fails unless duty reads back not parked.
func assertRunning(t *testing.T, root, duty string) {
	t.Helper()
	if got, err := DutyParked(root, duty); err != nil || got != nil {
		t.Errorf("%s parked = %+v, %v; want running", duty, got, err)
	}
}

// TestReconcilerParkStepsFailed: a held archive duty and a held town_state duty
// are each parked for their own failed step, and another held duty is not
// (gt-xqoyx8).
func TestReconcilerParkStepsFailed(t *testing.T) {
	t.Parallel()
	d, root := parkStepsDaemon(t, config.ReconcilerDutyArchive,
		config.ReconcilerDutyTownState, config.ReconcilerDutyBackup)

	d.reconcilerParkSteps(errors.New("the archive read failed"), townStateNightlyFailed)

	archive, err := DutyParked(root, config.ReconcilerDutyArchive)
	if err != nil || archive == nil || !archive.Since.Equal(parkStepsAt) || archive.Reason != "the archive read failed" {
		t.Errorf("archive = %+v, %v; want parked at %v for the step's error", archive, err, parkStepsAt)
	}
	town, err := DutyParked(root, config.ReconcilerDutyTownState)
	if err != nil || town == nil || !town.Since.Equal(parkStepsAt) {
		t.Errorf("town_state = %+v, %v; want parked at %v", town, err, parkStepsAt)
	}
	assertRunning(t, root, config.ReconcilerDutyBackup)
}

// TestReconcilerParkStepsClean: a clean archive and a done or off town-state
// step park nothing (gt-xqoyx8).
func TestReconcilerParkStepsClean(t *testing.T) {
	t.Parallel()
	for _, town := range []townStateNightlyOutcome{townStateNightlyDone, townStateNightlyOff} {
		d, root := parkStepsDaemon(t, config.ReconcilerDutyArchive, config.ReconcilerDutyTownState)

		d.reconcilerParkSteps(nil, town)

		assertRunning(t, root, config.ReconcilerDutyArchive)
		assertRunning(t, root, config.ReconcilerDutyTownState)
	}
}

// TestReconcilerParkStepsNotHeld: a failed step parks nothing when its duty is
// not held, and the held list is unchanged (gt-xqoyx8).
func TestReconcilerParkStepsNotHeld(t *testing.T) {
	t.Parallel()
	for _, held := range [][]string{{config.ReconcilerDutyBackup}, nil} {
		d, root := parkStepsDaemon(t, held...)

		d.reconcilerParkSteps(errors.New("the archive read failed"), townStateNightlyFailed)

		assertRunning(t, root, config.ReconcilerDutyArchive)
		assertRunning(t, root, config.ReconcilerDutyTownState)
		if got := d.takeHeldDuties(); !slices.Equal(got, held) {
			t.Errorf("held duties = %v, want the unchanged %v", got, held)
		}
	}
}
