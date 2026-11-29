package daemon

import (
	"fmt"

	"github.com/steveyegge/gastown/internal/patrolscan"
)

var _ patrolscan.StaleHookEnv = (*patrolScanHost)(nil)

// ClearStaleHook clears polecat's stale agent-bead hook when staleHookOfferable
// offers it to the clear, reporting whether it did; an unreadable record is an error.
func (h *patrolScanHost) ClearStaleHook(rig, name string) (bool, error) {
	rec, err := h.AgentRecord(rig, name)
	if err != nil {
		return false, fmt.Errorf("reading the agent record: %w", err)
	}
	if !staleHookOfferable(rec, h.d.clk().Now()) {
		return false, nil
	}
	return h.reapStaleSandboxHook(rig, name, h.sessionName(rig, name), rec.HookBead), nil
}
