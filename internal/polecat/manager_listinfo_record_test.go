package polecat

import (
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
)

// recordListing lists the one polecat toast with rec's intent record and
// beadState on its agent bead, and returns the state the listing reports.
func recordListing(t *testing.T, rec intent.Record, beadState string) string {
	t.Helper()
	mgr, _, bd, _, _ := canonicalWithPolecats(t, true, "toast")
	mgr.tmux = newFakeProbe()
	bd.setAgent(t, mgr.agentBeadID("toast"), func(f *beads.AgentFields) { f.AgentState = beadState })
	writeSeatRecord(t, mgr, "toast", rec)
	infos, err := mgr.DetectStalePolecats(0)
	if err != nil || len(infos) != 1 {
		t.Fatalf("DetectStalePolecats = %+v, %v; want the one polecat toast", infos, err)
	}
	return infos[0].AgentState
}

// TestManagerListInfoRecordWorking: a seat slung and still running lists as
// working, though its agent bead records no state.
func TestManagerListInfoRecordWorking(t *testing.T) {
	t.Parallel()
	got := recordListing(t, intent.Record{SlungBead: "gt-work"}, "")
	if want := string(beads.AgentStateWorking); got != want {
		t.Errorf("toast agent_state = %q, want %q", got, want)
	}
}

// TestManagerListInfoRecordSilent: a record that answers nothing about the
// seat leaves the listing's state empty; the agent bead is not read (gt-8h5ktu).
func TestManagerListInfoRecordSilent(t *testing.T) {
	t.Parallel()
	if got := recordListing(t, intent.Record{Agent: "claude-sonnet"}, "stuck"); got != "" {
		t.Errorf("toast agent_state = %q, want empty", got)
	}
}

// TestManagerListInfoRecordWorkBeadOnly: a record that names only a work bead
// answers done with no turn state, so the listing reports done and the agent
// bead's awaiting-gate is ignored (gt-8h5ktu).
func TestManagerListInfoRecordWorkBeadOnly(t *testing.T) {
	t.Parallel()
	if got := recordListing(t, intent.Record{WorkBead: "gt-work"}, "awaiting-gate"); got != string(beads.AgentStateDone) {
		t.Errorf("toast agent_state = %q, want %q", got, beads.AgentStateDone)
	}
}

// TestManagerListInfoRecordUnreadable: an unreadable intent record fails the
// listing with an error and no listing, never a free seat.
func TestManagerListInfoRecordUnreadable(t *testing.T) {
	t.Parallel()
	mgr, _, _, _, _ := canonicalWithPolecats(t, true, "toast")
	mgr.tmux = newFakeProbe()
	writeUnparseable(t, intentSeat(mgr.rig.Name, "toast").Path(mgr.townRoot))
	infos, err := mgr.DetectStalePolecats(0)
	if err == nil || infos != nil {
		t.Fatalf("DetectStalePolecats = %+v, %v; want an error and no listing", infos, err)
	}
}
