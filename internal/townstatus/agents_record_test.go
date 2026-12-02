package townstatus

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/seatfacts"
)

// recordRig writes myrig's routes under townRoot and returns the rig plus the
// agent-bead ids of its polecat alpha and crew max.
func recordRig(t *testing.T, townRoot string, polecats []string) (*rig.Rig, string, string) {
	t.Helper()
	writeTestRoutes(t, townRoot, []beads.Route{{Prefix: "mr-", Path: "myrig/mayor/rig"}})
	prefix := beads.GetPrefixForRig(townRoot, "myrig")
	return &rig.Rig{Name: "myrig", Path: filepath.Join(townRoot, "myrig"), Polecats: polecats},
		beads.PolecatBeadIDWithPrefix(prefix, "myrig", "alpha"),
		beads.CrewBeadIDWithPrefix(prefix, "myrig", "max")
}

// discoverRecordAgents discovers r's agents with read standing in for each
// seat's intent record.
func discoverRecordAgents(t *testing.T, r *rig.Rig, crews []string, agentBeads, hookBeads map[string]*beads.Issue, read func(string, intent.Seat) (seatfacts.Facts, error)) []AgentRuntime {
	t.Helper()
	return discoverRigAgentsWith(testRegistry(), map[string]bool{}, r, crews, agentBeads, hookBeads, nil, true, read)
}

// TestAgentsRecordRecord: the record's hook and state win over an agent bead
// that still says idle with no hook, and the notification level stays the bead's.
func TestAgentsRecordRecord(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	r, alphaID, _ := recordRig(t, townRoot, []string{"alpha"})
	hooks := map[string]*beads.Issue{"mr-hook-1": {ID: "mr-hook-1", Title: "Pinned"}}
	agentBeads := map[string]*beads.Issue{alphaID: {ID: alphaID, AgentState: "idle", Description: "notification_level: muted"}}
	var gotSeat intent.Seat
	read := func(_ string, s intent.Seat) (seatfacts.Facts, error) {
		gotSeat = s
		return seatfacts.Facts{SlungBead: "mr-hook-1"}, nil
	}
	a := discoverRecordAgents(t, r, nil, agentBeads, hooks, read)[0]
	if want := (intent.Seat{Rig: "myrig", Role: constants.RolePolecat, Name: "alpha"}); gotSeat != want {
		t.Fatalf("read seat = %+v, want %+v", gotSeat, want)
	}
	if a.State != "working" || a.HookBead != "mr-hook-1" || !a.HasWork || a.WorkTitle != "Pinned" {
		t.Fatalf("agent = %+v, want working on mr-hook-1 (Pinned) from the record", a)
	}
	if a.NotificationLevel != "muted" {
		t.Errorf("notification level = %q, want %q from the agent bead", a.NotificationLevel, "muted")
	}
}

// TestAgentsRecordSilent: a record that answers nothing keeps the agent bead's
// hook and state.
func TestAgentsRecordSilent(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	r, alphaID, _ := recordRig(t, townRoot, []string{"alpha"})
	hooks := map[string]*beads.Issue{"mr-hook-2": {ID: "mr-hook-2", Title: "Bead work"}}
	agentBeads := map[string]*beads.Issue{alphaID: {ID: alphaID, AgentState: "running", HookBead: "mr-hook-2"}}
	read := func(string, intent.Seat) (seatfacts.Facts, error) { return seatfacts.Facts{}, nil }
	a := discoverRecordAgents(t, r, nil, agentBeads, hooks, read)[0]
	if a.State != "running" || a.HookBead != "mr-hook-2" || !a.HasWork || a.WorkTitle != "Bead work" {
		t.Fatalf("agent = %+v, want running on mr-hook-2 (Bead work) from the agent bead", a)
	}
}

// TestAgentsRecordUnreadable: an unreadable record shows the seat unknown with
// no work, never the bead's stand-in. TestTownStatusHookRecordUnreadable
// asserts the same error reaches the status, so this test does not repeat it.
func TestAgentsRecordUnreadable(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	r, alphaID, _ := recordRig(t, townRoot, []string{"alpha"})
	hooks := map[string]*beads.Issue{"mr-bead-hook": {ID: "mr-bead-hook", Title: "Bead work"}}
	agentBeads := map[string]*beads.Issue{alphaID: {ID: alphaID, AgentState: "working", HookBead: "mr-bead-hook"}}
	read := func(string, intent.Seat) (seatfacts.Facts, error) {
		return seatfacts.Facts{TurnState: "working", WorkBead: "mr-record"}, errors.New("record damaged")
	}
	a := discoverRecordAgents(t, r, nil, agentBeads, hooks, read)[0]
	if a.State != "unknown" || a.HasWork || a.HookBead != "" || a.WorkTitle != "" {
		t.Fatalf("agent = %+v, want unknown with no work on an unreadable record", a)
	}
}

// TestAgentsRecordInvalidHook: a record whose work bead is not shaped like a
// bead id is not work; the agent bead's answer stands, as for a silent record.
func TestAgentsRecordInvalidHook(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	r, alphaID, _ := recordRig(t, townRoot, []string{"alpha"})
	hooks := map[string]*beads.Issue{"mr-bead-hook": {ID: "mr-bead-hook", Title: "Bead work"}}
	agentBeads := map[string]*beads.Issue{alphaID: {ID: alphaID, AgentState: "running", HookBead: "mr-bead-hook"}}
	read := func(string, intent.Seat) (seatfacts.Facts, error) {
		return seatfacts.Facts{TurnState: "working", WorkBead: "gt-hook --force"}, nil
	}
	a := discoverRecordAgents(t, r, nil, agentBeads, hooks, read)[0]
	if a.State != "running" || a.HookBead != "mr-bead-hook" || !a.HasWork || a.WorkTitle != "Bead work" {
		t.Fatalf("agent = %+v, want the agent bead's running on mr-bead-hook, not the unshaped record hook", a)
	}
}

// TestAgentsRecordOtherRole: a crew bead is unchanged by a record, which is
// never read for it.
func TestAgentsRecordOtherRole(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	r, _, crewID := recordRig(t, townRoot, nil)
	hooks := map[string]*beads.Issue{"mr-crew-hook": {ID: "mr-crew-hook", Title: "Crew work"}}
	agentBeads := map[string]*beads.Issue{crewID: {ID: crewID, AgentState: "running", HookBead: "mr-crew-hook"}}
	read := func(_ string, s intent.Seat) (seatfacts.Facts, error) {
		t.Errorf("read the record for %v, want a non-polecat role left alone", s)
		return seatfacts.Facts{}, nil
	}
	a := discoverRecordAgents(t, r, []string{"max"}, agentBeads, hooks, read)[0]
	if a.State != "running" || a.HookBead != "mr-crew-hook" || !a.HasWork {
		t.Fatalf("crew agent = %+v, want the agent bead's running on mr-crew-hook", a)
	}
}

// TestAgentsRecordNoBead: a record that answers but names no work bead keeps
// the agent bead's answer.
func TestAgentsRecordNoBead(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	r, alphaID, _ := recordRig(t, townRoot, []string{"alpha"})
	hooks := map[string]*beads.Issue{"mr-bead-hook": {ID: "mr-bead-hook", Title: "Bead work"}}
	agentBeads := map[string]*beads.Issue{alphaID: {ID: alphaID, AgentState: "running", HookBead: "mr-bead-hook"}}
	read := func(string, intent.Seat) (seatfacts.Facts, error) {
		return seatfacts.Facts{TurnState: "done"}, nil
	}
	a := discoverRecordAgents(t, r, nil, agentBeads, hooks, read)[0]
	if a.State != "running" || a.HookBead != "mr-bead-hook" || !a.HasWork || a.WorkTitle != "Bead work" {
		t.Fatalf("agent = %+v, want the agent bead's running on mr-bead-hook", a)
	}
}
