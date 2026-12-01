package polecat

import (
	"fmt"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/seatfacts"
	"github.com/steveyegge/gastown/internal/session"
)

// SeatFields answers a seat's agent fields from its intent record when the
// record answers, and from beadFields when it is silent. Branch comes from the
// seat's sandbox record, empty when there is none. A record that cannot be
// read is an error naming the seat, never beadFields.
func (m *Manager) SeatFields(name string, beadFields *beads.AgentFields) (*beads.AgentFields, error) {
	seat := intentSeat(m.rig.Name, name)
	facts, err := seatfacts.Read(m.townRoot, seat)
	if err != nil {
		return nil, fmt.Errorf("seat %s: %w", seat, err)
	}
	fields, answered := AgentFieldsFromFacts(facts)
	if !answered {
		return beadFields, nil
	}
	// No record leaves the branch empty: ReadSandboxRecord answers a zero one.
	rec, _, err := session.ReadSandboxRecord(m.townRoot, m.sessionName(name))
	if err != nil {
		return nil, fmt.Errorf("seat %s: reading its sandbox record: %w", seat, err)
	}
	fields.Branch = rec.Branch
	return fields, nil
}
