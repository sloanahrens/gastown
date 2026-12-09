package daemon

import (
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/session"
)

// submittedSeatEnd deletes the held sandbox of a seat whose hooked bead wears
// gt:ready-to-land, through deleter, and returns "" once it is deleted. Any other
// outcome keeps the sandbox and returns the reason; it changes no hook or record.
//
// Once the sandbox is deleted, the seat's usage record is written for its hooked
// bead from the transcript copy the delete took before removing the sandbox, so
// a seat re-slung or kept before its bead lands still leaves that bead's usage
// (gt-uufyer). The start is read before the deleter runs, while the sandbox
// record still holds it. A write that fails is logged and never changes the
// outcome: the landing's end writes the record again when none is on disk
// (gt-2a2m56).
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
	log := func(format string, args ...any) {
		h.d.logger.Printf("sandbox seat end %s/%s: "+format, append([]any{rec.Rig, rec.Polecat}, args...)...)
	}
	// The start is read while the sandbox record is still there: the delete below
	// removes the record and the sandbox together, and the copy it takes first is
	// what the usage write reads (gt-uufyer).
	start, startErr := h.seatStartedAt(rec.Rig, rec.Polecat, time.Time{})
	if err := deleter(h.town(), rec); err != nil {
		return "its sandbox is not deleted: " + err.Error()
	}
	log("deleted its sandbox at submission, its bead %s waits to land", hook)
	written, incomplete, usageErr := h.writeSeatUsage(rec.Rig, rec.Polecat, sandboxSeatLanding{BeadID: hook}, start, startErr)
	switch {
	case usageErr != nil && written == "":
		log("its usage record for bead %s is not written: %v", hook, usageErr)
	case usageErr != nil:
		// The file is there and the row is not: the record still reads, so the
		// line names the path rather than calling the record missing.
		log("wrote its usage record %s for bead %s, but %v", written, hook, usageErr)
	case written != "" && incomplete != nil:
		log("wrote its usage record %s for bead %s, but its transcripts were not read in full: %v", written, hook, incomplete)
	case written != "":
		log("wrote its usage record %s for bead %s", written, hook)
	}
	return ""
}
