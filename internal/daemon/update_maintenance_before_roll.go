package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/steveyegge/gastown/internal/reconcile"
	"github.com/steveyegge/gastown/internal/update"
)

// updateMaintenanceBeforeRollBound bounds the pod's pre-roll maintenance; a cycle still running then is left to the daemon.
const updateMaintenanceBeforeRollBound = 10 * time.Minute

// rollMaintenancePoll is one wait step of the step's loop on the cycle.
const rollMaintenancePoll = 10 * time.Second

// maintenanceBeforeRoll runs the maintenance due before the pod's roll, inside bound,
// logs the outcome, keeps it for the attention item (gt-b3dag7), and lets the roll
// launch on every outcome. ctx is the daemon's, which New sets before Run starts.
func (d *Daemon) maintenanceBeforeRoll(ctx context.Context, bound time.Duration) update.MaintenanceOutcome {
	out := update.MaintenanceBeforeRoll(ctx, &rollMaintenance{d: d}, bound)
	d.logger.Printf("update: maintenance before the roll: %s", out.Outcome)
	d.rollMaintMu.Lock()
	d.rollMaint, d.rollMaintSet = out, true
	d.rollMaintMu.Unlock()
	return out
}

// lastRollMaintenance returns the outcome the pre-roll step last kept, and whether one has run.
func (d *Daemon) lastRollMaintenance() (update.MaintenanceOutcome, bool) {
	d.rollMaintMu.Lock()
	defer d.rollMaintMu.Unlock()
	return d.rollMaint, d.rollMaintSet
}

// rollMaintenance is update.MaintenanceSeams over the daemon's reconciler: live while
// the patrol is active, Due over its duties, Start through reconcilerStartCycle (which
// declines in shadow, standby or while a cycle runs), and maintenanceGCRunning.
type rollMaintenance struct {
	d   *Daemon
	obs []reconcile.Observation // what Due judged, which Start acts on
}

func (r *rollMaintenance) Live() bool {
	return r.d.isPatrolActive("reconciler")
}

// Due judges the duties now; one the pass could not read is an error, never nothing due.
// A shadow patrol declines every start, so Due answers true without reading duties the
// cycle cannot act on: Start then answers deferred, so a roll that skipped maintenance
// does not read as done to the attention item.
func (r *rollMaintenance) Due(ctx context.Context) (bool, error) {
	if r.d.reconcilerShadow() {
		return true, nil
	}
	r.obs = r.d.observeDuties(ctx, r.d.clk().Now())
	for _, o := range r.obs {
		if o.Verdict == reconcile.VerdictUnknown && o.Err != nil {
			return false, fmt.Errorf("%s duty: %w", o.Duty, o.Err)
		}
	}
	_, rootErr := r.d.townStateNightlyRoot()
	return len(reconcilerDueDuties(r.obs, rootErr)) > 0, nil
}

// Start starts the cycle for the duties Due judged; false is the daemon declining it.
func (r *rollMaintenance) Start(context.Context) error {
	if !r.d.reconcilerStartCycle(r.d.clk().Now(), r.obs) {
		return update.ErrMaintenanceDeferred
	}
	return nil
}

func (r *rollMaintenance) Running() bool { return r.d.maintenanceGCRunning.Load() }

// Wait waits one poll step. The loop that calls it checks the context and the
// bound before every step, so a canceled context ends the step at its next
// check; the wait itself only sleeps.
func (r *rollMaintenance) Wait(context.Context) { r.d.clk().Sleep(rollMaintenancePoll) }

func (r *rollMaintenance) Now() time.Time { return r.d.clk().Now() }
