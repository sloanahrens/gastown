package daemon

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/seatfacts"
)

var recordBase = time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)

// recordHost is a reap host whose intent-record read (a field the test
// replaces, never a town write) answers facts or readErr, over an agent bead
// hooked on hook (or not) — a decoy the clock must not read — and a bead
// closedID closed at closedAt.
func recordHost(t *testing.T, facts seatfacts.Facts, readErr error, hook, closedID string, closedAt time.Time) (*patrolScanHost, *workBD) {
	t.Helper()
	bd := newWorkBD(t)
	agent := beads.Issue{ID: beads.PolecatBeadIDWithPrefix("gt", "gastown", "onyx")}
	if hook != "" {
		agent.Description = beads.FormatAgentDescription("onyx", &beads.AgentFields{
			RoleType: constants.RolePolecat, Rig: "gastown", HookBead: hook})
	}
	bd.db.Seed(agent)
	bd.db.Seed(beads.Issue{ID: closedID, Status: "closed", ClosedAt: closedAt.Format(time.RFC3339)})
	h := reapHost(t, enabledCleanup("gastown"), bd, nil)
	h.seatFacts = func(string, intent.Seat) (seatfacts.Facts, error) { return facts, readErr }
	return h, bd
}

// TestAgentBeadRetireReapHookFacts: reapHookFromFacts answers the hooked work
// bead from the record alone, preferring the state's work bead over the last
// turn's bead, and answers none for a silent record with no last work bead.
func TestAgentBeadRetireReapHookFacts(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		facts seatfacts.Facts
		want  string
	}{
		{name: "a recorded turn answers its work bead", facts: seatfacts.Facts{TurnState: "working", WorkBead: "gt-turn", LastWorkBead: "gt-last"}, want: "gt-turn"},
		{name: "a working seat answers its slung bead", facts: seatfacts.Facts{SlungBead: "gt-slung", LastWorkBead: "gt-last"}, want: "gt-slung"},
		{name: "a silent record answers its last work bead", facts: seatfacts.Facts{LastWorkBead: "gt-last"}, want: "gt-last"},
		{name: "a silent record with no last work bead answers none", facts: seatfacts.Facts{}, want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := reapHookFromFacts(tc.facts); got != tc.want {
				t.Fatalf("reapHookFromFacts(%+v) = %q, want %q", tc.facts, got, tc.want)
			}
		})
	}
}

// TestAgentBeadRetireReapHookRecordOnly: the hooked work bead comes from the
// record alone: a recorded turn's work bead, else the last work bead, and a
// silent record answers none whatever the agent bead holds (its hook, closed
// later, must not move the clock).
func TestAgentBeadRetireReapHookRecordOnly(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		facts seatfacts.Facts
		work  string
		close time.Time
		want  time.Time
	}{
		{"a recorded turn answers its work bead", seatfacts.Facts{UpdatedAt: recordBase, TurnState: "working", WorkBead: "gt-work"}, "gt-work", recordBase.Add(time.Hour), recordBase.Add(time.Hour)},
		{"a finished seat answers its last work bead", seatfacts.Facts{UpdatedAt: recordBase, TurnState: "done", LastWorkBead: "gt-last"}, "gt-last", recordBase.Add(2 * time.Hour), recordBase.Add(2 * time.Hour)},
		{"a silent record answers none, not the agent bead's hook", seatfacts.Facts{UpdatedAt: recordBase}, "gt-hook", recordBase.Add(3 * time.Hour), recordBase},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, _ := recordHost(t, tc.facts, nil, "gt-hook", tc.work, tc.close)
			if got, err := h.IdleSince("gastown", "onyx"); err != nil || !got.Equal(tc.want) {
				t.Fatalf("IdleSince = %v, %v, want %v", got, err, tc.want)
			}
		})
	}
}

// TestAgentBeadRetireReapHookUnreadable: an unreadable record is an error and no
// clock, never the agent bead's hook, so the seat's work is not released.
func TestAgentBeadRetireReapHookUnreadable(t *testing.T) {
	t.Parallel()
	readErr := errors.New("the intent record is unreadable")
	h, bd := recordHost(t, seatfacts.Facts{UpdatedAt: recordBase}, readErr, "gt-hook", "gt-hook", recordBase.Add(3*time.Hour))
	got, err := h.IdleSince("gastown", "onyx")
	if !errors.Is(err, readErr) || !got.IsZero() {
		t.Fatalf("IdleSince = %v, %v, want the zero time and %v", got, err, readErr)
	}
	if calls := bd.calls(t); strings.Contains(calls, "show gt-hook") {
		t.Fatalf("reads = %q, want no read of the work bead: the record was not read", calls)
	}
}
