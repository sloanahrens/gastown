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
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/rig"
)

// presenceRow runs the rig seat build for the orphan session gt-agate (no
// worktree) with agent as the agent-bead listing, and returns agate's row.
func presenceRow(t *testing.T, rigPath string, agent []byte) PolecatListItem {
	t.Helper()
	bd := beads.New(rigPath, beads.WithDirRunner(func(ctx context.Context, dir string, args []string) ([]byte, []byte, error) {
		if slices.Contains(args, "--label=gt:agent") {
			return agent, nil, nil
		}
		return recordListBD(ctx, dir, args)
	}))
	set := newPolecatSessionSetFromNames(polecatTestRegistry(), nil, []string{"gt-agate"})
	seats := buildRigSeatsReading(&bytes.Buffer{}, bd, &rig.Rig{Name: "gastown", Path: rigPath}, set, time.Minute, time.Now(), "", nil)
	for _, row := range resolvePolecatSeats(seats) {
		if row.Name == "agate" {
			return row
		}
	}
	t.Fatal("the seat build returned no row for the orphan session gt-agate")
	return PolecatListItem{}
}

// TestPolecatListPresenceZombie: a session whose seat has an intent record is a
// zombie, though no agent bead is listed for it.
func TestPolecatListPresenceZombie(t *testing.T) {
	t.Parallel()
	rigPath := routeRigTown(t, "")
	seat := intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "agate"}
	if _, err := intent.Update(filepath.Dir(rigPath), seat, func(*intent.Record) error { return nil }); err != nil {
		t.Fatalf("write the intent record: %v", err)
	}
	if row := presenceRow(t, rigPath, []byte("[]")); row.State != polecat.StateZombie || row.Foreign {
		t.Errorf("agate row = %+v, want a zombie that is not foreign", row)
	}
}

// TestPolecatListPresenceForeign: a session with no intent record is foreign,
// even when an agent bead for its name is listed.
func TestPolecatListPresenceForeign(t *testing.T) {
	t.Parallel()
	rigPath := routeRigTown(t, "")
	agent, err := json.Marshal([]*beads.Issue{{
		ID:          polecatBeadIDForRig(&rig.Rig{Name: "gastown", Path: rigPath}, "gastown", "agate"),
		Status:      string(beads.StatusOpen),
		Labels:      []string{"gt:agent"},
		Description: beads.FormatAgentDescription("Polecat agate", &beads.AgentFields{RoleType: "polecat", Rig: "gastown"}),
	}})
	if err != nil {
		t.Fatalf("marshal the agent bead: %v", err)
	}
	for _, listed := range [][]byte{[]byte("[]"), agent} {
		if row := presenceRow(t, rigPath, listed); row.State != polecat.StateForeign || row.Zombie {
			t.Errorf("agate row = %+v, want foreign with no intent record", row)
		}
	}
}

// TestPolecatListPresenceError: an unreadable intent record is an unconfirmed
// zombie with BeadLookupFailed set, never foreign.
func TestPolecatListPresenceError(t *testing.T) {
	t.Parallel()
	rigPath := routeRigTown(t, "")
	seat := intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: "agate"}
	path := seat.Path(filepath.Dir(rigPath))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("lay out the agents directory: %v", err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatalf("write a malformed intent record: %v", err)
	}
	if row := presenceRow(t, rigPath, []byte("[]")); row.State != polecat.StateZombie || row.Foreign || !row.BeadLookupFailed {
		t.Errorf("agate row = %+v, want an unconfirmed zombie with BeadLookupFailed, never foreign", row)
	}
}
