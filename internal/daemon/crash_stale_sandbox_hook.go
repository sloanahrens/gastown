package daemon

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/sandbox"
	"github.com/steveyegge/gastown/internal/session"
)

// staleSandboxHookTimeout bounds the one gateway question the reap asks.
const staleSandboxHookTimeout = 15 * time.Second

// reapStaleSandboxHook gives back a sandbox seat's claim on hookBead once its
// sandbox is gone and the work bead is no longer this seat's: it was handed
// back, went to another seat, or is closed. It writes no agent bead; the claim
// clear is what frees the seat. It reports whether the clear released the
// claim. A condition it cannot answer leaves the claim alone. A released claim
// on an open rejected bead also records the seat's clean cleanup status, so a
// lost rejection end does not leave the rework's resume refused (gt-gw4l9o).
func (h *patrolScanHost) reapStaleSandboxHook(rig, name, sessionName, hookBead string) bool {
	log := func(format string, args ...any) {
		h.d.logger.Printf("Stale sandbox hook of %s/%s (%s): "+format, append([]any{rig, name, hookBead}, args...)...)
	}
	issue, err := h.d.workBeads(h.d.workBeadsEnv(rig), workBeadReadTimeout).Show(hookBead)
	if err != nil {
		log("not reaped: cannot read the work bead: %v", err)
		return false
	}
	reason := handedBackReason(issue, rig, name)
	if reason == "" {
		return false
	}
	seat, ok, err := h.openshellSeat(rig, name)
	if err != nil {
		log("not reaped: %v", err)
		return false
	}
	if !ok {
		return false
	}
	if on, err := session.IsSandboxed(h.town(), sessionName); err != nil || on {
		if err != nil {
			log("not reaped: sandbox registry unreadable: %v", err)
		}
		return false
	}
	exists, err := h.sandboxStillExists(seat.gateway, sessionName)
	if err != nil {
		log("not reaped: cannot ask gateway %q about sandbox %s: %v", seat.gateway, sessionName, err)
		return false
	}
	if exists {
		return false
	}
	// The claim clear applies only while the seat's claim still names hookBead,
	// so a claim on another bead is left as it is.
	claimSeat := intent.Seat{Rig: rig, Role: constants.RolePolecat, Name: name}
	clearClaim := h.clearClaim
	if clearClaim == nil {
		clearClaim = intent.ClearClaim
	}
	released, err := clearClaim(h.town(), claimSeat, hookBead, "stale sandbox hook", h.d.clk().Now())
	if err != nil {
		log("not reaped: clearing the intent claim on %s: %v", hookBead, err)
		return false
	}
	if released {
		log("claim on %s released: the sandbox is gone and %s", hookBead, reason)
		if issue.Status != "closed" && (beads.HasLabel(issue, land.LabelRework) || beads.HasLabel(issue, land.LabelNeedsOverseer)) {
			h.recordRejectedCleanStatus(rig, name)
		}
	}
	return released
}

// handedBackReason names why the work bead no longer belongs to the seat rig/name,
// or returns "" while it still does or its status is not one the reap acts on.
// It is one function so a second caller that releases a bead reads the
// handed-back rule the way the reap does.
func handedBackReason(issue *beads.Issue, rig, name string) string {
	assignee := strings.TrimSpace(issue.Assignee)
	switch {
	case issue.Status == "closed":
		return "the work is closed"
	case assignee != "" && assignee != rig+"/polecats/"+name:
		return "the work went to another seat"
	case issue.Status == "open" && assignee == "":
		return "the work was handed back"
	default:
		return ""
	}
}

// openshellSeatInfo is the part of an openshell seat the reap reads.
type openshellSeatInfo struct{ gateway string }

// openshellSeat reports whether the polecat's recorded agent is an openshell
// seat in the town's settings, and the gateway its sandboxes live on. A polecat
// that records no agent, or an agent with no seat, is not one.
func (h *patrolScanHost) openshellSeat(rig, name string) (openshellSeatInfo, bool, error) {
	agent, err := h.recordedAgent(rig, name)
	if err != nil {
		return openshellSeatInfo{}, false, fmt.Errorf("reading the recorded agent of %s/%s: %w", rig, name, err)
	}
	return h.openshellSeatFor(agent)
}

// openshellSeatFor is openshellSeat over an agent name the caller already
// read, so a caller holding the seat's agent bead asks the settings once. An
// empty agent names no seat.
func (h *patrolScanHost) openshellSeatFor(agent string) (openshellSeatInfo, bool, error) {
	if agent == "" {
		return openshellSeatInfo{}, false, nil
	}
	ts, err := agentconfig.LoadOrCreateTownSettings(agentconfig.TownSettingsPath(h.town()))
	if err != nil {
		return openshellSeatInfo{}, false, fmt.Errorf("reading town settings: %w", err)
	}
	seats, err := agentconfig.Seats(ts, nil)
	if err != nil {
		return openshellSeatInfo{}, false, fmt.Errorf("reading polecat_pool.seats: %w", err)
	}
	for _, s := range seats {
		if s.Agent != agent {
			continue
		}
		if s.Backend != agentconfig.BackendOpenShell {
			return openshellSeatInfo{}, false, nil
		}
		return openshellSeatInfo{gateway: ts.Sandboxes[s.Sandbox].WithDefaults().Gateway}, true, nil
	}
	return openshellSeatInfo{}, false, nil
}

// sandboxStillExists asks gateway whether it has a sandbox called name.
func (h *patrolScanHost) sandboxStillExists(gateway, name string) (bool, error) {
	if h.sandboxExists != nil {
		return h.sandboxExists(gateway, name)
	}
	ctx, cancel := context.WithTimeout(h.d.ctxOrBackground(), staleSandboxHookTimeout)
	defer cancel()
	return (&sandbox.CLI{Gateway: gateway}).Exists(ctx, name)
}
