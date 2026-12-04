package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/session"
)

// seatSnapshotTown lays out a town of its own with one gastown seat, synth,
// whose agent bead says idle and whose hook names open work, and a rigs file
// naming gastown. The registry is the test's own: gt names gastown, so the
// fake tmux session gt-synth is the seat's session. Nothing here is shared with
// another test: the town is a fresh directory and the registry is a new value.
func seatSnapshotTown(t *testing.T) (string, slingStores, polecatCapacitySeatFields, *session.PrefixRegistry) {
	t.Helper()
	work := &beads.Issue{ID: "gt-work", Status: string(beads.StatusOpen), Assignee: "gastown/polecats/synth"}
	fields := &beads.AgentFields{AgentState: string(beads.AgentStateIdle), CleanupStatus: "clean", HookBead: work.ID}
	townRoot, stores, seatFields := capacitySeedSeat(t, fields, work)
	rigs := &config.RigsConfig{Version: config.CurrentRigsVersion, Rigs: map[string]config.RigEntry{"gastown": {}}}
	if err := config.SaveRigsConfig(filepath.Join(townRoot, "mayor", "rigs.json"), rigs); err != nil {
		t.Fatalf("SaveRigsConfig: %v", err)
	}
	reg := session.NewPrefixRegistry()
	reg.Register("gt", "gastown")
	return townRoot, stores, seatFields, reg
}

// TestPolecatSeatSnapshotCountsAWorkingSeat: at scheduler.max_polecats -1 a seat
// whose session is listed and whose hook names open work is counted working by
// the seat snapshot, while the admission snapshot returns before it scans a seat
// and reports none.
func TestPolecatSeatSnapshotCountsAWorkingSeat(t *testing.T) {
	t.Parallel()
	townRoot, stores, seatFields, reg := seatSnapshotTown(t)
	configureScheduler(t, townRoot, -1, 1)
	if err := useFakeTownTmux(t, townRoot).NewSession("gt-synth", townRoot); err != nil {
		t.Fatalf("NewSession: %v", err)
	}

	got, err := polecatSeatSnapshotForTown(stores, townRoot, reg, seatFields)
	if err != nil {
		t.Fatalf("polecatSeatSnapshotForTown: %v", err)
	}
	if got.Working != 1 {
		t.Fatalf("seat snapshot Working = %d, want 1", got.Working)
	}

	admission, err := polecatCapacitySnapshotForTownNoCleanup(stores, townRoot)
	if err != nil {
		t.Fatalf("polecatCapacitySnapshotForTownNoCleanup: %v", err)
	}
	if admission.Working != 0 {
		t.Fatalf("admission snapshot Working = %d, want 0: admission stays off at -1", admission.Working)
	}
}

// TestPolecatSeatSnapshotFailsLoud: each read the snapshot makes fails as an
// error that names the read, never as a snapshot of zero seats.
func TestPolecatSeatSnapshotFailsLoud(t *testing.T) {
	t.Parallel()
	t.Run("a missing rigs file", func(t *testing.T) {
		t.Parallel()
		townRoot, stores, seatFields, reg := seatSnapshotTown(t)
		useFakeTownTmux(t, townRoot)
		if err := os.Remove(filepath.Join(townRoot, "mayor", "rigs.json")); err != nil {
			t.Fatalf("removing the rigs file: %v", err)
		}
		_, err := polecatSeatSnapshotForTown(stores, townRoot, reg, seatFields)
		if !errors.Is(err, config.ErrNotFound) {
			t.Fatalf("error = %v, want one wrapping config.ErrNotFound", err)
		}
	})
	t.Run("a failing session listing", func(t *testing.T) {
		t.Parallel()
		townRoot, stores, seatFields, reg := seatSnapshotTown(t)
		useFakeTownTmux(t, townRoot)
		listErr := errors.New("tmux down")
		townSessionListers.Store(townRoot, func() ([]string, error) { return nil, listErr })
		_, err := polecatSeatSnapshotForTown(stores, townRoot, reg, seatFields)
		if !errors.Is(err, listErr) {
			t.Fatalf("error = %v, want one wrapping the listing error", err)
		}
	})
	t.Run("a failing seat read", func(t *testing.T) {
		t.Parallel()
		townRoot, stores, _, reg := seatSnapshotTown(t)
		useFakeTownTmux(t, townRoot)
		readErr := errors.New("intent unreadable")
		failing := func(_, _, _ string, _ *beads.AgentFields) (*beads.AgentFields, error) { return nil, readErr }
		_, err := polecatSeatSnapshotForTown(stores, townRoot, reg, failing)
		if !errors.Is(err, readErr) {
			t.Fatalf("error = %v, want one wrapping the seat read error", err)
		}
	})
}
