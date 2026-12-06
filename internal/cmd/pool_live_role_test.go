package cmd

import (
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/tmux"
)

// listedRoleReadLister is a roleReadLister that also lists names.
type listedRoleReadLister struct {
	roleReadLister
	names []string
}

func (f listedRoleReadLister) ListSessions() ([]string, error) { return f.names, nil }

// A sandboxed seat whose GT_ROLE read fails is counted live from its record (gt-cv3tf8).
func TestPoolLiveRoleFromRecord(t *testing.T) {
	t.Parallel()

	gatewayErr := errors.New("Unknown gateway k8s")
	goneErr := fmt.Errorf("show-environment: %w", tmux.ErrSessionNotFound)
	held := poolSeatState{
		Disposition: polecat.WorkstateDisposition{
			Verdict: polecat.WorkstateVerdictNeedsRecovery, NeedsRecovery: true, CountsTowardCapacity: true,
		},
		HookHeld: true,
	}

	for _, tc := range []struct {
		name    string
		roleErr error
		record  bool // the seat's sandbox record is in the town
		want    int  // seats counted live
	}{
		{"a failed role read answered from the record counts the seat live", gatewayErr, true, 1},
		{"a session reported not found stays out", goneErr, true, 0},
		{"a failed role read with no record stays out", gatewayErr, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			writeTestRigsConfig(t, town, "gastown")
			writeTownPolecatDir(t, town, "gastown", "ember")
			if tc.record {
				writeSandboxSeat(t, town, "gt-ember", "gastown", "ember", "deepseek-flash", nil)
			}
			lister := listedRoleReadLister{roleReadLister: roleReadLister{err: tc.roleErr}, names: []string{"gt-ember"}}
			disposition := func(string, string) (poolSeatState, error) { return held, nil }

			got, err := poolOccupiedSessions(lister, town, disposition, nil, seatPool("deepseek-flash", 3), time.Now, sandboxSeatDeathsFor(town))
			if err != nil {
				t.Fatalf("poolOccupiedSessions: %v", err)
			}
			if len(got) != tc.want {
				t.Errorf("poolOccupiedSessions counted %d live seats, want %d (%+v)", len(got), tc.want, got)
			}

			router := &poolRouter{townRoot: town, sessions: func() sessionLister { return lister }}
			routed, err := listPolecatSessionsTo(router.lister(), poolSeatAgentFor(town), nil, time.Now(), io.Discard)
			if err != nil {
				t.Fatalf("router lister: %v", err)
			}
			if len(routed) != tc.want {
				t.Errorf("router lister counted %d live seats, want %d (%+v)", len(routed), tc.want, routed)
			}
		})
	}
}
