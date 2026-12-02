// Package seatrecord writes a seat's intent record for tests.
package seatrecord

import (
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/intent"
)

// Fields are the facts a test wants its seat to hold. AgentState "working"
// slings the seat, "done", "stuck" and "awaiting-gate" write a turn end, an
// empty state writes none, and any other state fails the test.
type Fields struct {
	AgentState, HookBead    string
	ExitType, CleanupStatus string
	Agent, LastSourceIssue  string
}

var slungAt = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

// Write writes polecat rig/name's record: the facts that reach it directly, a
// working seat slung on f.HookBead at slungAt, or the turn end named by done,
// stuck or awaiting-gate. A state a record cannot hold fails the test.
func Write(t testing.TB, townRoot, rig, name string, f Fields) {
	t.Helper()
	switch {
	case f.AgentState == "working", f.AgentState == "done",
		f.AgentState == "stuck", f.AgentState == "awaiting-gate",
		f.AgentState == "" && f.HookBead == "":
	default:
		t.Fatalf("agent state %q with hook bead %q is a fact no record can hold", f.AgentState, f.HookBead)
	}
	_, err := intent.Update(townRoot, intent.Seat{Rig: rig, Role: "polecat", Name: name}, func(r *intent.Record) error {
		r.ExitType, r.CleanupStatus, r.Agent, r.LastWorkBead = f.ExitType, f.CleanupStatus, f.Agent, f.LastSourceIssue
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
