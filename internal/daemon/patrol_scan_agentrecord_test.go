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

// agentBeadRetireBead is the agent bead the AgentRecord rows read: a finished
// turn whose state, exit and cleanup the intent record can be held against.
var agentBeadRetireBead = patrolscan.AgentRecord{
	State:           "stuck",
	ExitType:        "DEFERRED",
	CleanupStatus:   "has_unpushed",
	LastSourceIssue: "gt-last",
}

// agentBeadRetireFields is the same bead in the fields the fake beads database
// answers AgentRecord with.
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
// returns its turn state, exit type, cleanup status and last source issue,
// but never its hook: the hook comes from the record alone, so a bead that
// names one beside a record naming no work answers none.
func TestAgentBeadRetireRecordFromIntent(t *testing.T) {
	t.Parallel()
	const rig, name = "retire", "record-from-intent"
	answer := seatfacts.Facts{TurnState: "stuck", ExitType: "DEFERRED", CleanupStatus: "has_unpushed",
		WorkBead: "gt-hook", LastWorkBead: "gt-last", UpdatedAt: retireFactsNow}
	fromFacts := patrolscan.AgentRecord{State: "stuck", ExitType: "DEFERRED", CleanupStatus: "has_unpushed",
		HookBead: "gt-hook", LastSourceIssue: "gt-last", UpdatedAt: retireFactsNow}
	noWork := answer
	noWork.WorkBead = ""
	escalated := seatfacts.Facts{TurnState: "stuck", ExitType: "ESCALATED", CleanupStatus: "has_unpushed",
		LastWorkBead: "gt-last", TurnEndedAt: retireFactsNow, UpdatedAt: retireFactsNow}
	tests := []struct {
		name         string
		beadHook     string
		facts        seatfacts.Facts
		want         patrolscan.AgentRecord
		wantBeadRead bool
	}{
		{name: "facts that answer build the record with no agent bead read", facts: answer, want: fromFacts},
		{name: "an ESCALATED turn with a turn end time builds the record with no agent bead read", facts: escalated,
			want: patrolscan.AgentRecord{State: "stuck", ExitType: "ESCALATED", CleanupStatus: "has_unpushed",
				LastSourceIssue: "gt-last", UpdatedAt: retireFactsNow}},
		// The two rows that read the bead drive the fallback: the bead that deletes the fallback deletes them.
		{name: "facts that cannot answer read the agent bead", facts: noWork, want: agentBeadRetireBead, wantBeadRead: true},
		{name: "a recorded turn state and an empty work bead answer no hook", beadHook: "gt-hook", facts: noWork, want: agentBeadRetireBead, wantBeadRead: true},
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

// TestAgentBeadRetireRecordFallbackNoHook: when the intent record cannot
// answer, AgentRecord still reads the agent bead's turn state, exit type,
// cleanup status and last source issue, but never its hook_bead. The seat's
// hook comes from the record alone, so a bead whose hook is set beside a
// record naming no work answers no hook (gt-4xcr46).
func TestAgentBeadRetireRecordFallbackNoHook(t *testing.T) {
	t.Parallel()
	const rig, name = "retire", "fallback-no-hook"
	h, bd := recordFromIntentHost(t, rig, name, seatfacts.Facts{})
	id := beads.PolecatBeadIDWithPrefix(beads.GetPrefixForRig(h.town(), rig), rig, name)
	fields := agentBeadRetireFields
	fields.Rig = rig
	fields.HookBead = "gt-hook"
	// This seed drives the bead fallback: the bead that deletes the fallback deletes it.
	bd.db.Seed(beads.Issue{ID: id, Description: beads.FormatAgentDescription(name, &fields)})
	got, err := h.AgentRecord(rig, name)
	if err != nil {
		t.Fatalf("AgentRecord: %v", err)
	}
	if got.HookBead != "" {
		t.Fatalf("AgentRecord HookBead = %q, want empty: the bead's hook_bead is not read", got.HookBead)
	}
	if got != agentBeadRetireBead {
		t.Fatalf("AgentRecord = %+v, want the bead's other values %+v", got, agentBeadRetireBead)
	}
}

// TestAgentBeadRetireEquivalence: for each of the five shapes a turn can end
// in, the record agentRecordFromFacts builds from the seat's intent facts
// equals the record AgentRecord reads from the agent bead. Each row seeds the
// bead with the shape's turn_state, exit_type and cleanup_status so the two
// sources describe the same seat. Two fields cannot be equal: UpdatedAt, since
// each source carries its own last write, and HookBead, since the bead's
// hook_bead is no longer read — the seat's hook comes from the record alone.
// Every row pins both and leaves only them out; the other fields are compared
// exactly, and a row is red if any differs.
func TestAgentBeadRetireEquivalence(t *testing.T) {
	t.Parallel()
	const rig, work, last = "retire", "gt-work", "gt-last"
	tests := []struct {
		name    string // the shape, as the goal names it
		seat    string // the bead name the row seeds
		state   string // agent_state, which is the record's turn_state
		exit    string // exit_type
		cleanup string // cleanup_status
	}{
		// done and COMPLETED are the done state with and without the exit type
		// the completion records; awaiting-gate is the legacy held seat.
		{name: "done", seat: "equiv-done", state: "done", cleanup: "clean"},
		{name: "stuck with exit ESCALATED", seat: "equiv-escalated", state: "stuck", exit: "ESCALATED", cleanup: "has_unpushed"},
		{name: "awaiting-gate", seat: "equiv-awaiting-gate", state: "awaiting-gate", cleanup: "has_uncommitted"},
		{name: "DEFERRED", seat: "equiv-deferred", state: "stuck", exit: "DEFERRED", cleanup: "has_uncommitted"},
		{name: "COMPLETED", seat: "equiv-completed", state: "done", exit: "COMPLETED", cleanup: "clean"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			facts := seatfacts.Facts{TurnState: tc.state, ExitType: tc.exit, CleanupStatus: tc.cleanup,
				WorkBead: work, LastWorkBead: last, UpdatedAt: retireFactsNow}
			want, ok := agentRecordFromFacts(facts)
			if !ok {
				t.Fatalf("agentRecordFromFacts(%+v) answered false, want the shape's record", facts)
			}

			// Zero facts cannot answer, so AgentRecord reads the seeded bead: this row drives the fallback, and the bead that deletes the fallback deletes it.
			h, bd := recordFromIntentHost(t, rig, tc.seat, seatfacts.Facts{})
			id := beads.PolecatBeadIDWithPrefix(beads.GetPrefixForRig(h.town(), rig), rig, tc.seat)
			fields := beads.AgentFields{RoleType: constants.RolePolecat, Rig: rig, HookBead: work,
				AgentState: tc.state, ExitType: tc.exit, CleanupStatus: tc.cleanup, LastSourceIssue: last}
			beadAt := retireFactsNow.Add(time.Minute)
			bd.db.Seed(beads.Issue{ID: id, UpdatedAt: beadAt.Format(time.RFC3339),
				Description: beads.FormatAgentDescription(tc.seat, &fields)})
			got, err := h.AgentRecord(rig, tc.seat)
			if err != nil {
				t.Fatalf("AgentRecord: %v", err)
			}

			// The fields that cannot be equal, pinned so dropping them below
			// does not hide a wrong value.
			if !got.UpdatedAt.Equal(beadAt) || !want.UpdatedAt.Equal(retireFactsNow) {
				t.Fatalf("updated_at bead=%v record=%v, want each source's own write", got.UpdatedAt, want.UpdatedAt)
			}
			if got.HookBead != "" {
				t.Fatalf("agent bead record HookBead = %q, want empty: the record alone answers the hook", got.HookBead)
			}
			got.HookBead = want.HookBead
			got.UpdatedAt, want.UpdatedAt = time.Time{}, time.Time{}
			if got != want {
				t.Fatalf("agent bead record = %+v, intent-facts record = %+v: they differ on a field that must match", got, want)
			}
		})
	}
}

// TestPatrolAgentRecordSilentLog: AgentRecord logs why the intent record gave
// no answer, exactly once, naming the seat and the record's facts, only on the
// fallback to the agent bead; a record that answers or cannot be read logs none.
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
				seatfacts.Silence(tc.facts) + "); reading the agent bead\n"
			if logs.String() != want {
				t.Fatalf("logs = %q, want exactly one line %q", logs.String(), want)
			}
			if got.State != agentBeadRetireBead.State {
				t.Fatalf("AgentRecord state = %q, want the agent bead's %q", got.State, agentBeadRetireBead.State)
			}
		})
	}
}
