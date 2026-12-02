package townstatus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/seatfacts"
)

// hookRecordAgentID is the polecat agent bead the harness below gathers.
const hookRecordAgentID = "mr-myrig-polecat-alpha"

// hookRecordSeat is the seat hookRecordAgentID names.
func hookRecordSeat() intent.Seat {
	return intent.Seat{Rig: "myrig", Role: "polecat", Name: "alpha"}
}

// gatherHookRecord runs the gather Gather runs over one agent bead (id, holding
// hook) and a work bead (workID) in townRoot, with read supplying the seat's
// record. A nil read is the default seatfacts.Read, as Gather leaves it.
func gatherHookRecord(t *testing.T, townRoot, id, hook, workID string, read func(string, intent.Seat) (seatfacts.Facts, error)) (TownStatus, map[string]*beads.Issue, map[string]*beads.Issue) {
	t.Helper()
	agent := fmt.Sprintf(`[{"id":%q,"hook_bead":%q}]`, id, hook)
	work := fmt.Sprintf(`[{"id":%q,"title":"recorded work"}]`, workID)
	db := beads.New(t.TempDir(), beads.WithRunner(func(_ context.Context, args []string) ([]byte, []byte, error) {
		if slices.Contains(args, "wisp") {
			return []byte(`{"wisps": []}`), nil, nil
		}
		if slices.Contains(args, "list") {
			return []byte(agent), nil, nil
		}
		return []byte(work), nil, nil
	}))
	var status TownStatus
	agents, hooks := collectAgentBeads(&status,
		[]agentBeadsDB{{path: "/rig", client: db}},
		&hookRecordSource{townRoot: townRoot, read: read})
	return status, agents, hooks
}

// writeHookRecord writes the seat's intent record under townRoot.
func writeHookRecord(t *testing.T, townRoot string, rec intent.Record) {
	t.Helper()
	path := hookRecordSeat().Path(townRoot)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestTownStatusHookRecord: a working polecat recorded only in the intent
// record takes that record's work bead as its hook, resolved with its title.
func TestTownStatusHookRecord(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	_, agents, hooks := gatherHookRecord(t, townRoot, hookRecordAgentID, "", "mr-recorded",
		func(_ string, s intent.Seat) (seatfacts.Facts, error) {
			if s != hookRecordSeat() {
				t.Errorf("read the record for %v, want %v", s, hookRecordSeat())
			}
			return seatfacts.Facts{TurnState: "working", WorkBead: "mr-recorded"}, nil
		})
	agent := agents[hookRecordAgentID]
	if agent == nil {
		t.Fatalf("agent bead %s not gathered: %v", hookRecordAgentID, agents)
	}
	if agent.HookBead != "mr-recorded" {
		t.Fatalf("agent hook = %q, want the record's mr-recorded", agent.HookBead)
	}
	if hooks["mr-recorded"] == nil || hooks["mr-recorded"].Title != "recorded work" {
		t.Fatalf("hook beads = %v, want mr-recorded resolved with its title", hooks)
	}
}

// TestTownStatusHookRecordSilent: a seat with no record on disk is silent
// through the default read, and keeps the agent bead's hook.
func TestTownStatusHookRecordSilent(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	_, agents, _ := gatherHookRecord(t, townRoot, hookRecordAgentID, "mr-bead-hook", "mr-bead-hook", nil)
	if got := agents[hookRecordAgentID].HookBead; got != "mr-bead-hook" {
		t.Fatalf("agent hook = %q, want the agent bead's mr-bead-hook", got)
	}
}

// TestTownStatusHookRecordEmptyWorkBead: a record that names a turn but no work
// bead keeps the agent bead's hook, since an empty work_bead is not free work
// (gt-2q6eqx).
func TestTownStatusHookRecordEmptyWorkBead(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	_, agents, _ := gatherHookRecord(t, townRoot, hookRecordAgentID, "mr-bead-hook", "mr-bead-hook",
		func(string, intent.Seat) (seatfacts.Facts, error) { return seatfacts.Facts{TurnState: "done"}, nil })
	if got := agents[hookRecordAgentID].HookBead; got != "mr-bead-hook" {
		t.Fatalf("agent hook = %q, want the agent bead's mr-bead-hook kept", got)
	}
}

// TestTownStatusHookRecordUnreadable: a record the status cannot use names its
// path unread and publishes nothing for the seat, so the bead's hook never
// stands in for the record and the seat is never shown as free. A record whose
// work bead is not shaped like a bead id is refused the same way, so the value
// never reaches a bead read.
func TestTownStatusHookRecordUnreadable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		read func(string, intent.Seat) (seatfacts.Facts, error)
	}{
		{"unreadable record", func(string, intent.Seat) (seatfacts.Facts, error) {
			return seatfacts.Facts{}, errors.New("record damaged")
		}},
		{"unshaped work bead", func(string, intent.Seat) (seatfacts.Facts, error) {
			return seatfacts.Facts{TurnState: "working", WorkBead: "gt-hook --force"}, nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			townRoot := t.TempDir()
			status, agents, hooks := gatherHookRecord(t, townRoot, hookRecordAgentID, "mr-bead-hook", "mr-bead-hook", tc.read)
			if want := []string{hookRecordSeat().Path(townRoot)}; !slices.Equal(status.AgentBeadsUnread, want) {
				t.Fatalf("AgentBeadsUnread = %v, want the refused record %v", status.AgentBeadsUnread, want)
			}
			if agents[hookRecordAgentID] != nil || len(hooks) != 0 {
				t.Fatalf("got agent %v and hooks %v, want neither: a refused record publishes no seat", agents[hookRecordAgentID], hooks)
			}
		})
	}
}

// TestTownStatusHookRecordOtherRole: another role's bead keeps its own hook and
// its record is never read.
func TestTownStatusHookRecordOtherRole(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	_, agents, _ := gatherHookRecord(t, townRoot, "mr-myrig-crew-max", "mr-bead-hook", "mr-bead-hook",
		func(string, intent.Seat) (seatfacts.Facts, error) {
			t.Error("read a crew seat's record, want none")
			return seatfacts.Facts{}, nil
		})
	if got := agents["mr-myrig-crew-max"].HookBead; got != "mr-bead-hook" {
		t.Fatalf("crew hook = %q, want the agent bead's mr-bead-hook", got)
	}
}

// TestTownStatusHookRecordDefault: the nil read that a Gather naming no
// SeatFacts leaves in its source is seatfacts.Read, so a record on disk
// resolves the seat's hook.
func TestTownStatusHookRecordDefault(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	writeHookRecord(t, townRoot, intent.Record{TurnState: "working", WorkBead: "mr-recorded"})
	_, agents, hooks := gatherHookRecord(t, townRoot, hookRecordAgentID, "", "mr-recorded", nil)
	if got := agents[hookRecordAgentID].HookBead; got != "mr-recorded" {
		t.Fatalf("agent hook = %q, want the record's mr-recorded", got)
	}
	if hooks["mr-recorded"] == nil || hooks["mr-recorded"].Title != "recorded work" {
		t.Fatalf("hook beads = %v, want mr-recorded resolved with its title", hooks)
	}
}
