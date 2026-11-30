package daemon

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/patrolscan"
	"github.com/steveyegge/gastown/internal/seatfacts"
)

// retireFactsNow is the fixed record write time the rows use.
var retireFactsNow = time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)

// TestAgentBeadRetireFromFacts holds agentRecordFromFacts to its contract: a
// work bead gives a record with every field mapped, and an empty one answers
// false whatever the turn state, however much a last work bead survives.
func TestAgentBeadRetireFromFacts(t *testing.T) {
	t.Parallel()
	full := seatfacts.Facts{TurnState: "stuck", ExitType: "DEFERRED", CleanupStatus: "has_unpushed",
		WorkBead: "gt-hook", LastWorkBead: "gt-last", UpdatedAt: retireFactsNow}
	record := patrolscan.AgentRecord{State: "stuck", ExitType: "DEFERRED", CleanupStatus: "has_unpushed",
		HookBead: "gt-hook", LastSourceIssue: "gt-last", UpdatedAt: retireFactsNow}
	noTurn, stuckNoWork, noWork, noState := full, full, full, record
	noTurn.TurnState = ""
	stuckNoWork.WorkBead = ""
	noWork.TurnState, noWork.WorkBead = "", ""
	noState.State = ""
	tests := []struct {
		name  string
		facts seatfacts.Facts
		want  patrolscan.AgentRecord
		ok    bool
	}{
		{name: "a turn state and a work bead map every field", facts: full, want: record, ok: true},
		{name: "a work bead alone gives a record", facts: noTurn, want: noState, ok: true},
		{name: "a stuck turn state with an empty work bead answers false", facts: stuckNoWork},
		{name: "neither a turn state nor a work bead answers false, though a last work bead survives", facts: noWork},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := agentRecordFromFacts(tc.facts)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("agentRecordFromFacts(%+v) = %+v, %v, want %+v, %v", tc.facts, got, ok, tc.want, tc.ok)
			}
		})
	}
}

// TestAgentBeadRetireRecordUnreadable: AgentRecord answers a seat whose intent
// record cannot be read with the read's error and the zero record, never the
// agent bead's values: a seat whose record is unreadable is not a free seat.
func TestAgentBeadRetireRecordUnreadable(t *testing.T) {
	t.Parallel()
	const rig, seat = "retire", "record-unreadable"
	readErr := errors.New("the record is not a record")
	h, _ := agentBeadRetireHost(t, rig, seat, []seatFactsAnswer{{err: readErr}}, "")
	got, err := h.AgentRecord(rig, seat)
	if !errors.Is(err, readErr) {
		t.Fatalf("AgentRecord error = %v, want the record read's %v", err, readErr)
	}
	if got != (patrolscan.AgentRecord{}) {
		t.Fatalf("AgentRecord = %+v, want the zero record: an unreadable record is not a free seat", got)
	}
}

// recordFromIntentHost is a host over a temp town with no intent record on
// disk, whose intent-record read answers facts, and whose fake beads database
// it hands back so a row can hold AgentRecord to reading the agent bead or not.
func recordFromIntentHost(t *testing.T, rig, name string, facts seatfacts.Facts) (*patrolScanHost, *workBD) {
	t.Helper()
	bd := newWorkBD(t)
	h := &patrolScanHost{
		d:         &Daemon{config: &Config{TownRoot: t.TempDir()}, openWorkBeads: bd.open},
		seatFacts: func(string, intent.Seat) (seatfacts.Facts, error) { return facts, nil },
	}
	return h, bd
}

// TestAgentBeadRetireRecordFromIntent: AgentRecord answers a seat whose
// intent-record facts can build the record with that record and does not read
// the agent bead; a seat whose facts cannot answer reads the agent bead and
// returns its values, keeping the bead's hook even when a turn state is recorded.
func TestAgentBeadRetireRecordFromIntent(t *testing.T) {
	t.Parallel()
	const rig, name = "retire", "record-from-intent"
	answer := seatfacts.Facts{TurnState: "stuck", ExitType: "DEFERRED", CleanupStatus: "has_unpushed",
		WorkBead: "gt-hook", LastWorkBead: "gt-last", UpdatedAt: retireFactsNow}
	fromFacts := patrolscan.AgentRecord{State: "stuck", ExitType: "DEFERRED", CleanupStatus: "has_unpushed",
		HookBead: "gt-hook", LastSourceIssue: "gt-last", UpdatedAt: retireFactsNow}
	noWork := answer
	noWork.WorkBead = ""
	hookKept := agentBeadRetireBead
	hookKept.HookBead = "gt-hook"
	tests := []struct {
		name         string
		beadHook     string
		facts        seatfacts.Facts
		want         patrolscan.AgentRecord
		wantBeadRead bool
	}{
		{name: "facts that answer build the record with no agent bead read", facts: answer, want: fromFacts},
		{name: "facts that cannot answer read the agent bead", facts: noWork, want: agentBeadRetireBead, wantBeadRead: true},
		{name: "a recorded turn state and an empty work bead keep the agent bead's hook", beadHook: "gt-hook", facts: noWork, want: hookKept, wantBeadRead: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, bd := recordFromIntentHost(t, rig, name, tc.facts)
			id := beads.PolecatBeadIDWithPrefix(beads.GetPrefixForRig(h.town(), rig), rig, name)
			fields := agentBeadRetireFields
			fields.Rig = rig
			fields.HookBead = tc.beadHook
			bd.db.Seed(beads.Issue{ID: id, Description: beads.FormatAgentDescription(name, &fields)})
			got, err := h.AgentRecord(rig, name)
			if err != nil {
				t.Fatalf("AgentRecord: %v", err)
			}
			if got != tc.want {
				t.Fatalf("AgentRecord = %+v, want %+v", got, tc.want)
			}
			calls := bd.calls(t)
			if read := strings.Contains(calls, "show "+id); read != tc.wantBeadRead {
				t.Fatalf("agent bead read = %v, want %v (reads: %q)", read, tc.wantBeadRead, calls)
			}
		})
	}
}
