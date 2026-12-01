package cmd

import (
	"errors"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/session"
)

// TestSandboxSeatFieldsInjected: a set seat-fields function is what the method
// calls, with the arguments it was given, and its answer and error come back
// unchanged.
func TestSandboxSeatFieldsInjected(t *testing.T) {
	t.Parallel()
	bead := &beads.AgentFields{AgentState: "working", HookBead: "gt-bead"}
	want := &beads.AgentFields{AgentState: "done", HookBead: "gt-work", Branch: "polecat/ember/gt-work"}
	wantErr := errors.New("the injected read failed")
	called := false
	env := sandboxSeatEnv{seatFields: func(townRoot, rigName, polecatName string, beadFields *beads.AgentFields) (*beads.AgentFields, error) {
		called = true
		if townRoot != "/town" || rigName != "gastown" || polecatName != "ember" {
			t.Errorf("seatFields called with town %q, rig %q, polecat %q, want /town, gastown, ember", townRoot, rigName, polecatName)
		}
		if beadFields != bead {
			t.Errorf("seatFields called with bead fields %+v, want the caller's %+v", beadFields, bead)
		}
		return want, wantErr
	}}
	got, err := env.readSeatFields("/town", "gastown", "ember", bead)
	if !called {
		t.Fatal("readSeatFields did not call the set seat-fields function")
	}
	if got != want {
		t.Errorf("readSeatFields() = %+v, want the injected %+v", got, want)
	}
	if !errors.Is(err, wantErr) {
		t.Fatalf("readSeatFields() error = %v, want the injected %v", err, wantErr)
	}
}

// TestSandboxSeatFieldsReal: a nil field answers the seat's written intent
// record under the town it is given.
func TestSandboxSeatFieldsReal(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	if _, err := intent.Update(town, intent.Seat{Rig: "gastown", Role: "polecat", Name: "ember"}, func(r *intent.Record) error {
		r.TurnState, r.ExitType, r.CleanupStatus = "done", "COMPLETED", "clean"
		r.WorkBead, r.Agent, r.LastWorkBead = "gt-landing", "claude-sonnet", "gt-last"
		return nil
	}); err != nil {
		t.Fatalf("writing the intent record: %v", err)
	}
	// With no registry loaded the seat's session name is gt-ember, the file
	// its sandbox record is written to and the one the town read opens.
	if err := session.WriteSandboxRecord(town, session.SandboxRecord{Session: "gt-ember", Branch: "polecat/ember/gt-landing"}); err != nil {
		t.Fatalf("writing the sandbox record: %v", err)
	}
	bead := &beads.AgentFields{AgentState: "spawning"}
	got, err := (sandboxSeatEnv{}).readSeatFields(town, "gastown", "ember", bead)
	want := beads.AgentFields{AgentState: "done", HookBead: "gt-landing", ExitType: "COMPLETED", CleanupStatus: "clean", Agent: "claude-sonnet", LastSourceIssue: "gt-last", Branch: "polecat/ember/gt-landing"}
	if err != nil || got == nil || *got != want {
		t.Fatalf("readSeatFields() = %+v, %v, want %+v and no error", got, err, want)
	}
}
