package cmd

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/rig"
)

const recordListIssues = `[{"id":"gt-work-nux","status":"hooked","assignee":"gastown/polecats/nux"},{"id":"gt-work-ember","status":"hooked","assignee":"gastown/polecats/ember"}]`

// recordListBD lists no rig work, so a work bead is reachable only via a hook.
func recordListBD(_ context.Context, _ string, args []string) ([]byte, []byte, error) {
	if len(args) > 0 && args[0] == "--allow-stale" {
		args = args[1:]
	}
	switch {
	case len(args) > 1 && args[0] == "show":
		return []byte(recordListIssues), nil, nil
	case len(args) > 0 && args[0] == "mol":
		return []byte(`{"wisps":[]}`), nil, nil
	}
	return []byte("[]"), nil, nil
}

func recordListRows(t *testing.T, rigPath string, sessions []string, seatRead seatFieldsReader) map[string]PolecatListItem {
	t.Helper()
	bd := beads.New(rigPath, beads.WithDirRunner(recordListBD))
	set := newPolecatSessionSetFromNames(polecatTestRegistry(), nil, sessions)
	seats := buildRigSeatsReading(&bytes.Buffer{}, bd, &rig.Rig{Name: "gastown", Path: rigPath}, set, time.Minute, time.Now(), "", seatRead)
	rows := make(map[string]PolecatListItem)
	for _, row := range resolvePolecatSeats(seats) {
		rows[row.Name] = row
	}
	return rows
}

// TestPolecatListRecordState: a seat recorded only in its intent record lists it.
func TestPolecatListRecordState(t *testing.T) {
	t.Parallel()
	rigPath := routeRigTown(t, "")
	seatBuildWorktree(t, rigPath)
	rows := recordListRows(t, rigPath, []string{"gt-nux"}, func(_, _, _ string, _ *beads.AgentFields) (*beads.AgentFields, error) {
		return &beads.AgentFields{AgentState: string(beads.AgentStateWorking), HookBead: "gt-work-nux"}, nil
	})
	if row := rows["nux"]; row.State != polecat.StateWorking || row.Issue != "gt-work-nux" {
		t.Errorf("nux row = state %q issue %q, want working with gt-work-nux", row.State, row.Issue)
	}
}

// TestPolecatListRecordUnreadable: an unreadable record lists as blocked, not
// free, and leaves the other seats' answers alone.
func TestPolecatListRecordUnreadable(t *testing.T) {
	t.Parallel()
	rigPath := routeRigTown(t, "")
	for _, name := range []string{"nux", "ember"} {
		if err := os.MkdirAll(filepath.Join(rigPath, "polecats", name), 0o755); err != nil {
			t.Fatalf("lay out %s: %v", name, err)
		}
	}
	rows := recordListRows(t, rigPath, []string{"gt-ember"}, func(_, _, name string, _ *beads.AgentFields) (*beads.AgentFields, error) {
		if name == "nux" {
			return nil, errors.New("reading its intent record: unreadable")
		}
		return &beads.AgentFields{AgentState: string(beads.AgentStateWorking), HookBead: "gt-work-ember"}, nil
	})
	if row, ok := rows["nux"]; !ok || row.Verdict != polecat.WorkstateVerdictNeedsRecovery || row.Reusable {
		t.Errorf("nux row = %+v, want it present, NEEDS_RECOVERY and not reusable", row)
	}
	if row, ok := rows["ember"]; !ok || row.State != polecat.StateWorking || row.Issue != "gt-work-ember" {
		t.Errorf("ember row = %+v, want working with gt-work-ember", row)
	}
}
