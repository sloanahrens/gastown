// Package seatrecord writes a seat's intent record for tests.
package seatrecord

import (
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/intent"
)

// Fields are the facts a test wants its seat to hold.
type Fields struct {
	AgentState, HookBead string // "working" is mapped; any other state writes no slung facts
}

var slungAt = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

// Write writes polecat rig/name's record: a working seat is slung on f.HookBead at slungAt, with no turn end.
func Write(t testing.TB, townRoot, rig, name string, f Fields) {
	t.Helper()
	_, err := intent.Update(townRoot, intent.Seat{Rig: rig, Role: "polecat", Name: name}, func(r *intent.Record) error {
		if f.AgentState == "working" {
			r.SlungBead, r.SlungAt = f.HookBead, slungAt
		}
		return nil
	})
	if err != nil {
		t.Fatalf("writing the intent record for %s/%s: %v", rig, name, err)
	}
}
