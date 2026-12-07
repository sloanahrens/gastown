package daemon

import (
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/session"
)

// submittedSeatEnd deletes the held sandbox of a seat whose hooked bead wears
// gt:ready-to-land, through deleter, and returns "" once it is deleted. Any other
// outcome keeps the sandbox and returns the reason; it changes no hook or record.
func (h *patrolScanHost) submittedSeatEnd(rec session.SandboxRecord, hook string, deleter func(townRoot string, rec session.SandboxRecord) error) string {
	issue, err := h.recoveryBeads().Show(hook)
	if err != nil {
		return "cannot read its hooked bead " + hook + ": " + err.Error()
	}
	if !beads.HasLabel(issue, land.LabelReadyToLand) {
		return "its hooked bead " + hook + " does not wear " + land.LabelReadyToLand
	}
	if deleter == nil {
		return "no sandbox deleter is linked, so its sandbox is kept"
	}
	if err := deleter(h.town(), rec); err != nil {
		return "its sandbox is not deleted: " + err.Error()
	}
	h.d.logger.Printf("sandbox seat end %s/%s: deleted its sandbox at submission, its bead %s waits to land", rec.Rig, rec.Polecat, hook)
	return ""
}
