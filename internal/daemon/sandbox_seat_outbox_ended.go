package daemon

import (
	"strings"

	"github.com/steveyegge/gastown/internal/session"
)

// endedSeatOutboxNoBeadReason keeps an ended seat that names no bead (gt-soi3ie).
const endedSeatOutboxNoBeadReason = "the seat names no bead, so its outbox is not applied"

// applyEndedSeatOutbox copies an ended seat's outbox to the host and returns the
// reason the seat is kept, or "". The apply to beadID is added by gt-kas6b6; a
// blank beadID is refused before any copy.
func (h *patrolScanHost) applyEndedSeatOutbox(rec session.SandboxRecord, beadID string) string {
	if strings.TrimSpace(beadID) == "" {
		return endedSeatOutboxNoBeadReason
	}
	return h.copySeatOutboxFor(rec)
}
