package daemon

import "github.com/steveyegge/gastown/internal/outbox"

// escalateSeatRefusal raises the escalation for the host's refusal of a seat's
// submission. origin's own refusals carry no Refusal text, so they raise nothing
// (gt-ezxl3r).
func (h *patrolScanHost) escalateSeatRefusal(beadID, actor string, tip outbox.OriginTip) error {
	if tip.Refusal == "" {
		return nil
	}
	return h.seatEndEscalate(beadID, actor, tip.Refusal)
}
