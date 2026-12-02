package townstatus

import (
	"path/filepath"
	"testing"

	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/seatfacts"
)

// recordAgents builds the harness polecat's runtime as Gather does. A nil read
// is the default seatfacts.Read, which TestTownStatusRecordDefaultRead
// exercises.
func recordAgents(t *testing.T, townRoot string, read func(string, intent.Seat) (seatfacts.Facts, error)) []AgentRuntime {
	t.Helper()
	r := &rig.Rig{Name: "myrig", Path: filepath.Join(townRoot, "myrig"), Polecats: []string{"alpha"}}
	readSeat := read
	if readSeat == nil {
		readSeat = seatfacts.Read
	}
	return discoverRigAgentsWith(testRegistry(), map[string]bool{}, r, nil, nil, true, readSeat)
}

// TestTownStatusRecord: a working and a done polecat recorded only in the
// intent record show that record's work and state.
func TestTownStatusRecord(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		facts seatfacts.Facts
		state string
	}{
		{"working sling", seatfacts.Facts{SlungBead: "mr-recorded"}, "working"},
		{"done turn", seatfacts.Facts{TurnState: "done", WorkBead: "mr-recorded"}, "done"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agents := recordAgents(t, t.TempDir(),
				func(string, intent.Seat) (seatfacts.Facts, error) { return tc.facts, nil })
			if a := agents[0]; a.State != tc.state || a.HookBead != "mr-recorded" {
				t.Fatalf("agent = %+v, want the record's %s on mr-recorded", a, tc.state)
			}
		})
	}
}

// TestTownStatusRecordSilent: a silent record leaves the polecat with no hook
// and not working.
func TestTownStatusRecordSilent(t *testing.T) {
	t.Parallel()
	agents := recordAgents(t, t.TempDir(),
		func(string, intent.Seat) (seatfacts.Facts, error) { return seatfacts.Facts{}, nil })
	if a := agents[0]; a.HookBead != "" || a.HasWork || a.State != "" {
		t.Fatalf("agent = %+v, want no hook and not working from a silent record", a)
	}
}

// TestTownStatusRecordDefaultRead: a nil read is seatfacts.Read and answers the
// record on disk.
func TestTownStatusRecordDefaultRead(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	writeHookRecord(t, townRoot, intent.Record{TurnState: "done", WorkBead: "mr-recorded"})
	agents := recordAgents(t, townRoot, nil)
	if a := agents[0]; a.HookBead != "mr-recorded" || a.State != "done" {
		t.Fatalf("agent = %+v, want the record's mr-recorded hook and done state", a)
	}
}
