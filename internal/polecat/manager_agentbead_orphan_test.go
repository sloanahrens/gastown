package polecat

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/intent"
)

// TestAgentBeadRetireOrphanRemoval holds removePartialOrphanPolecatDir to the
// intent record it reads: a seat with facts is refused before the agent bead,
// a seat with none still reads the bead, and an unreadable record is an error
// that leaves the directory in place (gt-hbrg6i).
func TestAgentBeadRetireOrphanRemoval(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		record   func(t *testing.T, m *Manager, name string)
		wantErr  string
		wantRead bool
	}{
		{
			name: "a seat with intent facts is refused before the agent bead",
			record: func(t *testing.T, m *Manager, name string) {
				writeSeatRecord(t, m, name, intent.Record{TurnState: "done"})
			},
			wantErr: "turn_state=done",
		},
		{
			name:     "a seat with no facts still reads the agent bead",
			wantErr:  "agent_bead=",
			wantRead: true,
		},
		{
			name: "an unreadable record is an error and the directory stays",
			record: func(t *testing.T, m *Manager, name string) {
				path := intentSeat(m.rig.Name, name).Path(m.townRoot)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
					t.Fatal(err)
				}
			},
			wantErr: "reading seat facts",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mgr, _, bd, _ := canonicalRig(t)
			mgr.tmux = newFakeProbe() // no session: the seat is not live
			if _, err := mgr.AddWithOptions("toast", AddOptions{}); err != nil {
				t.Fatalf("AddWithOptions: %v", err)
			}
			if tc.record != nil {
				tc.record(t, mgr, "toast")
			}
			before := bd.readCount()
			err := mgr.removePartialOrphanPolecatDir("toast", mgr.polecatDir("toast"))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("removePartialOrphanPolecatDir error = %v, want it to name %q", err, tc.wantErr)
			}
			if _, statErr := os.Stat(mgr.polecatDir("toast")); statErr != nil {
				t.Fatalf("refused removal removed the directory: %v", statErr)
			}
			if read := bd.readCount() > before; read != tc.wantRead {
				t.Errorf("agent bead read = %v, want %v", read, tc.wantRead)
			}
		})
	}
}
