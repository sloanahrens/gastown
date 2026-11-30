package polecat

import (
	"errors"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/seatfacts"
)

// TestAgentBeadRetireSeatWorkBead holds seatWorkBead to its contract: the
// record's work_bead answers a seat whose record has intent facts, and a
// record that could not be read is the error with no bead id, whatever hook
// the agent bead still holds.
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
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := seatWorkBead(tc.facts, tc.readErr, tc.fields)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("seatWorkBead(%+v, %v) error = %v, want %v", tc.facts, tc.readErr, err, tc.wantErr)
			}
			if got != tc.want {
				t.Fatalf("seatWorkBead(%+v, %v) bead = %q, want %q", tc.facts, tc.readErr, got, tc.want)
			}
		})
	}
}
