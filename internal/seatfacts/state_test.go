package seatfacts

import (
	"testing"

	"github.com/steveyegge/gastown/internal/intent"
)

// stateRow is one case for State: the facts it reads and the answer it gives.
type stateRow struct {
	name         string
	f            Facts
	wantState    string
	wantWorkBead string
	wantAnswered bool
}

// checkStateRows runs each row against State and reports the answer that
// differs from the row's.
func checkStateRows(t *testing.T, rows []stateRow) {
	t.Helper()
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			state, workBead, answered := State(tc.f)
			if state != tc.wantState || workBead != tc.wantWorkBead || answered != tc.wantAnswered {
				t.Errorf("State = (%q, %q, %t), want (%q, %q, %t)",
					state, workBead, answered, tc.wantState, tc.wantWorkBead, tc.wantAnswered)
			}
		})
	}
}

// TestState holds State to one answer per rule, and to the silent answer for
// a record whose only facts are history.
func TestState(t *testing.T) {
	t.Parallel()
	checkStateRows(t, []stateRow{
		{
			name:         "a turn state with its work bead",
			f:            Facts{TurnState: "stuck", WorkBead: "gt-work"},
			wantState:    "stuck",
			wantWorkBead: "gt-work",
			wantAnswered: true,
		},
		{
			name:         "a turn state with no work bead",
			f:            Facts{TurnState: "done"},
			wantState:    "done",
			wantAnswered: true,
		},
		{
			name:         "an open sling with no work bead",
			f:            Facts{SlungBead: "gt-slung"},
			wantState:    "working",
			wantWorkBead: "gt-slung",
			wantAnswered: true,
		},
		{
			name:         "a submitted work bead only",
			f:            Facts{WorkBead: "gt-work"},
			wantState:    "done",
			wantWorkBead: "gt-work",
			wantAnswered: true,
		},
		{
			name: "a silent record",
			f:    Facts{},
		},
		{
			name: "a silent record with only history",
			f: Facts{
				Agent:        "claude",
				ExitType:     "COMPLETED",
				LastWorkBead: "gt-last",
				Desired:      intent.DesiredSubmitted,
			},
		},
	})
}

// TestStatePrecedence holds the rules that overlap to the answer of the rule
// that comes first.
func TestStatePrecedence(t *testing.T) {
	t.Parallel()
	checkStateRows(t, []stateRow{
		{
			name:         "a turn state beats an open sling",
			f:            Facts{TurnState: "stuck", SlungBead: "gt-slung", WorkBead: "gt-work"},
			wantState:    "stuck",
			wantWorkBead: "gt-work",
			wantAnswered: true,
		},
		{
			name:         "an open sling with a work bead answers working on the work bead",
			f:            Facts{SlungBead: "gt-slung", WorkBead: "gt-work"},
			wantState:    "working",
			wantWorkBead: "gt-work",
			wantAnswered: true,
		},
		{
			name: "a sling whose turn ended with no turn state and no work bead is silent",
			f:    Facts{SlungBead: "gt-slung", TurnEndedAt: retireNow},
		},
	})
}
