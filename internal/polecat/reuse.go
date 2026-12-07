package polecat

import (
	"errors"
	"fmt"

	"github.com/steveyegge/gastown/internal/agentpause"
	"github.com/steveyegge/gastown/internal/constants"
)

// ErrPolecatNeedsRecovery marks an idle-looking polecat that must not be reset
// or advertised as reusable until its preserved work is recovered or submitted.
var ErrPolecatNeedsRecovery = errors.New("polecat needs recovery before reuse")

// ErrPolecatParked marks a reuse refused because the polecat carries an
// agentpause marker (gt-0r29l). ReuseIdlePolecat wraps it together with
// ErrPolecatNeedsRecovery, so callers that only care "allocate elsewhere"
// keep working while a named sling can tell the operator to resume the park.
var ErrPolecatParked = errors.New("polecat is parked")

// ReserveForNuke parks name under the polecat lock so no sling claims it during a nuke (gt-4j4wj6).
// A non-empty refuse() reason errors and changes nothing; a missing or parked seat gets a no-op release.
func (m *Manager) ReserveForNuke(name string, refuse func() string) (release func() error, err error) {
	fl, err := m.lockPolecat(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = fl.Unlock() }()
	if !m.exists(name) {
		return func() error { return nil }, nil
	}
	// Ask before the parked check: a record that cannot be read reads as
	// parked, and a claim on a parked seat is still refused (gt-hbcl4d).
	if refuse != nil {
		if reason := refuse(); reason != "" {
			return nil, fmt.Errorf("polecat %s not reserved for nuke: %s", name, reason)
		}
	}
	if _, parked := m.parkedReuseBlocker(name); parked {
		return func() error { return nil }, nil
	}
	if err = agentpause.Pause(m.townRoot, m.rig.Name, constants.RolePolecat, name, "being nuked", "polecat-nuke", ""); err != nil {
		return nil, fmt.Errorf("parking polecat %s for nuke: %w", name, err)
	}
	return func() error {
		return agentpause.Resume(m.townRoot, m.rig.Name, constants.RolePolecat, name)
	}, nil
}

// SlotReuseInput is the shared input for deciding whether a polecat slot can be
// advertised as open and destructively reused for new work. It carries raw
// facts, not a pre-resolved IgnoreCleanupStatus — see DecideSlotReuse.
type SlotReuseInput struct {
	State                  State
	HookBead               string
	HookBeadSafe           bool
	HookBeadTerminal       bool
	HookBeadSubmitted      bool
	AgentBeadRead          bool
	CleanupStatus          CleanupStatus
	PushFailed             bool
	MRFailed               bool
	Branch                 string
	GitDirty               bool
	GitDirtyReason         string
	StashCount             int
	UnpushedCommits        int
	GitCheckFailed         bool
	GitCheckFailedReason   string
	GitStateSource         string
	ActiveMR               string
	ActiveMRBlocker        string
	ActiveMRSourceTerminal bool
	MQCheckRequired        bool
	HasSubmittableWork     bool
	MQNotRequired          bool
	AssignedBeadTerminal   bool
	MRSubmitted            bool
	MQLookupFailed         bool
}

// SlotReuseDecision explains whether a polecat can be reused and why not.
type SlotReuseDecision struct {
	Reusable bool
	Reason   string
}

// DecideSlotReuse is the single source of truth for reuse safety. It fails
// closed: unknown cleanup/git state means the slot needs recovery, not reuse.
//
// gt-hsg: this used to build a WorkstateInput directly, with callers
// resolving IgnoreCleanupStatus themselves (witness/handlers.go called
// CanIgnoreStaleCleanupStatus inline) — a fourth independent copy of the
// promotion policy the unification requires living in exactly one place.
// Routing through NewWorkstateInput closes that: callers supply raw facts,
// this function is the only place they turn into a decision.
func DecideSlotReuse(in SlotReuseInput) SlotReuseDecision {
	facts := WorkstateFacts{
		State:                  in.State,
		HookBead:               in.HookBead,
		HookBeadSafe:           in.HookBeadSafe,
		HookBeadTerminal:       in.HookBeadTerminal,
		HookBeadSubmitted:      in.HookBeadSubmitted,
		AgentBeadRead:          in.AgentBeadRead,
		CleanupStatus:          in.CleanupStatus,
		PushFailed:             in.PushFailed,
		MRFailed:               in.MRFailed,
		Branch:                 in.Branch,
		GitDirty:               in.GitDirty,
		GitDirtyReason:         in.GitDirtyReason,
		StashCount:             in.StashCount,
		UnpushedCommits:        in.UnpushedCommits,
		GitCheckFailed:         in.GitCheckFailed,
		GitCheckFailedReason:   in.GitCheckFailedReason,
		GitStateSource:         in.GitStateSource,
		ActiveMR:               in.ActiveMR,
		ActiveMRBlocker:        in.ActiveMRBlocker,
		ActiveMRSourceTerminal: in.ActiveMRSourceTerminal,
		AssignedBeadTerminal:   in.AssignedBeadTerminal,
		MQCheckRequired:        in.MQCheckRequired,
		HasSubmittableWork:     in.HasSubmittableWork,
		MQNotRequired:          in.MQNotRequired,
		MRSubmitted:            in.MRSubmitted,
		MQLookupFailed:         in.MQLookupFailed,
	}
	d := DecideWorkstate(NewWorkstateInput(facts))
	return SlotReuseDecision{Reusable: d.Reusable, Reason: d.Reason}
}
