package cmd

import (
	"fmt"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/seatfacts"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/supervisor"
)

// seatAgentFields answers a seat's agent fields from its intent record when the
// record answers, and from its agent bead when the record is silent. A record
// that cannot be read is an error naming the seat, never the bead.
func seatAgentFields(seat string, readFacts func() (seatfacts.Facts, error), readSandbox func() (session.SandboxRecord, bool, error), beadFields *beads.AgentFields) (*beads.AgentFields, error) {
	facts, err := readFacts()
	if err != nil {
		return nil, fmt.Errorf("seat %s: reading its intent facts: %w", seat, err)
	}
	fields, answered := polecat.AgentFieldsFromFacts(facts)
	if !answered {
		return beadFields, nil
	}
	sandbox, found, err := readSandbox()
	if err != nil {
		return nil, fmt.Errorf("seat %s: reading its sandbox record: %w", seat, err)
	}
	// Branch is recorded outside the facts, so the sandbox record is its only
	// source; no record leaves it empty, which a reader treats as unknown.
	fields.Branch = ""
	if found {
		fields.Branch = sandbox.Branch
	}
	return fields, nil
}

// townSeatAgentFields is seatAgentFields bound to the town: the polecat's intent
// record, as polecat_spawn.go names its seat, and its session's sandbox record.
func townSeatAgentFields(townRoot, rigName, polecatName string, beadFields *beads.AgentFields) (*beads.AgentFields, error) {
	seat := supervisor.IntentSeat(supervisor.SeatFor(rigName, constants.RolePolecat, polecatName))
	sessionName := polecatSessionNameIn(rigName, polecatName)
	return seatAgentFields(
		fmt.Sprintf("%s/polecats/%s", rigName, polecatName),
		func() (seatfacts.Facts, error) { return seatfacts.Read(townRoot, seat) },
		func() (session.SandboxRecord, bool, error) { return session.ReadSandboxRecord(townRoot, sessionName) },
		beadFields,
	)
}
