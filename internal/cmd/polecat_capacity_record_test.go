package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

// capacityRecordStores lays out one polecat, with the rig's store answered by log.
func capacityRecordStores(t *testing.T, log *seatCallLog) (string, slingStores) {
	t.Helper()
	townRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(townRoot, "gastown", "polecats", "ember"), 0o755); err != nil {
		t.Fatalf("mkdir polecat dir: %v", err)
	}
	return townRoot, slingStores{opts: []beads.Option{beads.WithDirRunner(log.run)}}
}

// TestPolecatCapacityRecordOccupied: the agent bead listing is empty, but the
// seat's intent record says it is working and carries a work bead, so the seat
// is occupied and its hook is the one the pass looks up.
func TestPolecatCapacityRecordOccupied(t *testing.T) {
	log := &seatCallLog{}
	townRoot, stores := capacityRecordStores(t, log)
	seatFields := func(_, _, _ string, beadFields *beads.AgentFields) (*beads.AgentFields, error) {
		if beadFields != nil {
			t.Fatalf("agent bead fields = %+v, want none", beadFields)
		}
		return &beads.AgentFields{AgentState: string(beads.AgentStateWorking), HookBead: "gt-ember-work"}, nil
	}
	snapshot := polecatCapacitySnapshot{}
	if err := applyRigOccupancyToCapacitySnapshot(stores, &snapshot, townRoot, "gastown", polecatSessionSet{}, seatFields); err != nil {
		t.Fatalf("applyRigOccupancyToCapacitySnapshot() error = %v, want nil", err)
	}
	if snapshot.occupied() != 1 {
		t.Fatalf("occupied = %d, want 1 for the working seat the record names", snapshot.occupied())
	}
	if !slices.ContainsFunc(log.recorded(), func(call []string) bool { return slices.Contains(call, "gt-ember-work") }) {
		t.Fatalf("capacity read did not look up the record's work bead; calls: %v", log.recorded())
	}
}

// TestPolecatCapacityRecordUnreadable: an unreadable record is returned, naming the seat.
func TestPolecatCapacityRecordUnreadable(t *testing.T) {
	log := &seatCallLog{}
	townRoot, stores := capacityRecordStores(t, log)
	readErr := errors.New("intent record unreadable")
	seatFields := func(_, _, _ string, _ *beads.AgentFields) (*beads.AgentFields, error) {
		return nil, readErr
	}
	err := applyRigOccupancyToCapacitySnapshot(stores, &polecatCapacitySnapshot{}, townRoot, "gastown", polecatSessionSet{}, seatFields)
	if !errors.Is(err, readErr) || !strings.Contains(err.Error(), "gastown/polecats/ember") {
		t.Fatalf("error = %v, want the seat read's error naming gastown/polecats/ember", err)
	}
}
