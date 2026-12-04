package daemon

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/patrolscan"
	"github.com/steveyegge/gastown/internal/seatfacts"
)

func TestClearReleasedClaim(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name                string
		opts                staleHookOpts
		spawning, wantClear bool
		wantClaim           string
	}{
		{"handed_back", staleHookOpts{agent: "deepseek-flash-sandbox", hook: staleHookWork, workStatus: "open"}, false, true, ""},
		{"reassigned", staleHookOpts{agent: "deepseek-flash-sandbox", hook: staleHookWork, workStatus: "open", workAssignee: "gastown/polecats/other"}, false, true, ""},
		{"still_assigned", staleHookOpts{agent: "deepseek-flash-sandbox", hook: staleHookWork, workStatus: "in_progress", workAssignee: "gastown/polecats/capable"}, false, false, staleHookWork},
		{"spawn_grace", staleHookOpts{agent: "deepseek-flash-sandbox", hook: staleHookWork, workStatus: "open"}, true, false, staleHookWork},
		{"no_hook", staleHookOpts{agent: "deepseek-flash-sandbox"}, false, false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			now := beadsfake.Epoch.Add(time.Hour)
			s := newClearStaleHook(t, tt.opts, now)
			if tt.spawning {
				s.host.seatFacts = func(string, intent.Seat) (seatfacts.Facts, error) {
					return seatfacts.Facts{TurnState: patrolscan.SpawningAgentState, WorkBead: tt.opts.hook, UpdatedAt: now}, nil
				}
			}
			released, err := s.host.ClearReleasedClaim(staleHookRig, staleHookPolecat)
			if claim := staleHookClaim(t, s).SlungBead; err != nil || released != tt.wantClear || claim != tt.wantClaim {
				t.Fatalf("released = %v, claim = %q, err = %v, want %v, %q", released, claim, err, tt.wantClear, tt.wantClaim)
			}
		})
	}
}

// TestClearReleasedClaimFailsLoud names the step whose failure stops the clear.
func TestClearReleasedClaimFailsLoud(t *testing.T) {
	t.Parallel()
	boom := errors.New("dolt: connection refused")
	opts := staleHookOpts{agent: "deepseek-flash-sandbox", hook: staleHookWork, workStatus: "open"}
	tests := []struct {
		name string
		set  func(*testing.T, *staleHook)
		want string
	}{
		{"record_read", func(_ *testing.T, s *staleHook) {
			s.host.seatFacts = func(string, intent.Seat) (seatfacts.Facts, error) { return seatfacts.Facts{}, boom }
		}, "reading the agent record"},
		{"bead_read", func(t *testing.T, s *staleHook) {
			bd := newWorkBD(t)
			bd.showErr = boom
			s.host.d.openWorkBeads = bd.open
		}, "reading the work bead"},
		{"claim_clear", func(_ *testing.T, s *staleHook) {
			s.host.clearClaim = func(string, intent.Seat, string, string, time.Time) (bool, error) { return false, boom }
		}, "clearing the intent claim"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := newClearStaleHook(t, opts, beadsfake.Epoch.Add(time.Hour))
			tt.set(t, s)
			if released, err := s.host.ClearReleasedClaim(staleHookRig, staleHookPolecat); err == nil || released || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("released = %v, err = %v, want %q named", released, err, tt.want)
			}
		})
	}
}
