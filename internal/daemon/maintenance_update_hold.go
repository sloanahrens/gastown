package daemon

import (
	"fmt"
	"strings"
	"time"
)

// updateReadHoldLimit bounds how long an unreadable update Job list holds a start.
const updateReadHoldLimit = 30 * time.Minute

// updateRunHold names the reason a maintenance cycle waits for an update Job the
// cluster still runs, or "" when none holds. A nil client runs no roll. An
// unreadable Job list holds the start with its read error until updateReadHoldLimit
// after the first failed read; past that it holds nothing and logs once that the
// start goes ahead unchecked. The pre-roll maintenance start (rollMaintenance.Start)
// takes this hold through reconcilerStartCycle and returns ErrMaintenanceDeferred;
// the roll itself is held by updateRollHold.
func (d *Daemon) updateRunHold(now time.Time) string {
	if d.updateJob == nil {
		return ""
	}
	active, err := d.activeUpdateJobs()
	if err != nil {
		unreadable := now.Sub(d.updateReadFailing.start(now))
		if unreadable < updateReadHoldLimit {
			return fmt.Sprintf("the update Jobs cannot be read: %v; not starting a maintenance cycle", err)
		}
		if d.updateReadFailing.announce() {
			d.logger.Printf("scheduled_maintenance: the update Jobs have been unreadable for %s (%v); starting the maintenance cycle unchecked", unreadable, err)
		}
		return ""
	}
	d.updateReadFailing.clear()
	if len(active) == 0 {
		return ""
	}
	return fmt.Sprintf("update Job %s is still active; not starting a maintenance cycle", strings.Join(active, ", "))
}
