package daemon

import (
	"time"

	"github.com/steveyegge/gastown/internal/patrolscan"
)

// eachCutRig runs check for each rig in order, stopping before a rig once d.ctx
// is done. A nil d.ctx stops nothing, and no rigs call nothing (gt-41squ4).
func (d *Daemon) eachCutRig(rigs []string, check func(rig string)) {
	for _, rig := range rigs {
		if d.ctx != nil && d.ctx.Err() != nil {
			return
		}
		check(rig)
	}
}

// logPatrolCutReport logs a cut sweep's report (gt-ntva1l): each finding and
// error line, once, in order, under the patrol_scan prefix. The summary line
// that opens Report.Lines is skipped, so a quiet report logs nothing.
func (d *Daemon) logPatrolCutReport(report patrolscan.Report) {
	for _, line := range report.Lines()[1:] {
		d.logger.Printf("patrol_scan: %s", line)
	}
}

// patrolScanCuts sweeps every rig the patrol_scan covers through the cut
// check, so a cut seat is revived between passes; it reads no rig when the
// patrol is off or d.config is nil. The caller owns patrolScanRunning (gt-rzaxho).
func (d *Daemon) patrolScanCuts(h *patrolScanHost) {
	if !d.isPatrolActive("patrol_scan") || d.config == nil {
		return
	}
	d.sweepCuts(h, d.getPatrolRigs("patrol_scan"))
}

// triggerPatrolScanCuts runs one cut sweep and then the sandbox record pass on
// its own goroutine, under patrolScanRunning, so a cut seat is revived and an
// ended files-mode seat's result is applied between full patrol passes. It does
// nothing when the patrol is inactive or d.config is nil. A held flag skips
// both, sets patrolScanSweepOwed and logs the deferral, so the sweep runs when
// the flag is released (patrol_scan_owed.go, gt-fcc1d9). The goroutine is
// counted in patrolScanCycles (gt-pgdyvf, gt-gyyh72).
func (d *Daemon) triggerPatrolScanCuts() {
	if !d.isPatrolActive("patrol_scan") || d.config == nil {
		return
	}
	d.patrolScanCycles.Add(1)
	go func() {
		defer d.patrolScanCycles.Done()
		defer d.recoverPatrolPanic("patrol_scan_cuts")
		sweepOrOwe(&d.patrolScanRunning, &d.patrolScanSweepOwed, func() {
			h := &patrolScanHost{d: d, sandboxExists: d.sandboxExists}
			runBetweenPassSweeps(func() { d.patrolScanCuts(h) }, h.patrolScanSandboxRecords, d.clk().Now, d.logger.Printf)
		}, d.logger.Printf)
	}()
}

// patrolScanCheckDue runs one patrol_scan check that is not the boot scan: the
// full pass when startFullPass starts one, and otherwise one cut sweep, so a
// cut seat is revived between patrol passes (gt-op46n0).
func patrolScanCheckDue(startFullPass func() bool, sweepCuts func()) {
	if !startFullPass() {
		sweepCuts()
	}
}

// triggerPatrolScanCheckDue runs one patrol_scan check on the daemon's own
// triggers: the due gate starts the full pass, and a check that starts nothing
// sweeps the cuts (gt-op46n0).
func (d *Daemon) triggerPatrolScanCheckDue() {
	patrolScanCheckDue(d.triggerPatrolScanIfDue, d.triggerPatrolScanCuts)
}

// sweepCuts runs the cut check over rigs through eachCutRig and logs each
// report, so a rig that cannot be listed does not stop the next. The scanner is
// built as patrolScanSeat's. It records no patrol run: the caller guards the
// patrol, d.config and patrolScanRunning (gt-4eehyd).
func (d *Daemon) sweepCuts(h *patrolScanHost, rigs []string) {
	ledger := patrolscan.NewFileLedger(patrolscan.LedgerPath(d.config.TownRoot), 7*24*time.Hour)
	scanner := patrolscan.New(h, ledger, d.patrolScanRunOptions(h))
	d.eachCutRig(rigs, func(rig string) {
		d.logPatrolCutReport(scanner.TickCuts(rig))
	})
}
