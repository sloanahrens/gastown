package daemon

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

// updateReadHoldLimit bounds how long an unreadable update Job list holds a start.
const updateReadHoldLimit = 30 * time.Minute

// updateReadOutage records an outage of the update Job list read: its first and
// last failed read and whether its past-the-limit line is logged. A failed read
// more than updateReadHoldLimit after the last starts a new outage, since the
// daemon asks only when a duty is due. A mutex guards it; zero value is ready.
type updateReadOutage struct {
	mu        sync.Mutex
	since     time.Time // first failed read of the current outage; zero when none
	last      time.Time // most recent failed read of the current outage
	announced bool
}

// failed records a failed read at now and returns when its outage started and a
// func reporting whether the past-the-limit line is owed, marking it given.
func (o *updateReadOutage) failed(now time.Time) (since time.Time, announce func() bool) {
	o.mu.Lock()
	if o.since.IsZero() || now.Sub(o.last) > updateReadHoldLimit {
		o.since, o.announced = now, false
	}
	o.last = now
	since = o.since
	o.mu.Unlock()
	return since, func() bool {
		o.mu.Lock()
		defer o.mu.Unlock()
		owed := !o.announced
		o.announced = true
		return owed
	}
}

// clear forgets the outage: the Job list read succeeded.
func (o *updateReadOutage) clear() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.since, o.last, o.announced = time.Time{}, time.Time{}, false
}

// updateRunHold names the reason a maintenance cycle waits for an update Job the
// cluster still runs, or "" when none holds. A nil client runs no roll. An
// unreadable Job list holds the start with its error until updateReadHoldLimit
// after the outage's first failed read, then holds nothing and logs once per
// outage that the start goes ahead unchecked. The pre-roll maintenance start
// (rollMaintenance.Start) takes this hold through reconcilerStartCycle and
// returns ErrMaintenanceDeferred; the roll itself is held by updateRollHold.
func (d *Daemon) updateRunHold(now time.Time) string {
	reason, _ := d.updateRunHoldCause(now)
	return reason
}

// updateRunHoldCause is updateRunHold and reports whether the hold is an unreadable list.
func (d *Daemon) updateRunHoldCause(now time.Time) (reason string, readFailed bool) {
	if d.updateJob == nil {
		return "", false
	}
	active, err := d.activeUpdateJobs()
	if err != nil {
		since, announce := d.updateReadFailing.failed(now)
		unreadable := now.Sub(since)
		if unreadable < updateReadHoldLimit {
			return fmt.Sprintf("the update Jobs cannot be read: %v; not starting a maintenance cycle", err), true
		}
		if announce() {
			d.logger.Printf("scheduled_maintenance: the update Jobs have been unreadable for %s (%v); starting the maintenance cycle unchecked", unreadable, err)
		}
		return "", false
	}
	d.updateReadFailing.clear()
	if len(active) == 0 {
		return "", false
	}
	return fmt.Sprintf("update Job %s is still active; not starting a maintenance cycle", strings.Join(active, ", ")), false
}
