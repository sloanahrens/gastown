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

// recordRig writes myrig's routes under townRoot and returns the rig.
func recordRig(t *testing.T, townRoot string, polecats []string) *rig.Rig {
	t.Helper()
	writeTestRoutes(t, townRoot, []beads.Route{{Prefix: "mr-", Path: "myrig/mayor/rig"}})
	return &rig.Rig{Name: "myrig", Path: filepath.Join(townRoot, "myrig"), Polecats: polecats}
}

// discoverRecordAgents discovers r's agents with read standing in for each
// seat's intent record.
func discoverRecordAgents(t *testing.T, r *rig.Rig, crews []string, hookBeads map[string]*beads.Issue, read func(string, intent.Seat) (seatfacts.Facts, error)) []AgentRuntime {
	t.Helper()
	return discoverRigAgentsWith(testRegistry(), map[string]bool{}, r, crews, hookBeads, nil, true, read)
}

// TestAgentBeadRetireAgentsFromRecord: a polecat and a crew both take their
// hook, state and work title from their seat records, with no agent bead map
// passed to discovery.
func TestAgentBeadRetireAgentsFromRecord(t *testing.T) {
	t.Parallel()
	r := recordRig(t, t.TempDir(), []string{"alpha"})
	hooks := map[string]*beads.Issue{
		"mr-polecat-hook": {ID: "mr-polecat-hook", Title: "Polecat work"},
		"mr-crew-hook":    {ID: "mr-crew-hook", Title: "Crew work"},
	}
	read := func(_ string, s intent.Seat) (seatfacts.Facts, error) {
		switch s.Name {
		case "alpha":
			return seatfacts.Facts{SlungBead: "mr-polecat-hook"}, nil
		case "max":
			return seatfacts.Facts{SlungBead: "mr-crew-hook"}, nil
		}
		t.Errorf("read an unexpected seat %v", s)
		return seatfacts.Facts{}, nil
	}
	agents := discoverRecordAgents(t, r, []string{"max"}, hooks, read)
	if len(agents) != 2 {
		t.Fatalf("discovered %d agents, want 2", len(agents))
	}
	byName := make(map[string]AgentRuntime, len(agents))
	for _, a := range agents {
		byName[a.Name] = a
	}
	if a := byName["alpha"]; a.State != "working" || a.HookBead != "mr-polecat-hook" || !a.HasWork || a.WorkTitle != "Polecat work" {
		t.Errorf("polecat = %+v, want working on mr-polecat-hook (Polecat work) from the record", a)
	}
	if a := byName["max"]; a.State != "working" || a.HookBead != "mr-crew-hook" || !a.HasWork || a.WorkTitle != "Crew work" {
		t.Errorf("crew = %+v, want working on mr-crew-hook (Crew work) from the record", a)
	}
}

// TestAgentBeadRetireAgentsSilent: a role with no seat record is listed with no
// hook and not working.
func TestAgentBeadRetireAgentsSilent(t *testing.T) {
	t.Parallel()
	r := recordRig(t, t.TempDir(), []string{"alpha"})
	read := func(string, intent.Seat) (seatfacts.Facts, error) { return seatfacts.Facts{}, nil }
	agents := discoverRecordAgents(t, r, []string{"max"}, nil, read)
	if len(agents) != 2 {
		t.Fatalf("discovered %d agents, want 2", len(agents))
	}
	for _, a := range agents {
		if a.HookBead != "" || a.HasWork || a.State != "" {
			t.Errorf("%s = %+v, want no hook and not working from a silent record", a.Name, a)
		}
	}
}

// TestAgentsRecordRecord: discovery reads the seat's own rig, role and name,
// and takes the record's hook for a polecat.
func TestAgentsRecordRecord(t *testing.T) {
	t.Parallel()
	r := recordRig(t, t.TempDir(), []string{"alpha"})
	hooks := map[string]*beads.Issue{"mr-hook-1": {ID: "mr-hook-1", Title: "Pinned"}}
	var gotSeat intent.Seat
	read := func(_ string, s intent.Seat) (seatfacts.Facts, error) {
		gotSeat = s
		return seatfacts.Facts{SlungBead: "mr-hook-1"}, nil
	}
	a := discoverRecordAgents(t, r, nil, hooks, read)[0]
	if want := (intent.Seat{Rig: "myrig", Role: constants.RolePolecat, Name: "alpha"}); gotSeat != want {
		t.Fatalf("read seat = %+v, want %+v", gotSeat, want)
	}
	if a.State != "working" || a.HookBead != "mr-hook-1" || !a.HasWork || a.WorkTitle != "Pinned" {
		t.Fatalf("agent = %+v, want working on mr-hook-1 (Pinned) from the record", a)
	}
	if a.NotificationLevel != "" {
		t.Errorf("notification level = %q, want none", a.NotificationLevel)
	}
}

// TestAgentsRecordUnreadable: an unreadable record shows the seat unknown with
// no work. TestTownStatusHookRecordUnreadable asserts the same error reaches
// status.AgentBeadsUnread, so this test does not repeat it.
func TestAgentsRecordUnreadable(t *testing.T) {
	t.Parallel()
	r := recordRig(t, t.TempDir(), []string{"alpha"})
	hooks := map[string]*beads.Issue{"mr-bead-hook": {ID: "mr-bead-hook", Title: "Bead work"}}
	read := func(string, intent.Seat) (seatfacts.Facts, error) {
		return seatfacts.Facts{TurnState: "working", WorkBead: "mr-record"}, errors.New("record damaged")
	}
	a := discoverRecordAgents(t, r, nil, hooks, read)[0]
	if a.State != "unknown" || a.HasWork || a.HookBead != "" || a.WorkTitle != "" {
		t.Fatalf("agent = %+v, want unknown with no work on an unreadable record", a)
	}
}

// TestAgentsRecordInvalidHook: a record whose work bead is not shaped like a
// bead id is not used as one, so the seat holds no hook (gt-ejojbn).
func TestAgentsRecordInvalidHook(t *testing.T) {
	t.Parallel()
	r := recordRig(t, t.TempDir(), []string{"alpha"})
	read := func(string, intent.Seat) (seatfacts.Facts, error) {
		return seatfacts.Facts{TurnState: "working", WorkBead: "gt-hook --force"}, nil
	}
	a := discoverRecordAgents(t, r, nil, nil, read)[0]
	if a.HookBead != "" || a.HasWork || a.WorkTitle != "" {
		t.Fatalf("agent = %+v, want no hook from an unshaped record work bead", a)
	}
}

// TestAgentsRecordNoBead: a record that answers no work bead shows its state
// and holds no hook.
func TestAgentsRecordNoBead(t *testing.T) {
	t.Parallel()
	r := recordRig(t, t.TempDir(), []string{"alpha"})
	read := func(string, intent.Seat) (seatfacts.Facts, error) {
		return seatfacts.Facts{TurnState: "done"}, nil
	}
	a := discoverRecordAgents(t, r, nil, nil, read)[0]
	if a.State != "done" || a.HookBead != "" || a.HasWork || a.WorkTitle != "" {
		t.Fatalf("agent = %+v, want done with no hook from a record naming no work bead", a)
	}
}
