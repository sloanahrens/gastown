package polecat

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

// TestAgentBeadRetireStale holds DetectStalePolecats to the intent record: a
// seat with facts is judged from the record before the agent bead, a seat with
// none still reads the bead, and an unreadable record is an error, not a free
// seat (gt-gbtpjw).
func TestAgentBeadRetireStale(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		seatJSON     string
		beadState    string
		wantErr      string
		wantState    string
		wantBeadRead bool
	}{
		{name: "a seat with recorded turn facts is judged from the record", seatJSON: `{"turn_state":"stuck"}`, beadState: "working", wantState: "stuck"},
		{name: "a seat with no facts still reads the agent bead", beadState: "stuck", wantState: "stuck", wantBeadRead: true},
		{name: "an unreadable record is an error, never a free seat", seatJSON: "{not json", wantErr: "reading seat facts"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mgr, _, bd, _, _ := canonicalWithPolecats(t, true, "toast")
			mgr.tmux = newFakeProbe() // no session: the seat is not live
			bd.setAgent(t, mgr.agentBeadID("toast"), func(f *beads.AgentFields) {
				f.AgentState = tc.beadState
			})
			if tc.seatJSON != "" {
				path := intentSeat(mgr.rig.Name, "toast").Path(mgr.townRoot)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(tc.seatJSON), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			// List() runs inside DetectStalePolecats and reads beads too, so
			// its count is the baseline a seat's own bead read adds to.
			before := bd.readCount()
			if _, err := mgr.List(); err != nil {
				t.Fatalf("List: %v", err)
			}
			listReads := bd.readCount() - before
			before = bd.readCount()
			infos, err := mgr.DetectStalePolecats(0)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("DetectStalePolecats error = %v, want it to name %q", err, tc.wantErr)
				}
				if infos != nil {
					t.Fatalf("DetectStalePolecats returned %+v with the record error; an unreadable record must not free the seat", infos)
				}
			} else {
				if err != nil {
					t.Fatalf("DetectStalePolecats: %v", err)
				}
				if len(infos) != 1 {
					t.Fatalf("infos = %+v, want the one polecat toast", infos)
				}
				if info := infos[0]; info.IsStale || info.AgentState != tc.wantState {
					t.Errorf("toast stale=%v agent_state=%q, want not stale with %q", info.IsStale, info.AgentState, tc.wantState)
				}
			}
			wantReads := listReads
			if tc.wantBeadRead {
				wantReads++
			}
			if reads := bd.readCount() - before; reads != wantReads {
				t.Errorf("bead reads during detection = %d, want %d (a bare List reads %d)", reads, wantReads, listReads)
			}
		})
	}
}
