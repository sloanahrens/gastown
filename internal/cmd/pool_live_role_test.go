package cmd

import (
	"errors"
	"fmt"
	"io"
	"sync/atomic"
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

// poolSeatTally splits a listing into the seats it counts live and the seats it
// lists only as dead-hooked. A dead-hooked seat holds its cap slot but is not
// live, so the length of the whole listing is not the live count.
func poolSeatTally(sessions []poolSession) (live, deadHooked int) {
	for _, s := range sessions {
		if s.deadHooked {
			deadHooked++
		} else {
			live++
		}
	}
	return live, deadHooked
}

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
		name     string
		roleErr  error
		record   bool // the seat's sandbox record is in the town
		wantLive int  // seats counted live by every reader
		wantDead int  // seats poolOccupiedSessions lists only as dead-hooked
	}{
		{"a failed role read answered from the record counts the seat live", gatewayErr, true, 1, 0},
		{"a session reported not found is listed dead-hooked, not live", goneErr, true, 0, 1},
		{"a failed role read with no record is listed dead-hooked, not live", gatewayErr, false, 0, 1},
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
			if live, dead := poolSeatTally(got); live != tc.wantLive || dead != tc.wantDead {
				t.Errorf("poolOccupiedSessions counted %d live and %d dead-hooked seats, want %d and %d (%+v)", live, dead, tc.wantLive, tc.wantDead, got)
			}

			router := &poolRouter{townRoot: town, sessions: func() sessionLister { return lister }}
			routed, err := listPolecatSessionsTo(router.lister(), poolSeatAgentFor(town), nil, time.Now(), io.Discard)
			if err != nil {
				t.Fatalf("router lister: %v", err)
			}
			if live, _ := poolSeatTally(routed); live != tc.wantLive {
				t.Errorf("router lister counted %d live seats, want %d (%+v)", live, tc.wantLive, routed)
			}

			// The sling-side recount reads the live sessions through the same
			// wrapped lister (spec.go, specRecountSeatFor). Its total counts the
			// seats it lists, so a seat the wrap leaves out counts 0 there.
			var snap atomic.Pointer[poolSeatSnapshot]
			recount := specRecountSeatFor(town, seatPool("deepseek-flash", 3), func() sessionLister { return lister }, &snap, time.Now)
			counted, err := recount("deepseek-flash")
			if err != nil {
				t.Fatalf("recount: %v", err)
			}
			if counted.Total != tc.wantLive {
				t.Errorf("recount counted %d seats, want %d (%+v)", counted.Total, tc.wantLive, counted)
			}
		})
	}
}
