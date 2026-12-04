package daemon

import (
	"strings"

	"github.com/steveyegge/gastown/internal/session"
)

// endedSeatOutboxNoBeadReason keeps an ended seat that names no bead (gt-soi3ie).
const endedSeatOutboxNoBeadReason = "the seat names no bead, so its outbox is not applied"

// applyEndedSeatOutbox copies an ended seat's outbox to the host, then applies the
// copy to beadID, and returns the reason the seat is kept, or "". A blank beadID
// is refused before any copy, and a copy that fails is kept without an apply.
func (h *patrolScanHost) applyEndedSeatOutbox(rec session.SandboxRecord, beadID string) string {
	if strings.TrimSpace(beadID) == "" {
		return endedSeatOutboxNoBeadReason
	}
	if reason := h.copySeatOutboxFor(rec); reason != "" {
		return reason
	}
	return h.applySeatOutbox(rec.Rig, rec.Polecat, beadID)
}
