package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
)

// seatReadOverTown is the seat read over the town's record and canned beads.
func seatReadOverTown(beadFields *beads.AgentFields, beadErr error, work string) poolSeatReads {
	return poolSeatReads{
		agentBead: func(beads.Client, string) (*beads.Issue, *beads.AgentFields, error) {
			return &beads.Issue{ID: "gt-gastown-polecat-ember"}, beadFields, beadErr
		},
		assigned: func(assignedIssueLookup, string, string) polecatActiveWorkEvidence {
			return polecatActiveWorkEvidence{}
		},
		show: func(_ beads.Client, id string) (*beads.Issue, error) {
			if id != work {
				return nil, beads.ErrNotFound
			}
			return &beads.Issue{ID: id, Status: string(beads.StatusHooked)}, nil
		},
		seatFields: townSeatAgentFields,
	}
}

// TestPoolSeatRecordRecord: a working seat recorded only in the intent record is
// held with its work bead, though its agent bead read failed.
func TestPoolSeatRecordRecord(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	if _, err := intent.Update(town, intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "ember"}, func(r *intent.Record) error { r.SlungBead = "gt-record-work"; return nil }); err != nil {
		t.Fatalf("writing the intent record: %v", err)
	}
	reads := seatReadOverTown(nil, errors.New("bd show: no agent bead"), "gt-record-work")
	state, err := poolPolecatSeatStateWith(town, "gastown", "ember", reads)
	if err != nil || !state.HookHeld || state.HookedBead != "gt-record-work" {
		t.Fatalf("state = %+v, err = %v, want the record's slung bead", state, err)
	}
}

// TestPoolSeatRecordSilent: a silent record judges the agent bead, and a failed
// bead read with no record is still the bead's error.
func TestPoolSeatRecordSilent(t *testing.T) {
	t.Parallel()
	t.Run("the agent bead answers", func(t *testing.T) {
		fields := &beads.AgentFields{AgentState: "working", HookBead: "gt-bead-work", CleanupStatus: "clean"}
		reads := seatReadOverTown(fields, nil, "gt-bead-work")
		state, err := poolPolecatSeatStateWith(t.TempDir(), "gastown", "ember", reads)
		if err != nil || !state.HookHeld || state.HookedBead != "gt-bead-work" {
			t.Fatalf("state = %+v, err = %v, want the agent bead's hook", state, err)
		}
	})
	t.Run("the bead read failed", func(t *testing.T) {
		reads := seatReadOverTown(nil, errors.New("bd show: boom"), "")
		if _, err := poolPolecatSeatStateWith(t.TempDir(), "gastown", "ember", reads); err == nil || !strings.Contains(err.Error(), "bd show: boom") {
			t.Fatalf("error = %v, want the bead read's error", err)
		}
	})
}

// TestPoolSeatRecordUnreadable: an unreadable record returns an error naming the
// seat and no measured disposition, so the seat is never read free or finished.
func TestPoolSeatRecordUnreadable(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	path := intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "ember"}.Path(town)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"turn_state": "done"`), 0o644); err != nil {
		t.Fatal(err)
	}
	reads := seatReadOverTown(&beads.AgentFields{AgentState: "idle", CleanupStatus: "clean"}, nil, "")
	state, err := poolPolecatSeatStateWith(town, "gastown", "ember", reads)
	if err == nil || !strings.Contains(err.Error(), "gastown/polecats/ember") {
		t.Fatalf("error = %v, want it naming gastown/polecats/ember", err)
	}
	if state.DeadRead {
		t.Errorf("state = %+v, want no measured disposition on the record's error", state)
	}
}
