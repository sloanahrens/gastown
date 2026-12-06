package daemon

import (
	"github.com/steveyegge/gastown/internal/session"
)

// youngSeatEnded reports whether a young sandbox record's seat has ended, so the
// record walk may judge it inside sandboxRecordGrace instead of skipping it
// (gt-yv3ny4). It answers true only when the sandbox's ended marker is set: an
// unset marker and a marker the gateway cannot answer both answer false, so an
// unknown answer never lifts the grace, and the error is logged naming it.
func (h *patrolScanHost) youngSeatEnded(name string, rec session.SandboxRecord) bool {
	ended, err := h.sandboxEndedMarkerSet(rec.Gateway, name)
	if err != nil {
		h.d.logger.Printf("patrol_scan: sandbox record %s kept under its grace: cannot ask its ended marker: %v", name, err)
		return false
	}
	return ended
}
