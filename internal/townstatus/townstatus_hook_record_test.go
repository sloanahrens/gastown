package townstatus

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/seatfacts"
)

// hookRecordSeat is the seat the record helper below writes.
func hookRecordSeat() intent.Seat {
	return intent.Seat{Rig: "myrig", Role: "polecat", Name: "alpha"}
}

// writeHookRecord writes the seat's intent record under townRoot.
func writeHookRecord(t *testing.T, townRoot string, rec intent.Record) {
	t.Helper()
	path := hookRecordSeat().Path(townRoot)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestAgentBeadRetireStatusNoBeads: the town status discovers a rig's agents
// from their seat records alone. A polecat's hook is the record's work bead,
// and no agent bead is read to title it (gt-on5qr6).
func TestAgentBeadRetireStatusNoBeads(t *testing.T) {
	t.Parallel()
	r := &rig.Rig{Name: "myrig", Path: filepath.Join(t.TempDir(), "myrig"), Polecats: []string{"alpha"}}
	read := func(string, intent.Seat) (seatfacts.Facts, error) {
		return seatfacts.Facts{SlungBead: "mr-recorded"}, nil
	}
	agents := discoverRigAgentsWith(testRegistry(), map[string]bool{}, r, nil, nil, true, read)
	if len(agents) != 1 {
		t.Fatalf("discovered %d agents, want the one polecat seat", len(agents))
	}
	a := agents[0]
	if a.HookBead != "mr-recorded" || !a.HasWork || a.State != "working" {
		t.Fatalf("agent = %+v, want the record's working hook mr-recorded", a)
	}
	if a.WorkTitle != "" {
		t.Fatalf("work title = %q, want none: no agent bead is read for a title", a.WorkTitle)
	}
}
