package polecat

import (
	"errors"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/seatfacts"
)

// TestAgentBeadRetireReclaimWorkBeadRecordOnly holds seatWorkBead to the intent
// record: a record naming a work bead answers it, a working seat answers its
// slung bead, and a silent record or a turn with no work bead answers none. The
// function takes no agent-bead fields, so nothing the agent bead holds can
// change the answer.
func TestAgentBeadRetireReclaimWorkBeadRecordOnly(t *testing.T) {
	t.Parallel()
	ended := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	tests := []struct {
		name  string
		facts seatfacts.Facts
		want  string
	}{
		{name: "a record naming a work bead answers it", facts: seatfacts.Facts{WorkBead: "gt-record"}, want: "gt-record"},
		{name: "a working seat answers its slung bead", facts: seatfacts.Facts{SlungBead: "gt-slung"}, want: "gt-slung"},
		{name: "a working seat answers the record's work bead when it names one", facts: seatfacts.Facts{SlungBead: "gt-slung", WorkBead: "gt-record"}, want: "gt-record"},
		{name: "a recorded turn with no work bead answers none", facts: seatfacts.Facts{TurnState: "stuck", ExitType: "ESCALATED"}},
		{name: "a seat whose sling has ended answers none", facts: seatfacts.Facts{SlungBead: "gt-slung", TurnEndedAt: ended}},
		{name: "a silent record answers none", facts: seatfacts.Facts{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := seatWorkBead(tc.facts, nil)
			if err != nil {
				t.Fatalf("seatWorkBead(%+v, nil) error = %v, want nil", tc.facts, err)
			}
			if got != tc.want {
				t.Fatalf("seatWorkBead(%+v, nil) bead = %q, want %q", tc.facts, got, tc.want)
			}
		})
	}
}

// TestAgentBeadRetireReclaimWorkBeadUnreadable holds seatWorkBead to refusing a
// record it could not read: the read error comes back with no bead id, whatever
// facts the failed read left, so the reclaim is refused rather than answered
// from the agent bead.
func TestAgentBeadRetireReclaimWorkBeadUnreadable(t *testing.T) {
	t.Parallel()
	readErr := errors.New("intent record unreadable")
	tests := []struct {
		name  string
		facts seatfacts.Facts
	}{
		{name: "a failed read that named a work bead answers none", facts: seatfacts.Facts{WorkBead: "gt-record"}},
		{name: "the fail-closed facts of a failed read answer none", facts: seatfacts.Facts{Desired: intent.DesiredPark, Held: true}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := seatWorkBead(tc.facts, readErr)
			if !errors.Is(err, readErr) {
				t.Fatalf("seatWorkBead(%+v, %v) error = %v, want %v", tc.facts, readErr, err, readErr)
			}
			if got != "" {
				t.Fatalf("seatWorkBead(%+v, %v) bead = %q, want none", tc.facts, readErr, got)
			}
		})
	}
}
