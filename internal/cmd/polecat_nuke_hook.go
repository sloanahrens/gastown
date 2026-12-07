package cmd

import (
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/polecat"
)

// nukeHookDisposition is the nuke gate's reading of a seat's hook_bead: the
// classifyHookBeadRef disposition, except that a bead another seat or crew bird
// now holds and a handed-back hook (handedBackHook) on a paused seat answer
// Safe. A failed lookup is never overridden, so the classifier's blocker stands.
func nukeHookDisposition(bd issueShower, hookBead, agentState, seatAddress string) polecat.HookBeadDisposition {
	if bd == nil {
		_, disposition := classifyHookBeadRef(nil, hookBead)
		return disposition
	}
	rec := &showRecorder{inner: bd}
	issue, disposition := classifyHookBeadRef(rec, hookBead)
	if rec.err != nil {
		return disposition
	}
	// A readable bead the classifier blocks whose assignment moved to another
	// holder is not work this seat holds, so the nuke destroys nothing of this
	// seat's (gt-yu895w). An unassigned bead keeps the classifier's answer, and
	// so does this seat's own address. A spawning seat keeps its blocker: sling
	// writes that state before the session is up.
	movedAway := issue != nil && issue.Assignee != "" && issue.Assignee != seatAddress
	if !disposition.Safe && movedAway && !beads.AgentState(agentState).IsSpawning() {
		return polecat.HookBeadDisposition{Safe: true}
	}
	if !handedBackHook(agentState, issue) {
		return disposition
	}
	return polecat.HookBeadDisposition{Safe: true}
}

// showRecorder keeps the error of the lookup it forwards. classifyHookBeadRef
// returns the resolved issue beside the disposition and drops the error, so a
// caller that must not clear on a failed read needs it here.
type showRecorder struct {
	inner issueShower
	err   error
}

func (r *showRecorder) Show(issueID string) (*beads.Issue, error) {
	issue, err := r.inner.Show(issueID)
	r.err = err
	return issue, err
}
