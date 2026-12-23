package daemon

import (
	"fmt"

	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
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
	released := h.reapStaleSandboxHook(rig, name, h.sessionName(rig, name), rec.HookBead)
	if released {
		// A released seat is dealt with, so its outbox failures end (gt-c5m8bu, gt-uq1qav).
		h.clearSeatOutboxFailures(rig, name)
	}
	return released, nil
}

// ClearReleasedClaim clears a live sandbox seat's claim on a work bead the town
// handed back or gave another seat, reporting whether it did. It asks nothing
// of the sandbox or the session; only the claim is cleared, so a seat idling on
// released work stops reading as working on it.
func (h *patrolScanHost) ClearReleasedClaim(rig, name string) (bool, error) {
	rec, err := h.AgentRecord(rig, name)
	if err != nil {
		return false, fmt.Errorf("reading the agent record: %w", err)
	}
	now := h.d.clk().Now()
	if !staleHookOfferable(rec, now) {
		return false, nil
	}
	issue, err := h.d.workBeads(h.d.workBeadsEnv(rig), workBeadReadTimeout).Show(rec.HookBead)
	if err != nil {
		return false, fmt.Errorf("reading the work bead %s: %w", rec.HookBead, err)
	}
	reason := handedBackReason(issue, rig, name)
	if reason != "the work was handed back" && reason != "the work went to another seat" {
		return false, nil
	}
	clearClaim := h.clearClaim
	if clearClaim == nil {
		clearClaim = intent.ClearClaim
	}
	seat := intent.Seat{Rig: rig, Role: constants.RolePolecat, Name: name}
	released, err := clearClaim(h.town(), seat, rec.HookBead, "released claim", now)
	if err != nil {
		return false, fmt.Errorf("clearing the intent claim on %s: %w", rec.HookBead, err)
	}
	if released && h.d.logger != nil {
		h.d.logger.Printf("Released claim of %s/%s on %s: %s", rig, name, rec.HookBead, reason)
	}
	if released {
		// A released seat is dealt with, so its outbox failures end (gt-c5m8bu, gt-uq1qav).
		h.clearSeatOutboxFailures(rig, name)
	}
	return released, nil
}

// clearSeatOutboxFailures ends both failure records of a released seat: its
// outbox-apply failure and a failed move-aside under its "#aside" key (gt-uq1qav).
func (h *patrolScanHost) clearSeatOutboxFailures(rig, name string) {
	h.d.clearOutboxApplyFailed(rig + "/" + name)
	h.d.clearOutboxApplyFailed(rig + "/" + name + "#aside")
}
