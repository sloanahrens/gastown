package landworker

import (
	"github.com/steveyegge/gastown/internal/land"
)

// OnCandidateBuilt is the lander's CandidateBuilt hook: it hands the bead
// nextGateAhead names after front to GateAhead, and records it on a true
// return, counting the acceptance so a landing that re-gates the same bead is
// still seen as one that gated (gt-i1xebx, gt-9rhpfd). With GateAhead nil it
// reads nothing. It gates nothing while the worker is draining or MainRed is
// nil or reports true, and logs each such refusal once (gt-dys3rs).
func (w *Worker) OnCandidateBuilt(front land.Work, merged string) {
	if w.GateAhead == nil {
		return
	}
	if w.draining() {
		w.logf("%s: the worker is draining, so nothing is gated ahead of it", front.BeadID)
		return
	}
	if w.MainRed == nil || w.MainRed() {
		w.logf("%s: main is red or unknown, so nothing is gated ahead of it", front.BeadID)
		return
	}
	if w.passCtx == nil {
		w.logf("%s: no pass is running, so nothing is gated ahead of it", front.BeadID)
		return
	}
	next, ok := w.nextGateAhead(front, w.GateAheadMin)
	if !ok {
		return
	}
	if !w.GateAhead(w.passCtx, next, merged) {
		return
	}
	w.gatedAhead = next.BeadID
	w.gates++
	w.logf("gated %s ahead while %s lands", next.BeadID, front.BeadID)
}
