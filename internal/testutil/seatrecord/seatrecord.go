// Package seatrecord writes a seat's intent record for tests.
package seatrecord

import (
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/intent"
)

// Fields are the facts a test wants its seat to hold.
// AgentState "working" slings the seat; "done", "stuck" and "awaiting-gate"
// write a turn end; any other state writes nothing.
type Fields struct {
	AgentState, HookBead string
}

var slungAt = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

// Write writes polecat rig/name's record: a working seat is slung on f.HookBead
// at slungAt, with no turn end; a seat whose turn ended as done, stuck or
// awaiting-gate has that TurnState and f.HookBead as its work bead.
func Write(t testing.TB, townRoot, rig, name string, f Fields) {
	t.Helper()
	_, err := intent.Update(townRoot, intent.Seat{Rig: rig, Role: "polecat", Name: name}, func(r *intent.Record) error {
		switch f.AgentState {
		case "working":
			r.SlungBead, r.SlungAt = f.HookBead, slungAt
		case "done", "stuck", "awaiting-gate":
			r.TurnState, r.WorkBead = f.AgentState, f.HookBead
		}
		return nil
	})
	if err != nil {
		t.Fatalf("writing the intent record for %s/%s: %v", rig, name, err)
	}
}
