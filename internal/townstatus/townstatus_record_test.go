package townstatus

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/seatfacts"
)

// recordAgents gathers the hook-record harness's one polecat and builds its
// runtime as Gather does, so a test reads what the status shows. read supplies
// the seat's record; a nil read is the default seatfacts.Read.
func recordAgents(t *testing.T, townRoot, hook string, read func(string, intent.Seat) (seatfacts.Facts, error)) (TownStatus, []AgentRuntime) {
	t.Helper()
	writeTestRoutes(t, townRoot, []beads.Route{{Prefix: "mr-", Path: "myrig/mayor/rig"}})
	status, agentBeads, hookBeads := gatherHookRecord(t, townRoot, hookRecordAgentID, hook, "mr-recorded", read)
	r := &rig.Rig{Name: "myrig", Path: filepath.Join(townRoot, "myrig"), Polecats: []string{"alpha"}}
	return status, discoverRigAgents(testRegistry(), map[string]bool{}, r, nil, agentBeads, hookBeads, nil, true)
}

// TestTownStatusRecord: a working and a done polecat recorded only in the
// intent record show that record's work and state.
func TestTownStatusRecord(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		facts seatfacts.Facts
		state string
	}{
		{"working sling", seatfacts.Facts{SlungBead: "mr-recorded"}, "working"},
		{"done turn", seatfacts.Facts{TurnState: "done", WorkBead: "mr-recorded"}, "done"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, agents := recordAgents(t, t.TempDir(), "",
				func(string, intent.Seat) (seatfacts.Facts, error) { return tc.facts, nil })
			a := agents[0]
			if a.State != tc.state || a.HookBead != "mr-recorded" || a.WorkTitle != "recorded work" {
				t.Fatalf("agent = %+v, want the record's %s on mr-recorded recorded work", a, tc.state)
			}
		})
	}
}

// TestTownStatusRecordSilent: a silent record shows the agent bead's values.
func TestTownStatusRecordSilent(t *testing.T) {
	t.Parallel()
	_, agents := recordAgents(t, t.TempDir(), "mr-bead-hook",
		func(string, intent.Seat) (seatfacts.Facts, error) { return seatfacts.Facts{}, nil })
	if a := agents[0]; a.HookBead != "mr-bead-hook" {
		t.Fatalf("agent hook = %q, want the agent bead's mr-bead-hook", a.HookBead)
	}
}

// TestTownStatusRecordUnreadable: a record the status cannot read is reported
// unread, and its seat shows no work or state, so it is never shown as free.
func TestTownStatusRecordUnreadable(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	status, agents := recordAgents(t, townRoot, "mr-bead-hook",
		func(string, intent.Seat) (seatfacts.Facts, error) { return seatfacts.Facts{}, errors.New("damaged") })
	if want := []string{hookRecordSeat().Path(townRoot)}; !slices.Equal(status.AgentBeadsUnread, want) {
		t.Fatalf("AgentBeadsUnread = %v, want the refused record %v", status.AgentBeadsUnread, want)
	}
	if a := agents[0]; a.HookBead != "" || a.HasWork || a.State != "" {
		t.Fatalf("agent = %+v, want no work or state from a refused record", a)
	}
}
