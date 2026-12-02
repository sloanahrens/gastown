package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
)

// capacityRecordStores lays out one polecat under a new town root and returns
// the town root together with the rig's stores. Each store records every bd
// call it makes in log and answers it with an empty result, so the caller gets
// a town holding gastown/polecats/ember whose rig lists no agent bead and no
// active work.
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
// is occupied and its hook is the one the pass looks up. The reader is nil, as
// the production caller passes it, so the record itself answers.
func TestPolecatCapacityRecordOccupied(t *testing.T) {
	t.Parallel()
	log := &seatCallLog{}
	townRoot, stores := capacityRecordStores(t, log)
	if _, err := intent.Update(townRoot, intent.Seat{Rig: "gastown", Role: "polecat", Name: "ember"}, func(r *intent.Record) error {
		r.TurnState, r.WorkBead = "working", "gt-ember-work"
		return nil
	}); err != nil {
		t.Fatalf("writing the intent record: %v", err)
	}
	snapshot := polecatCapacitySnapshot{}
	if err := snapshot.addRigOccupancy(stores, townRoot, "gastown", polecatSessionSet{}); err != nil {
		t.Fatalf("addRigOccupancy() error = %v, want nil", err)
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
	t.Parallel()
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
