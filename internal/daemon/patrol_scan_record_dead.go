package daemon

import (
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/supervisor"
)

// sandboxDeadSamples returns the consecutive dead samples of the record's
// seat. A dead sample lifts the record grace (gt-svowzx); a record that cannot
// be read answers 0, which keeps the grace.
func (h *patrolScanHost) sandboxDeadSamples(rec session.SandboxRecord) int {
	read, err := intent.Read(h.town(), supervisor.IntentSeat(supervisor.SeatFor(rec.Rig, constants.RolePolecat, rec.Polecat)))
	if err != nil || read.Progress == nil {
		return 0
	}
	return read.Progress.DeadSamples
}
