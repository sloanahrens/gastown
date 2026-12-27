package daemon

import (
	"fmt"
	"strings"
	"time"
)

// updateRunHold names the reason a maintenance cycle waits for an update Job the
// cluster still runs, or "" when none holds. A nil client runs no roll; a failed
// read is logged and holds nothing, so the cycle starts as it does without this.
// The pre-roll maintenance start (rollMaintenance.Start) takes this hold through
// reconcilerStartCycle and returns ErrMaintenanceDeferred; the roll itself is
// held by updateRollHold.
func (d *Daemon) updateRunHold(now time.Time) string {
	if d.updateJob == nil {
		return ""
	}
	active, err := d.activeUpdateJobs()
	if err != nil {
		d.flagHeldLog.logAs(d.logger.Printf, "update_run_hold_read", err.Error(),
			fmt.Sprintf("scheduled_maintenance: the update Jobs cannot be read: %v; starting the maintenance cycle", err))
		return ""
	}
	d.flagHeldLog.forget("update_run_hold_read")
	if len(active) == 0 {
		return ""
	}
	return fmt.Sprintf("update Job %s is still active; not starting a maintenance cycle", strings.Join(active, ", "))
}
