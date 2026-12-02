package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beadsql"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/rig"
)

var listClockNow = time.Date(2026, 12, 2, 14, 10, 0, 0, time.UTC)

const listClockGrace = 5 * time.Minute

// listClockSeatRead answers nux's agent fields as a spawning seat holding a
// hooked claim: the state the grace decides.
func listClockSeatRead(_, _, _ string, _ *beads.AgentFields) (*beads.AgentFields, error) {
	return &beads.AgentFields{
		AgentState:    string(beads.AgentStateSpawning),
		HookBead:      "gt-work-nux",
		CleanupStatus: string(polecat.CleanupClean),
	}, nil
}

// listClockAgentBeads renders nux's agent bead with a last write 30s before the
// injected clock, in both shapes the seat build reads it: the `bd list` JSON and
// the preload's `bd sql` rows, whose labels arrive as one CSV column.
func listClockAgentBeads(t *testing.T, rigPath string) (list, preload []byte) {
	t.Helper()
	id := polecatBeadIDForRig(&rig.Rig{Name: "gastown", Path: rigPath}, "gastown", "nux")
	updated := listClockNow.Add(-30 * time.Second).Format(time.RFC3339)
	desc := beads.FormatAgentDescription("Polecat nux", &beads.AgentFields{RoleType: "polecat", Rig: "gastown"})
	var err error
	if list, err = json.Marshal([]*beads.Issue{{
		ID: id, Status: string(beads.StatusOpen), Labels: []string{"gt:agent"},
		UpdatedAt: updated, Description: desc,
	}}); err != nil {
		t.Fatalf("marshal the agent bead: %v", err)
	}
	if preload, err = json.Marshal([]map[string]string{{
		"id": id, "src": beadsql.IssueSrc, "status": string(beads.StatusOpen),
		"labels_csv": "gt:agent", "updated_at": updated, "description": desc,
	}}); err != nil {
		t.Fatalf("marshal the preload row: %v", err)
	}
	return list, preload
}

// listClockRow runs the seat build with an empty session set and returns nux's
// row. list and preload are the agent-bead listing in the two shapes the build
// reads; seatRead answers nux's fields.
func listClockRow(t *testing.T, rigPath string, list, preload []byte, seatRead seatFieldsReader) PolecatListItem {
	t.Helper()
	preloadArgs := preloadSeatArgs(t)
	bd := beads.New(rigPath, beads.WithDirRunner(func(ctx context.Context, dir string, args []string) ([]byte, []byte, error) {
		if sameBDCall(args, preloadArgs) {
			return preload, nil, nil
		}
		if slices.Contains(args, "--label=gt:agent") {
			return list, nil, nil
		}
		return recordListBD(ctx, dir, args)
	}))
	set := newPolecatSessionSetFromNames(polecatTestRegistry(), nil, nil)
	seats := buildRigSeatsReading(&bytes.Buffer{}, bd, &rig.Rig{Name: "gastown", Path: rigPath}, set, listClockGrace, listClockNow, "", seatRead)
	for _, row := range resolvePolecatSeats(seats) {
		if row.Name == "nux" {
			return row
		}
	}
	t.Fatal("the seat build returned no row for nux")
	return PolecatListItem{}
}

// TestPolecatListClockSlung: the record's sling time dates the grace, so a
// dispatch inside the window reads spawning with no agent bead. Without the
// record clock the empty bead listing dates it zero and the seat reads stalled.
func TestPolecatListClockSlung(t *testing.T) {
	t.Parallel()
	rigPath := routeRigTown(t, "")
	seatBuildWorktree(t, rigPath)
	if _, err := intent.Update(filepath.Dir(rigPath), polecatIntentSeat("gastown", "nux"), func(r *intent.Record) error {
		r.SlungAt = listClockNow.Add(-30 * time.Second)
		return nil
	}); err != nil {
		t.Fatalf("write the intent record: %v", err)
	}
	if row := listClockRow(t, rigPath, []byte("[]"), []byte("[]"), listClockSeatRead); row.State != polecat.StateSpawning {
		t.Errorf("nux state = %q, want spawning from the record's sling time", row.State)
	}
}

// TestPolecatListClockUpdated: a record with no sling dates the grace by its
// last write, so a silent-from-sling dispatch still reads spawning.
func TestPolecatListClockUpdated(t *testing.T) {
	t.Parallel()
	rigPath := routeRigTown(t, "")
	seatBuildWorktree(t, rigPath)
	if _, err := intent.Update(filepath.Dir(rigPath), polecatIntentSeat("gastown", "nux"), func(r *intent.Record) error {
		r.UpdatedAt = listClockNow.Add(-30 * time.Second)
		return nil
	}); err != nil {
		t.Fatalf("write the intent record: %v", err)
	}
	if row := listClockRow(t, rigPath, []byte("[]"), []byte("[]"), listClockSeatRead); row.State != polecat.StateSpawning {
		t.Errorf("nux state = %q, want spawning from the record's last write", row.State)
	}
}

// TestPolecatListClockFallback: a record silent on both times keeps the agent
// bead's last write as the clock, so the grace survives a record with nothing
// to date it.
func TestPolecatListClockFallback(t *testing.T) {
	t.Parallel()
	rigPath := routeRigTown(t, "")
	seatBuildWorktree(t, rigPath)
	if _, err := intent.Update(filepath.Dir(rigPath), polecatIntentSeat("gastown", "nux"), func(*intent.Record) error {
		return nil
	}); err != nil {
		t.Fatalf("write a silent intent record: %v", err)
	}
	list, preload := listClockAgentBeads(t, rigPath)
	row := listClockRow(t, rigPath, list, preload, listClockSeatRead)
	if row.State != polecat.StateSpawning {
		t.Errorf("nux state = %q, want spawning from the agent bead's last write", row.State)
	}
}

// TestPolecatListClockAbsent: a seat with no record file and a fresh agent bead
// dates its grace from the bead, so it reads spawning rather than stalled.
func TestPolecatListClockAbsent(t *testing.T) {
	t.Parallel()
	rigPath := routeRigTown(t, "")
	seatBuildWorktree(t, rigPath)
	list, preload := listClockAgentBeads(t, rigPath)
	row := listClockRow(t, rigPath, list, preload, listClockSeatRead)
	if row.State != polecat.StateSpawning {
		t.Errorf("nux state = %q, want spawning from the agent bead with no record", row.State)
	}
}

// TestPolecatListClockError: a record that cannot be read gives no grace, so a
// seat with a fresh agent bead reads stalled rather than spawning.
func TestPolecatListClockError(t *testing.T) {
	t.Parallel()
	rigPath := routeRigTown(t, "")
	seatBuildWorktree(t, rigPath)
	path := polecatIntentSeat("gastown", "nux").Path(filepath.Dir(rigPath))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("lay out the agents directory: %v", err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatalf("write a malformed intent record: %v", err)
	}
	list, preload := listClockAgentBeads(t, rigPath)
	row := listClockRow(t, rigPath, list, preload, listClockSeatRead)
	if row.State != polecat.StateStalled {
		t.Errorf("nux state = %q, want stalled with no grace from an unreadable record", row.State)
	}
}
