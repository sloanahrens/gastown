package polecat

import (
	"errors"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/seatfacts"
)

// TestAgentBeadRetireOrphanFacts holds orphanSeatFactsBlocker to its contract:
// a read error is returned with nothing answered, each finished-turn fact
// blocks and names itself, and facts with none do not answer.
func TestAgentBeadRetireOrphanFacts(t *testing.T) {
	t.Parallel()
	readErr := errors.New("intent record unreadable")
	tests := []struct {
		name     string
		facts    seatfacts.Facts
		readErr  error
		blocker  string
		answered bool
		wantErr  error
	}{
		{name: "a read error answers nothing and is returned", readErr: readErr, wantErr: readErr},
		{name: "a turn state blocks and names itself", facts: seatfacts.Facts{TurnState: "stuck"}, blocker: "turn_state=stuck", answered: true},
		{name: "an exit type blocks and names itself", facts: seatfacts.Facts{ExitType: "DEFERRED"}, blocker: "exit_type=DEFERRED", answered: true},
		{name: "a cleanup status blocks and names itself", facts: seatfacts.Facts{CleanupStatus: "has_uncommitted"}, blocker: "cleanup_status=has_uncommitted", answered: true},
		{name: "a work bead blocks and names itself", facts: seatfacts.Facts{WorkBead: "gt-hook"}, blocker: "work_bead=gt-hook", answered: true},
		{name: "a last work bead blocks and names itself", facts: seatfacts.Facts{LastWorkBead: "gt-last"}, blocker: "last_work_bead=gt-last", answered: true},
		{
			name:     "the first set fact is the one named",
			facts:    seatfacts.Facts{TurnState: "done", ExitType: "DONE", WorkBead: "gt-hook"},
			blocker:  "turn_state=done",
			answered: true,
		},
		{name: "no facts do not answer, so the agent bead is read"},
		{
			name:  "a record written for something other than a turn does not answer",
			facts: seatfacts.Facts{UpdatedAt: time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gotBlocker, gotAnswered, err := orphanSeatFactsBlocker(tc.facts, tc.readErr)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("orphanSeatFactsBlocker(%+v, %v) error = %v, want %v", tc.facts, tc.readErr, err, tc.wantErr)
			}
			if gotBlocker != tc.blocker || gotAnswered != tc.answered {
				t.Fatalf("orphanSeatFactsBlocker(%+v, %v) = %q, %v, want %q, %v",
					tc.facts, tc.readErr, gotBlocker, gotAnswered, tc.blocker, tc.answered)
			}
		})
	}
}
