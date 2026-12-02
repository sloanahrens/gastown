package cmd

import (
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

// TestAgentBeadRetirePoolReadNilBead: a nil agentBead answers no bead fields;
// the record alone answers the seat, and with neither source the read is empty.
func TestAgentBeadRetirePoolReadNilBead(t *testing.T) {
	t.Parallel()
	recorded := &beads.AgentFields{AgentState: "idle", CleanupStatus: "clean"}
	for _, c := range []struct {
		name string
		want *beads.AgentFields
	}{{"the record answers the seat", recorded}, {"neither source answers", nil}} {
		t.Run(c.name, func(t *testing.T) {
			reads := poolSeatReads{
				assigned: func(assignedIssueLookup, string, string) polecatActiveWorkEvidence {
					return polecatActiveWorkEvidence{}
				},
			}
			if c.want != nil {
				reads.seatFields = func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error) {
					return recorded, nil
				}
			}
			seat, _, err := poolReadSeatBeads(t.TempDir(), "gastown", "ember", reads)
			if err != nil || seat.fields != c.want {
				t.Fatalf("read = %+v, err = %v, want fields %+v and no error", seat, err, c.want)
			}
		})
	}
}
