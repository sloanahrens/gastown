package daemon

import (
	"errors"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/patrolscan"
	"github.com/steveyegge/gastown/internal/seatfacts"
)

// TestPatrolAgentRecordWorkingRecord: a seat whose record names an open sling
// and no work bead is working on that sling, so AgentRecord answers it from the
// record, with the facts' turn metadata, and does not read the agent bead.
func TestPatrolAgentRecordWorkingRecord(t *testing.T) {
	t.Parallel()
	const rig, name = "working", "record"
	h, bd := recordFromIntentHost(t, rig, name, seatfacts.Facts{SlungBead: "gt-slung",
		ExitType: "DEFERRED", CleanupStatus: "has_uncommitted", LastWorkBead: "gt-last", UpdatedAt: retireFactsNow})
	got, err := h.AgentRecord(rig, name)
	if err != nil {
		t.Fatalf("AgentRecord: %v", err)
	}
	want := patrolscan.AgentRecord{State: "working", ExitType: "DEFERRED", CleanupStatus: "has_uncommitted",
		HookBead: "gt-slung", LastSourceIssue: "gt-last", UpdatedAt: retireFactsNow}
	if got != want {
		t.Fatalf("AgentRecord = %+v, want the record's %+v", got, want)
	}
	if calls := bd.calls(t); calls != "" {
		t.Fatalf("bead reads = %q, want none: the record answered", calls)
	}
}

// TestPatrolAgentRecordWorkingSilent: a record that says nothing about the seat
// is not answered, so AgentRecord returns the agent bead's values.
func TestPatrolAgentRecordWorkingSilent(t *testing.T) {
	t.Parallel()
	const rig, name = "working", "silent"
	h, bd := recordFromIntentHost(t, rig, name, seatfacts.Facts{})
	id := beads.PolecatBeadIDWithPrefix(beads.GetPrefixForRig(h.town(), rig), rig, name)
	fields := agentBeadRetireFields
	fields.Rig = rig
	bd.db.Seed(beads.Issue{ID: id, Description: beads.FormatAgentDescription(name, &fields)})
	got, err := h.AgentRecord(rig, name)
	if err != nil {
		t.Fatalf("AgentRecord: %v", err)
	}
	if got != agentBeadRetireBead {
		t.Fatalf("AgentRecord = %+v, want the agent bead's %+v", got, agentBeadRetireBead)
	}
}

// TestPatrolAgentRecordWorkingUnreadable: a seat whose record cannot be read is
// an error with the zero record, never a free or finished seat.
func TestPatrolAgentRecordWorkingUnreadable(t *testing.T) {
	t.Parallel()
	const rig, name = "working", "unreadable"
	readErr := errors.New("the record is not a record")
	h := &patrolScanHost{d: &Daemon{config: &Config{TownRoot: t.TempDir()}},
		seatFacts: func(string, intent.Seat) (seatfacts.Facts, error) { return seatfacts.Facts{}, readErr }}
	got, err := h.AgentRecord(rig, name)
	if !errors.Is(err, readErr) {
		t.Fatalf("AgentRecord error = %v, want the record read's %v", err, readErr)
	}
	if got != (patrolscan.AgentRecord{}) {
		t.Fatalf("AgentRecord = %+v, want the zero record: an unreadable record is not a free seat", got)
	}
}
