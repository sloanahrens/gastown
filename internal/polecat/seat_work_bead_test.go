package polecat

import (
	"errors"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/seatfacts"
)

// TestAgentBeadRetireSeatWorkBead holds seatWorkBead to its contract: the
// record's work_bead answers a seat whose record has one; an empty work_bead
// falls back to the agent bead's hook_bead, even when a turn state is recorded,
// because the record writes work_bead only at submission; a record that could
// not be read and missing agent-bead fields are errors with no bead id.
func TestAgentBeadRetireSeatWorkBead(t *testing.T) {
	t.Parallel()
	readErr := errors.New("intent record unreadable")
	tests := []struct {
		name    string
		facts   seatfacts.Facts
		readErr error
		fields  *beads.AgentFields
		want    string
		wantErr error
	}{
		{
			name:    "a read error answers no bead and is returned",
			facts:   seatfacts.Facts{WorkBead: "gt-record"},
			readErr: readErr,
			fields:  &beads.AgentFields{HookBead: "gt-agent"},
			wantErr: readErr,
		},
		{
			name:   "a seat with intent facts answers the record's work bead",
			facts:  seatfacts.Facts{WorkBead: "gt-record"},
			fields: &beads.AgentFields{HookBead: "gt-agent"},
			want:   "gt-record",
		},
		{
			name:   "a seat with no intent facts answers the agent bead's hook",
			facts:  seatfacts.Facts{},
			fields: &beads.AgentFields{HookBead: "gt-agent"},
			want:   "gt-agent",
		},
		{
			name:   "a recorded turn state with no work bead keeps the agent bead's hook",
			facts:  seatfacts.Facts{TurnState: "stuck", ExitType: "ESCALATED"},
			fields: &beads.AgentFields{HookBead: "gt-agent"},
			want:   "gt-agent",
		},
		{
			name:    "nil agent-bead fields answer no bead and an error",
			facts:   seatfacts.Facts{},
			fields:  nil,
			wantErr: errSeatWorkBeadNoAgentFields,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := seatWorkBead(tc.facts, tc.readErr, tc.fields)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("seatWorkBead(%+v, %v, %+v) error = %v, want %v", tc.facts, tc.readErr, tc.fields, err, tc.wantErr)
			}
			if got != tc.want {
				t.Fatalf("seatWorkBead(%+v, %v, %+v) bead = %q, want %q", tc.facts, tc.readErr, tc.fields, got, tc.want)
			}
		})
	}
}
