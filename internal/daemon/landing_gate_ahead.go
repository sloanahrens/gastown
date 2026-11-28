package daemon

import (
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/landworker"
)

// wireGateAhead gives a rig the gate_ahead switch lists the depth-2 train: the
// Lander gets a slot and the Worker's OnCandidateBuilt as its CandidateBuilt,
// and the Worker gets the Lander's GateAhead, the configured minimum, and a
// MainRed read from the rig's red-main record. A rig not listed keeps the
// Lander and Worker exactly as built (gt-cy4tbe).
func (d *Daemon) wireGateAhead(rig string, cfg *config.LandingWorkerConfig, l *land.Lander, w *landworker.Worker) {
	on, minReady := cfg.GateAheadFor(rig)
	if !on {
		return
	}
	l.Ahead2 = &land.AheadSlot{}
	l.CandidateBuilt = w.OnCandidateBuilt
	w.GateAhead = l.GateAhead
	w.GateAheadMin = minReady
	w.MainRed = gateAheadRedCheck(rig, d.redHoldMainState, d.redHoldRevertOpen, d.logger.Printf)
	d.logger.Printf("landing_worker: %s: gate-ahead on (min_ready %d)", rig, minReady)
}

// gateAheadSlot returns the slot a rig's worker gates ahead in, so the landing
// loop can close it at a stop or a drain. It is nil when the switch is off or
// the Lander is not one the daemon built; closing a nil slot does nothing.
func gateAheadSlot(w *landworker.Worker) *land.AheadSlot {
	l, ok := w.Lander.(*land.Lander)
	if !ok {
		return nil
	}
	return l.Ahead2
}
