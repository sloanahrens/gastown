package daemon

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/reconcile"
	"github.com/steveyegge/gastown/internal/update"
)

// maintenanceFlagAlarmBound is how long the maintenance flag may be held before the
// long-hold alarm wakes the overseer (collectUpdateRollHeld); the pre-roll step does not wait.
const maintenanceFlagAlarmBound = 10 * time.Minute

// rollMaintenancePoll is the sleep between polls of update.MaintenanceBeforeRoll's
// bounded loop, the only caller of Wait; the pre-roll step never sleeps.
const rollMaintenancePoll = 10 * time.Second

const rollMaintenanceFile = "roll-maintenance.json"

type rollMaintenanceRecord struct {
	Outcome string    `json:"outcome"`
	Detail  string    `json:"detail"`
	At      time.Time `json:"at"`
}

// maintenanceBeforeRoll advances the maintenance due before the pod's roll one
// step and never waits: waiting is true while the cycle it started runs, so the
// caller returns and launches the roll on a later check once the cycle ended.
// started stays set from the check that started the cycle until a step finds it
// ended, so a duty still due after a failed cycle starts no second one. Every
// outcome that ends the step is logged, recorded for the attention item
// (gt-b3dag7), kept in memory until this daemon exits so a failed record write
// still raises the item, and lets the roll launch. ctx is the daemon's, which
// New sets before Run starts (gt-k6n3iv).
func (d *Daemon) maintenanceBeforeRoll(ctx context.Context) (update.MaintenanceOutcome, bool) {
	d.rollMaintMu.Lock()
	started := !d.rollMaintStarted.IsZero()
	d.rollMaintMu.Unlock()
	out, waiting := update.MaintenanceStep(ctx, &rollMaintenance{d: d}, started)
	if waiting {
		// Only the check that starts the cycle logs and stamps it; a later check
		// that finds it still running returns quietly.
		if !started {
			d.rollMaintMu.Lock()
			d.rollMaintStarted = d.clk().Now()
			d.rollMaintMu.Unlock()
			d.logger.Printf("update: maintenance before the roll: started; the roll waits for the next check")
		}
		return out, true
	}
	d.rollMaintMu.Lock()
	d.rollMaintStarted = time.Time{}
	d.rollMaintMu.Unlock()
	d.logger.Printf("update: maintenance before the roll: %s", out.Outcome)
	d.writeRollMaintenance(out)
	d.rollMaintMu.Lock()
	d.rollMaint, d.rollMaintSet = out, true
	d.rollMaintMu.Unlock()
	return out, false
}

// writeRollMaintenance replaces the record with out; a failed write is logged, never returned.
func (d *Daemon) writeRollMaintenance(out update.MaintenanceOutcome) {
	if d.config.TownRoot == "" {
		return
	}
	rec := rollMaintenanceRecord{Outcome: out.Outcome, Detail: out.Detail, At: d.clk().Now()}
	if err := atomicfile.EnsureDirAndWriteJSONWithPerm(filepath.Join(update.Dir(d.config.TownRoot), rollMaintenanceFile), rec, 0o600); err != nil {
		d.logger.Printf("update: maintenance outcome not recorded: %v", err)
	}
}

// lastRollMaintenance returns the outcome the pre-roll step last kept, and whether one has run.
func (d *Daemon) lastRollMaintenance() (update.MaintenanceOutcome, bool) {
	d.rollMaintMu.Lock()
	defer d.rollMaintMu.Unlock()
	return d.rollMaint, d.rollMaintSet
}

// rollMaintenance is update.MaintenanceSeams over the daemon's reconciler: live while
// the patrol is active and not shadow, Due over its duties, Start writing the duty
// record then starting through reconcilerStartCycle (which declines while the town
// stands by or a cycle runs), and maintenanceGCRunning.
type rollMaintenance struct {
	d   *Daemon
	obs []reconcile.Observation // what Due judged, which Start acts on
}

// Live reports whether the reconciler may start a cycle: active and not shadow. Off,
// shadow or absent is not live, so the step reads the maintenance done, reads no duty
// and starts nothing (gt-qla74j).
func (r *rollMaintenance) Live() bool {
	return r.d.isPatrolActive("reconciler") && !r.d.reconcilerShadow()
}

// Due judges the duties now; one the pass could not read is an error, never nothing due.
func (r *rollMaintenance) Due(ctx context.Context) (bool, error) {
	r.obs = r.d.observeDuties(ctx, r.d.clk().Now())
	for _, o := range r.obs {
		if o.Verdict == reconcile.VerdictUnknown && o.Err != nil {
			return false, fmt.Errorf("%s duty: %w", o.Duty, o.Err)
		}
	}
	_, rootErr := r.d.townStateNightlyRoot()
	return len(reconcilerDueDuties(r.obs, rootErr)) > 0, nil
}

// Start writes the duty record Due judged, as the reconciler pass writes it
// before it starts, then starts the cycle for those duties; false is the daemon
// declining it.
func (r *rollMaintenance) Start(context.Context) error {
	now := r.d.clk().Now()
	var rc *config.ReconcilerConfig
	if pc := r.d.patrol(); pc != nil && pc.Patrols != nil {
		rc = pc.Patrols.Reconciler
	}
	r.d.recordDutyState(now, r.obs, dutyLimits(rc, r.obs))
	if !r.d.reconcilerStartCycle(now, r.obs) {
		return update.ErrMaintenanceDeferred
	}
	return nil
}

func (r *rollMaintenance) Running() bool { return r.d.maintenanceGCRunning.Load() }

// Wait sleeps one poll step for update.MaintenanceBeforeRoll's loop. The pre-roll
// step never calls it, so the heartbeat never sleeps here.
func (r *rollMaintenance) Wait(context.Context) { r.d.clk().Sleep(rollMaintenancePoll) }

func (r *rollMaintenance) Now() time.Time { return r.d.clk().Now() }
