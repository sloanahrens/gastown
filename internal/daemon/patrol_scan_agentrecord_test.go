package daemon

import (
	"bytes"
	"errors"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/patrolscan"
	"github.com/steveyegge/gastown/internal/seatfacts"
)

// retireFactsNow is the fixed record write time the rows use.
var retireFactsNow = time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)

// agentBeadRetireFields is the agent bead the silent rows seed: a bead whose
// values differ from the empty record, so a read of it would show.
var agentBeadRetireFields = beads.AgentFields{
	RoleType:        constants.RolePolecat,
	ExitType:        "DEFERRED",
	CleanupStatus:   "has_unpushed",
	LastSourceIssue: "gt-last",
	AgentState:      "stuck",
}

// TestAgentBeadRetireFromFacts holds agentRecordFromFacts to its contract: a
// work bead gives a record with every field mapped, and an empty one answers
// false whatever the turn state, however much a last work bead survives, unless
// the facts record a turn that ended (a turn state and a turn end time).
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
	// ended is a turn that ended with no work bead: the record names its last
	// bead, and the turn end time is what makes it a turn that ended.
	ended := seatfacts.Facts{TurnState: "stuck", ExitType: "ESCALATED", CleanupStatus: "has_unpushed",
		LastWorkBead: "gt-last", TurnEndedAt: retireFactsNow, UpdatedAt: retireFactsNow}
	endedRecord := patrolscan.AgentRecord{State: "stuck", ExitType: "ESCALATED", CleanupStatus: "has_unpushed",
		LastSourceIssue: "gt-last", UpdatedAt: retireFactsNow}
	deferred, endedNoTime, endedNoState := ended, ended, ended
	deferred.ExitType = "DEFERRED"
	endedNoTime.TurnEndedAt = time.Time{}
	endedNoState.TurnState = ""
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
		{name: "an ESCALATED turn with a turn end time and an empty work bead answers the record", facts: ended, want: endedRecord, ok: true},
		{name: "a DEFERRED turn with a turn end time and an empty work bead answers the record", facts: deferred,
			want: patrolscan.AgentRecord{State: "stuck", ExitType: "DEFERRED", CleanupStatus: "has_unpushed",
				LastSourceIssue: "gt-last", UpdatedAt: retireFactsNow}, ok: true},
		{name: "the same ESCALATED turn with no turn end time answers false", facts: endedNoTime},
		{name: "an empty turn state with a turn end time answers false", facts: endedNoState},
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
	bd := newWorkBD(t)
	h := &patrolScanHost{
		d:         &Daemon{config: &Config{TownRoot: t.TempDir()}, openWorkBeads: bd.open},
		seatFacts: func(string, intent.Seat) (seatfacts.Facts, error) { return seatfacts.Facts{}, readErr },
	}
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
// it hands back so a row can hold AgentRecord to reading no agent bead.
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
// intent-record facts can build the record with that record and reads no agent
// bead. A silent record answers the empty record with a nil error and reads no
// bead either: the agent beads are deleted town-wide, so the record is the
// source of truth and an empty State is unknown (gt-a58nn4).
func TestAgentBeadRetireRecordFromIntent(t *testing.T) {
	t.Parallel()
	const rig, name = "retire", "record-from-intent"
	answer := seatfacts.Facts{TurnState: "stuck", ExitType: "DEFERRED", CleanupStatus: "has_unpushed",
		WorkBead: "gt-hook", LastWorkBead: "gt-last", UpdatedAt: retireFactsNow}
	fromFacts := patrolscan.AgentRecord{State: "stuck", ExitType: "DEFERRED", CleanupStatus: "has_unpushed",
		HookBead: "gt-hook", LastSourceIssue: "gt-last", UpdatedAt: retireFactsNow}
	escalated := seatfacts.Facts{TurnState: "stuck", ExitType: "ESCALATED", CleanupStatus: "has_unpushed",
		LastWorkBead: "gt-last", TurnEndedAt: retireFactsNow, UpdatedAt: retireFactsNow}
	tests := []struct {
		name  string
		facts seatfacts.Facts
		want  patrolscan.AgentRecord
	}{
		{name: "facts that answer build the record", facts: answer, want: fromFacts},
		{name: "an ESCALATED turn with a turn end time builds the record", facts: escalated,
			want: patrolscan.AgentRecord{State: "stuck", ExitType: "ESCALATED", CleanupStatus: "has_unpushed",
				LastSourceIssue: "gt-last", UpdatedAt: retireFactsNow}},
		// The silent row holds a bead that would answer differently: a read of
		// it would return the bead's state, so the empty record proves no read.
		{name: "a silent record answers the empty record and reads no bead", facts: seatfacts.Facts{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, bd := recordFromIntentHost(t, rig, name, tc.facts)
			id := beads.PolecatBeadIDWithPrefix(beads.GetPrefixForRig(h.town(), rig), rig, name)
			fields := agentBeadRetireFields
			fields.Rig = rig
			bd.db.Seed(beads.Issue{ID: id, Description: beads.FormatAgentDescription(name, &fields)})
			got, err := h.AgentRecord(rig, name)
			if err != nil {
				t.Fatalf("AgentRecord: %v", err)
			}
			if got != tc.want {
				t.Fatalf("AgentRecord = %+v, want %+v", got, tc.want)
			}
			if calls := bd.calls(t); strings.Contains(calls, "show "+id) {
				t.Fatalf("agent bead read: %q, want no bead read", calls)
			}
		})
	}
}

// TestPatrolAgentRecordSilentLog: AgentRecord logs why the intent record gave
// no answer, exactly once, naming the seat and the record's facts, only for a
// silent record, whose answer is the empty record; a record that answers or
// cannot be read logs none.
func TestPatrolAgentRecordSilentLog(t *testing.T) {
	t.Parallel()
	const rig, name = "silent", "log"
	readErr := errors.New("the record is not a record")
	tests := []struct {
		name    string
		facts   seatfacts.Facts
		readErr error
		wantLog bool // the record is silent, so the line is written
	}{
		{name: "silent record", wantLog: true},
		{name: "answering record", facts: seatfacts.Facts{TurnState: "done", WorkBead: "gt-work"}},
		{name: "unreadable record", readErr: readErr},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var logs bytes.Buffer
			bd := newWorkBD(t)
			h := &patrolScanHost{
				d: &Daemon{config: &Config{TownRoot: t.TempDir()}, openWorkBeads: bd.open,
					logger: log.New(&logs, "", 0)},
				seatFacts: func(string, intent.Seat) (seatfacts.Facts, error) { return tc.facts, tc.readErr },
			}
			id := beads.PolecatBeadIDWithPrefix(beads.GetPrefixForRig(h.town(), rig), rig, name)
			fields := agentBeadRetireFields
			fields.Rig = rig
			bd.db.Seed(beads.Issue{ID: id, Description: beads.FormatAgentDescription(name, &fields)})
			got, err := h.AgentRecord(rig, name)
			if !errors.Is(err, tc.readErr) {
				t.Fatalf("AgentRecord error = %v, want %v", err, tc.readErr)
			}
			if !tc.wantLog {
				if logs.Len() != 0 {
					t.Fatalf("logs = %q, want no line", logs.String())
				}
				return
			}
			want := "patrol_scan: " + rig + "/" + name + ": intent record silent (" +
				seatfacts.Silence(tc.facts) + "); no agent bead is read\n"
			if logs.String() != want {
				t.Fatalf("logs = %q, want exactly one line %q", logs.String(), want)
			}
			if got != (patrolscan.AgentRecord{}) {
				t.Fatalf("AgentRecord = %+v, want the empty record: a silent record is unknown", got)
			}
		})
	}
}
