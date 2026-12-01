package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/session"
)

// TestSeatAgentFieldsTownRecord: the intent record answers the fields and the
// sandbox record answers the branch.
func TestSeatAgentFieldsTownRecord(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	// The seat is spelled out, so a binding that names another seat finds no record.
	if _, err := intent.Update(town, intent.Seat{Rig: "gastown", Role: "polecat", Name: "ember"}, func(r *intent.Record) error {
		r.TurnState, r.ExitType, r.CleanupStatus = "done", "COMPLETED", "clean"
		r.WorkBead, r.Agent, r.LastWorkBead = "gt-landing", "claude-sonnet", "gt-last"
		return nil
	}); err != nil {
		t.Fatalf("writing the intent record: %v", err)
	}
	// The branch is filed at the seat's session name, the one the binding reads.
	if err := session.WriteSandboxRecord(town, session.SandboxRecord{Session: polecatSessionNameIn("gastown", "ember"), Branch: "polecat/ember/gt-landing"}); err != nil {
		t.Fatalf("writing the sandbox record: %v", err)
	}
	got, err := townSeatAgentFields(town, "gastown", "ember", &beads.AgentFields{AgentState: "bead-state"})
	want := beads.AgentFields{AgentState: "done", HookBead: "gt-landing", ExitType: "COMPLETED", CleanupStatus: "clean", Agent: "claude-sonnet", LastSourceIssue: "gt-last", Branch: "polecat/ember/gt-landing"}
	if err != nil || got == nil || *got != want {
		t.Errorf("townSeatAgentFields() = %+v, %v, want %+v and no error", got, err, want)
	}
}

// TestSeatAgentFieldsTownSilent: a seat with no record answers the same bead pointer.
func TestSeatAgentFieldsTownSilent(t *testing.T) {
	t.Parallel()
	bead := &beads.AgentFields{AgentState: "stuck", HookBead: "gt-bead", Branch: "bead-branch"}
	if got, err := townSeatAgentFields(t.TempDir(), "gastown", "ember", bead); err != nil || got != bead {
		t.Errorf("townSeatAgentFields() = %+v, %v, want the bead's own %+v and no error", got, err, bead)
	}
}

// TestSeatAgentFieldsTownUnreadable: an unparseable record returns an error naming the seat.
func TestSeatAgentFieldsTownUnreadable(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	path := intent.Seat{Rig: "gastown", Role: "polecat", Name: "ember"}.Path(town)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("creating the record's directory: %v", err)
	}
	if err := os.WriteFile(path, []byte(`{"turn_state": "done"`), 0o644); err != nil {
		t.Fatalf("writing the malformed record: %v", err)
	}
	got, err := townSeatAgentFields(town, "gastown", "ember", &beads.AgentFields{AgentState: "working"})
	if got != nil {
		t.Errorf("townSeatAgentFields() = %+v, want nil fields", got)
	}
	if err == nil || !strings.Contains(err.Error(), "gastown/polecats/ember") {
		t.Fatalf("townSeatAgentFields() error = %v, want it naming gastown/polecats/ember", err)
	}
}
