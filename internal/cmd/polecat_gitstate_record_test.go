package cmd

import (
	"io"
	"os"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/polecat"
)

// TestPolecatGitStateRecordAgent: a seat whose agent bead records no agent is probed with its intent record's agent.
func TestPolecatGitStateRecordAgent(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	if _, err := intent.Update(town, intent.Seat{Rig: "gastown", Role: "polecat", Name: "nux"}, func(r *intent.Record) error { r.TurnState, r.Agent = "working", "codex-record"; return nil }); err != nil {
		t.Fatalf("writing the intent record: %v", err)
	}
	reads := polecatGitStateReadsFor(beadsfake.New(), town, "gastown", "nux", "gt-gastown-polecat-nux")
	reads.probe = func(agent, _ string) (polecat.LiveGitState, bool) {
		if agent != "codex-record" {
			t.Errorf("probe asked about agent %q, want the record's codex-record", agent)
		}
		return polecat.LiveGitState{}, true
	}
	if err := reportPolecatGitState(io.Discard, "gastown", "nux", "/stale/host/clone", "gt-nux", reads, false); err != nil {
		t.Fatalf("reportPolecatGitState: %v", err)
	}
}

// TestPolecatGitStateRecordUnreadable: a record that cannot be parsed is an error, never the bead answering for it.
func TestPolecatGitStateRecordUnreadable(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	if _, err := intent.Update(town, intent.Seat{Rig: "gastown", Role: "polecat", Name: "nux"}, func(*intent.Record) error { return nil }); err != nil {
		t.Fatalf("writing the intent record: %v", err)
	}
	if err := os.WriteFile(intent.Seat{Rig: "gastown", Role: "polecat", Name: "nux"}.Path(town), []byte(`{"turn_state": "done"`), 0o644); err != nil {
		t.Fatalf("writing the malformed record: %v", err)
	}
	if _, err := polecatGitStateReadsFor(beadsfake.New(), town, "gastown", "nux", "gt-gastown-polecat-nux").agent(); err == nil || !strings.Contains(err.Error(), "reading its intent facts") {
		t.Errorf("agent read error = %v, want the unreadable record's error", err)
	}
}
