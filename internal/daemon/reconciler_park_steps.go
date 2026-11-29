package daemon

import (
	"slices"

	"github.com/steveyegge/gastown/internal/config"
)

// holdsDuty reports whether name is one of the duties the running reconciler
// cycle was started for. It reads the held list without clearing it, so a
// cycle that parks both failed duties still sees both (gt-xqoyx8).
func (d *Daemon) holdsDuty(name string) bool {
	d.unrecordedMu.Lock()
	defer d.unrecordedMu.Unlock()
	return slices.Contains(d.heldDuties, name)
}

// reconcilerParkSteps parks the duties the running reconciler cycle was started
// for whose own step failed: archive when archiveErr is not nil, for the error's
// text, and town_state when the town-state step failed. A duty the cycle does
// not hold is not parked, so a cycle the window started parks nothing. Each park
// remembers and escalates a write it cannot make (gt-xqoyx8).
func (d *Daemon) reconcilerParkSteps(archiveErr error, town townStateNightlyOutcome) {
	now := d.maintenance().now()
	if archiveErr != nil && d.holdsDuty(config.ReconcilerDutyArchive) {
		d.parkOrRemember([]string{config.ReconcilerDutyArchive}, now, archiveErr.Error())
	}
	if town == townStateNightlyFailed && d.holdsDuty(config.ReconcilerDutyTownState) {
		d.parkOrRemember([]string{config.ReconcilerDutyTownState}, now, "the town-state step failed")
	}
}
