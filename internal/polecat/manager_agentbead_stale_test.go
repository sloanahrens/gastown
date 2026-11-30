package polecat

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
)

// TestAgentBeadRetireStale holds DetectStalePolecats to the intent record: a
// recorded turn state decides the seat without the agent bead, a record with
// no turn state (empty, or a work bead only) reads the bead, and an unreadable
// record is an error, not a free seat (gt-gbtpjw).
func TestAgentBeadRetireStale(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		record    *intent.Record
		badRecord bool
		beadState string
		wantErr   string
		wantState string
		wantStale bool
	}{
		{name: "a recorded turn state decides the seat, not the agent bead", record: &intent.Record{TurnState: "stuck"}, beadState: "done", wantState: "stuck"},
		{name: "a finished turn on the record leaves the seat stale", record: &intent.Record{TurnState: "done"}, beadState: "stuck", wantState: "done", wantStale: true},
		{name: "a work bead with no turn state keeps the agent bead's protection", record: &intent.Record{WorkBead: "gt-work"}, beadState: "awaiting-gate", wantState: "awaiting-gate"},
		{name: "a seat with no recorded facts still reads the agent bead", beadState: "stuck", wantState: "stuck"},
		{name: "an unreadable record is an error, never a free seat", badRecord: true, beadState: "working", wantErr: "reading seat facts"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mgr, _, bd, _, _ := canonicalWithPolecats(t, true, "toast")
			mgr.tmux = newFakeProbe() // no session: the seat is not live
			bd.setAgent(t, mgr.agentBeadID("toast"), func(f *beads.AgentFields) { f.AgentState = tc.beadState })
			switch {
			case tc.badRecord:
				path := intentSeat(mgr.rig.Name, "toast").Path(mgr.townRoot)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
					t.Fatal(err)
				}
			case tc.record != nil:
				writeSeatRecord(t, mgr, "toast", *tc.record)
			}
			infos, err := mgr.DetectStalePolecats(0)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("DetectStalePolecats error = %v, want it to name %q", err, tc.wantErr)
				}
				if infos != nil {
					t.Fatalf("DetectStalePolecats returned %+v alongside the record error", infos)
				}
				return
			}
			if err != nil || len(infos) != 1 {
				t.Fatalf("DetectStalePolecats = %+v, %v; want the one polecat toast", infos, err)
			}
			if info := infos[0]; info.IsStale != tc.wantStale || info.AgentState != tc.wantState {
				t.Errorf("toast stale=%v agent_state=%q, want stale=%v agent_state=%q", info.IsStale, info.AgentState, tc.wantStale, tc.wantState)
			}
		})
	}
}
