package daemon

import (
	"errors"
	"os"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/done"
)

// seedState is the agent-bead state these tests seed and then assert the clear
// left untouched.
const seedState = string(beads.AgentStateWorking)

// TestPatrolClearStuckRecordClears: a record that reads stuck with the wanted
// exit is cleared and answers true, leaving the agent bead as it was. The bead
// reads another state, so only the record can have decided.
func TestPatrolClearStuckRecordClears(t *testing.T) {
	t.Parallel()
	for _, exit := range []string{done.ExitEscalated, done.ExitDeferred} {
		t.Run(exit, func(t *testing.T) {
			t.Parallel()
			h, db, town, id := clearTown(t, seedState, "")
			seedTurn(t, town, string(beads.AgentStateStuck), exit)
			changed, err := h.ClearStuckExit(clearSeat.Rig, clearSeat.Name, exit)
			if err != nil || !changed {
				t.Fatalf("ClearStuckExit = %v, %v; want true, nil", changed, err)
			}
			wantRecord(t, town, "", "")
			wantBead(t, db, id, seedState, "")
		})
	}
}

// TestPatrolClearStuckRecordSkips: another exit, another state and a silent
// record answer false and write nothing, even though the agent bead reads
// stuck: the record alone decides.
func TestPatrolClearStuckRecordSkips(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, state, exit string
		seed              bool
	}{
		{"another exit", string(beads.AgentStateStuck), done.ExitDeferred, true},
		{"another state", string(beads.AgentStateDone), done.ExitEscalated, true},
		{"a silent record", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, db, town, id := clearTown(t, string(beads.AgentStateStuck), done.ExitEscalated)
			if tc.seed {
				seedTurn(t, town, tc.state, tc.exit)
			}
			changed, err := h.ClearStuckExit(clearSeat.Rig, clearSeat.Name, done.ExitEscalated)
			if err != nil || changed {
				t.Fatalf("ClearStuckExit = %v, %v; want false, nil", changed, err)
			}
			wantBead(t, db, id, string(beads.AgentStateStuck), done.ExitEscalated)
			if tc.seed {
				wantRecord(t, town, tc.state, tc.exit)
				return
			}
			if _, err := os.ReadFile(clearSeat.Path(town)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("record file exists (read error %v); want it never created", err)
			}
		})
	}
}

// TestPatrolClearStuckRecordUnreadable: a record that cannot be read is an
// error with no write, never a false answer or a free seat, even though the
// agent bead reads idle.
func TestPatrolClearStuckRecordUnreadable(t *testing.T) {
	t.Parallel()
	h, db, town, id := clearTown(t, string(beads.AgentStateIdle), "")
	seedTurn(t, town, string(beads.AgentStateStuck), done.ExitEscalated)
	broken := []byte("{not json")
	if err := os.WriteFile(clearSeat.Path(town), broken, 0o644); err != nil {
		t.Fatal(err)
	}
	changed, err := h.ClearStuckExit(clearSeat.Rig, clearSeat.Name, done.ExitEscalated)
	if err == nil || changed {
		t.Fatalf("ClearStuckExit = %v, %v; want false, an error", changed, err)
	}
	if after, err := os.ReadFile(clearSeat.Path(town)); err != nil || string(after) != string(broken) {
		t.Fatalf("unreadable record rewritten to %s (read error %v)", after, err)
	}
	wantBead(t, db, id, string(beads.AgentStateIdle), "")
}
