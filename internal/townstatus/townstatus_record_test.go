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

// gatherRecord runs Gather's gather over one polecat agent bead (id, holding
// hook, description) and the work bead mr-recorded, with read supplying the
// seat's record.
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

// recordAgents builds the harness polecat's runtime as Gather does and returns
// the cleanup status its published agent bead carries. A nil read is the default
// seatfacts.Read, which TestTownStatusRecordDefaultRead exercises.
func recordAgents(t *testing.T, townRoot, hook, description string, read func(string, intent.Seat) (seatfacts.Facts, error)) (TownStatus, []AgentRuntime, string) {
	t.Helper()
	writeTestRoutes(t, townRoot, []beads.Route{{Prefix: "mr-", Path: "myrig/mayor/rig"}})
	status, agentBeads, hookBeads := gatherRecord(t, townRoot, hookRecordAgentID, hook, description, read)
	r := &rig.Rig{Name: "myrig", Path: filepath.Join(townRoot, "myrig"), Polecats: []string{"alpha"}}
	agents := discoverRigAgents(testRegistry(), map[string]bool{}, r, nil, agentBeads, hookBeads, nil, true)
	cleanup := ""
	if issue := agentBeads[hookRecordAgentID]; issue != nil {
		cleanup = beads.ParseAgentFields(issue.Description).CleanupStatus
	}
	return status, agents, cleanup
}

// TestTownStatusRecord: a working and a done polecat recorded only in the intent
// record show that record's work, state and cleanup status.
func TestTownStatusRecord(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		facts   seatfacts.Facts
		state   string
		cleanup string
	}{
		{"working sling", seatfacts.Facts{SlungBead: "mr-recorded", CleanupStatus: "clean"}, "working", "clean"},
		{"done turn", seatfacts.Facts{TurnState: "done", WorkBead: "mr-recorded", CleanupStatus: "has_unpushed"}, "done", "has_unpushed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, agents, cleanup := recordAgents(t, t.TempDir(), "", "",
				func(string, intent.Seat) (seatfacts.Facts, error) { return tc.facts, nil })
			if a := agents[0]; a.State != tc.state || a.HookBead != "mr-recorded" || a.WorkTitle != "recorded work" {
				t.Fatalf("agent = %+v, want the record's %s on mr-recorded recorded work", a, tc.state)
			}
			if cleanup != tc.cleanup {
				t.Fatalf("published cleanup_status = %q, want the record's %q", cleanup, tc.cleanup)
			}
		})
	}
}

// TestTownStatusRecordSilent: a silent record keeps the agent bead's hook, state
// and cleanup status.
func TestTownStatusRecordSilent(t *testing.T) {
	t.Parallel()
	description := "agent_state: done\nhook_bead: mr-bead-hook\ncleanup_status: has_stash"
	_, agents, cleanup := recordAgents(t, t.TempDir(), "mr-bead-hook", description,
		func(string, intent.Seat) (seatfacts.Facts, error) {
			return seatfacts.Facts{CleanupStatus: "has_unpushed"}, nil
		})
	if a := agents[0]; a.HookBead != "mr-bead-hook" || a.State != "done" {
		t.Fatalf("agent = %+v, want the agent bead's hook and done state", a)
	}
	if cleanup != "has_stash" {
		t.Fatalf("published cleanup_status = %q, want the agent bead's has_stash", cleanup)
	}
}

// TestTownStatusRecordUnreadable: an unreadable record is reported unread and
// its seat shows no work, state or cleanup status, never free.
func TestTownStatusRecordUnreadable(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	status, agents, cleanup := recordAgents(t, townRoot, "mr-bead-hook", "",
		func(string, intent.Seat) (seatfacts.Facts, error) { return seatfacts.Facts{}, errors.New("damaged") })
	if want := []string{hookRecordSeat().Path(townRoot)}; !slices.Equal(status.AgentBeadsUnread, want) {
		t.Fatalf("AgentBeadsUnread = %v, want the refused record %v", status.AgentBeadsUnread, want)
	}
	if a := agents[0]; a.HookBead != "" || a.HasWork || a.State != "" || cleanup != "" {
		t.Fatalf("agent = %+v cleanup = %q, want nothing from a refused record", a, cleanup)
	}
}

// TestTownStatusRecordDefaultRead: a nil read is seatfacts.Read and answers the
// record on disk.
func TestTownStatusRecordDefaultRead(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	writeHookRecord(t, townRoot, intent.Record{TurnState: "done", WorkBead: "mr-recorded", CleanupStatus: "has_stash"})
	_, agents, cleanup := recordAgents(t, townRoot, "", "", nil)
	if a := agents[0]; a.HookBead != "mr-recorded" || a.State != "done" {
		t.Fatalf("agent = %+v, want the record's mr-recorded hook and done state", a)
	}
	if cleanup != "has_stash" {
		t.Fatalf("published cleanup_status = %q, want the record's has_stash", cleanup)
	}
}
