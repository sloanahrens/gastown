package polecat

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/testutil/seatrecord"
)

// TestAgentBeadRetireStale holds DetectStalePolecats to the intent record: a
// recorded turn state decides the seat, a work bead with no turn state is a
// turn not yet ended (done, unprotected), and an unreadable record is an
// error, not a free seat (gt-gbtpjw). The agent bead is never read (gt-8h5ktu).
func TestAgentBeadRetireStale(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		record    *intent.Record
		seat      *seatrecord.Fields
		badRecord bool
		beadState string
		wantErr   string
		wantState string
		wantStale bool
	}{
		{name: "a recorded turn state decides the seat, not the agent bead", record: &intent.Record{TurnState: "stuck"}, beadState: "done", wantState: "stuck"},
		{name: "a finished turn on the record leaves the seat stale", record: &intent.Record{TurnState: "done"}, beadState: "stuck", wantState: "done", wantStale: true},
		// The awaiting-gate protection is honoured from the record's turn state;
		// the bead's state is ignored. No code writes this today, so the row
		// seeds it directly (gt-8h5ktu).
		{name: "a recorded awaiting-gate turn keeps the seat protected", seat: &seatrecord.Fields{AgentState: "awaiting-gate", HookBead: "gt-work"}, beadState: "done", wantState: "awaiting-gate"},
		// A work bead with no turn state is a turn not yet ended, not an
		// awaiting-gate one, so the seat is not protected.
		{name: "a work bead with no turn state is a turn not yet ended, not protected", record: &intent.Record{WorkBead: "gt-work"}, beadState: "awaiting-gate", wantState: "done", wantStale: true},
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
			case tc.seat != nil:
				seatrecord.Write(t, mgr.townRoot, mgr.rig.Name, "toast", *tc.seat)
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

// TestAgentBeadRetireStaleScanRecordOnly: a silent intent record (no facts for
// the seat) leaves the scan's agent state empty whatever the agent bead says,
// because DetectStalePolecats no longer reads the bead (gt-8h5ktu).
func TestAgentBeadRetireStaleScanRecordOnly(t *testing.T) {
	t.Parallel()
	for _, beadState := range []string{"stuck", "awaiting-gate", "working", "done"} {
		t.Run(beadState, func(t *testing.T) {
			t.Parallel()
			mgr, _, bd, _, _ := canonicalWithPolecats(t, true, "toast")
			mgr.tmux = newFakeProbe()
			bd.setAgent(t, mgr.agentBeadID("toast"), func(f *beads.AgentFields) { f.AgentState = beadState })
			infos, err := mgr.DetectStalePolecats(0)
			if err != nil || len(infos) != 1 {
				t.Fatalf("DetectStalePolecats = %+v, %v; want the one polecat toast", infos, err)
			}
			if got := infos[0].AgentState; got != "" {
				t.Errorf("toast agent_state = %q with agent bead %q and a silent record, want empty", got, beadState)
			}
		})
	}
}
