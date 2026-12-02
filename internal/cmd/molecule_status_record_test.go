package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/intent"
)

func recordPolecat(t *testing.T, town, body string) {
	t.Helper()
	path := intent.Seat{Rig: "gastown", Role: "polecat", Name: "nux"}.Path(town)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestMoleculeStatusRecordSet: a recorded polecat reports its id, and the empty store has no bead to supply it.
func TestMoleculeStatusRecordSet(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	recordPolecat(t, town, `{}`)
	if got := resolveHookAgentBeadID("gastown/polecats/nux", RolePolecat, town, town, beadsfake.New()); got != "gt-gastown-polecat-nux" {
		t.Errorf("agent_bead_id = %q, want the recorded polecat's id", got)
	}
}

// TestMoleculeStatusRecordEmpty: a missing or unreadable polecat record reports no id.
func TestMoleculeStatusRecordEmpty(t *testing.T) {
	t.Parallel()
	for _, body := range []string{"", "{not json"} {
		town := t.TempDir()
		if body != "" {
			recordPolecat(t, town, body)
		}
		fake := beadsfake.New()
		fake.Seed(beads.Issue{ID: "gt-gastown-polecat-nux", Type: "agent"})
		if got := resolveHookAgentBeadID("gastown/polecats/nux", RolePolecat, town, town, fake); got != "" {
			t.Errorf("agent_bead_id = %q for record %q, want empty", got, body)
		}
	}
}

// TestMoleculeStatusRecordOtherRole: a crew seat keeps the agent bead check.
func TestMoleculeStatusRecordOtherRole(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	fake := beadsfake.New()
	fake.Seed(beads.Issue{ID: "gt-gastown-crew-max", Type: "agent"})
	if got := resolveHookAgentBeadID("gastown/crew/max", RoleCrew, town, town, fake); got != "gt-gastown-crew-max" {
		t.Errorf("agent_bead_id = %q, want the crew agent bead's id", got)
	}
}
