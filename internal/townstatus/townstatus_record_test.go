package townstatus

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/seatfacts"
)

// gatherRecord runs the collectAgentBeads gather over one polecat agent bead
// (id, holding hook, description) and the work bead mr-recorded, with read
// supplying the seat's record.
func gatherRecord(t *testing.T, townRoot, id, hook, description string, read func(string, intent.Seat) (seatfacts.Facts, error)) (TownStatus, map[string]*beads.Issue, map[string]*beads.Issue) {
	t.Helper()
	agent := fmt.Sprintf(`[{"id":%q,"hook_bead":%q,"description":%q}]`, id, hook, description)
	db := beads.New(t.TempDir(), beads.WithRunner(func(_ context.Context, args []string) ([]byte, []byte, error) {
		if slices.Contains(args, "wisp") {
			return []byte(`{"wisps": []}`), nil, nil
		}
		if slices.Contains(args, "list") {
			return []byte(agent), nil, nil
		}
		return []byte(`[{"id":"mr-recorded","title":"recorded work"}]`), nil, nil
	}))
	var status TownStatus
	agents, hooks := collectAgentBeads(&status,
		[]agentBeadsDB{{path: "/rig", client: db}},
		&hookRecordSource{townRoot: townRoot, read: read})
	return status, agents, hooks
}

// recordAgents builds the harness polecat's runtime as Gather does. A nil read
// is the default seatfacts.Read, which TestTownStatusRecordDefaultRead
// exercises.
func recordAgents(t *testing.T, townRoot, hook, description string, read func(string, intent.Seat) (seatfacts.Facts, error)) (TownStatus, []AgentRuntime) {
	t.Helper()
	writeTestRoutes(t, townRoot, []beads.Route{{Prefix: "mr-", Path: "myrig/mayor/rig"}})
	status, _, hookBeads := gatherRecord(t, townRoot, hookRecordAgentID, hook, description, read)
	r := &rig.Rig{Name: "myrig", Path: filepath.Join(townRoot, "myrig"), Polecats: []string{"alpha"}}
	readSeat := read
	if readSeat == nil {
		readSeat = seatfacts.Read
	}
	agents := discoverRigAgentsWith(testRegistry(), map[string]bool{}, r, nil, hookBeads, nil, true, readSeat)
	return status, agents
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
			_, agents := recordAgents(t, t.TempDir(), "", "",
				func(string, intent.Seat) (seatfacts.Facts, error) { return tc.facts, nil })
			if a := agents[0]; a.State != tc.state || a.HookBead != "mr-recorded" || a.WorkTitle != "recorded work" {
				t.Fatalf("agent = %+v, want the record's %s on mr-recorded recorded work", a, tc.state)
			}
		})
	}
}

// TestTownStatusRecordSilent: a silent record leaves the polecat with no hook
// and not working, never the agent bead's stand-in.
func TestTownStatusRecordSilent(t *testing.T) {
	t.Parallel()
	description := "agent_state: done\nhook_bead: mr-bead-hook"
	_, agents := recordAgents(t, t.TempDir(), "mr-bead-hook", description,
		func(string, intent.Seat) (seatfacts.Facts, error) { return seatfacts.Facts{}, nil })
	if a := agents[0]; a.HookBead != "" || a.HasWork || a.State != "" {
		t.Fatalf("agent = %+v, want no hook and not working from a silent record", a)
	}
}

// TestTownStatusRecordUnreadable: an unreadable record names the seat's path in
// AgentBeadsUnread, and its runtime shows the seat unknown with no hook.
func TestTownStatusRecordUnreadable(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	description := "agent_state: working\nhook_bead: mr-bead-hook"
	status, agents := recordAgents(t, townRoot, "mr-bead-hook", description,
		func(string, intent.Seat) (seatfacts.Facts, error) { return seatfacts.Facts{}, errors.New("damaged") })
	if want := []string{hookRecordSeat().Path(townRoot)}; !slices.Equal(status.AgentBeadsUnread, want) {
		t.Fatalf("AgentBeadsUnread = %v, want the refused record %v", status.AgentBeadsUnread, want)
	}
	if a := agents[0]; a.HookBead != "" || a.HasWork || a.State != "unknown" {
		t.Fatalf("agent = %+v, want no hook and unknown from an unreadable record", a)
	}
}

// TestTownStatusRecordDefaultRead: a nil read is seatfacts.Read and answers the
// record on disk.
func TestTownStatusRecordDefaultRead(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	writeHookRecord(t, townRoot, intent.Record{TurnState: "done", WorkBead: "mr-recorded"})
	_, agents := recordAgents(t, townRoot, "", "", nil)
	if a := agents[0]; a.HookBead != "mr-recorded" || a.State != "done" {
		t.Fatalf("agent = %+v, want the record's mr-recorded hook and done state", a)
	}
}
