package daemon

import (
	"os"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
)

// newClearStaleHook is the newStaleHook rig with the agent bead and the work
// bead in one database, as a real rig serves them, and the clock at now.
func newClearStaleHook(t *testing.T, o staleHookOpts, now time.Time) *staleHook {
	t.Helper()
	s := newStaleHook(t, o)
	if o.workStatus != "" {
		s.agentDB.Seed(beads.Issue{ID: staleHookWork, Title: "work", Status: o.workStatus, Assignee: o.workAssignee})
	}
	s.host.d.openWorkBeads = func([]string, time.Duration) workBeadReader { return s.agentDB }
	s.host.d.clock = clockwork.NewFakeClockAt(now)
	return s
}

func TestClearStaleHookClears(t *testing.T) {
	t.Parallel()
	s := newClearStaleHook(t, staleHookOpts{agent: "deepseek-flash-sandbox", hook: staleHookWork, workStatus: "closed"}, beadsfake.Epoch.Add(time.Hour))
	cleared, err := s.host.ClearStaleHook(staleHookRig, staleHookPolecat)
	if err != nil {
		t.Fatalf("ClearStaleHook: %v", err)
	}
	if hook := s.agentBeadHook(); !cleared || hook != staleHookWork {
		t.Fatalf("cleared = %v, hook = %q, want the closed work bead's claim released and the hook untouched", cleared, hook)
	}
	if len(s.gateway) != 1 || s.gateway[0] != "gw1|"+staleHookSession {
		t.Errorf("gateway asked %v, want the seat's gateway and the session's sandbox name", s.gateway)
	}
}

func TestClearStaleHookNotOffered(t *testing.T) {
	t.Parallel()
	s := newClearStaleHook(t, staleHookOpts{agent: "deepseek-flash-sandbox", hook: staleHookWork}, beadsfake.Epoch.Add(2*time.Second))
	cleared, err := s.host.ClearStaleHook(staleHookRig, staleHookPolecat)
	if err != nil {
		t.Fatalf("ClearStaleHook: %v", err)
	}
	if hook := s.agentBeadHook(); cleared || hook != staleHookWork || len(s.gateway) != 0 {
		t.Fatalf("cleared = %v, hook = %q, gateway = %v, want the hook kept", cleared, hook, s.gateway)
	}
}

func TestClearStaleHookUnreadable(t *testing.T) {
	t.Parallel()
	s := newClearStaleHook(t, staleHookOpts{agent: "deepseek-flash-sandbox", hook: staleHookWork}, beadsfake.Epoch.Add(time.Hour))
	// The intent record is the only source of the agent record: an unreadable
	// one is the error, and no agent bead is read to answer for it (gt-a58nn4).
	if err := os.WriteFile(staleHookClaimSeat.Path(s.town), []byte("{not json"), 0o644); err != nil {
		t.Fatalf("break the intent record: %v", err)
	}
	cleared, err := s.host.ClearStaleHook(staleHookRig, staleHookPolecat)
	if err == nil || cleared {
		t.Fatalf("cleared = %v, err = %v, want the unreadable record reported", cleared, err)
	}
	if got := s.agentBeadHook(); got != staleHookWork {
		t.Errorf("agent bead hook = %q, want %q untouched", got, staleHookWork)
	}
}

// TestPatrolScanReleasedClaimClearsOutboxFailure: a released claim, from either
// clear, ends the seat's noted outbox-apply failure and its failed move-aside;
// a claim still held keeps both (gt-c5m8bu, gt-uq1qav).
func TestPatrolScanReleasedClaimClearsOutboxFailure(t *testing.T) {
	t.Parallel()
	stale := func(h *patrolScanHost) (bool, error) { return h.ClearStaleHook(staleHookRig, staleHookPolecat) }
	claim := func(h *patrolScanHost) (bool, error) { return h.ClearReleasedClaim(staleHookRig, staleHookPolecat) }
	tests := []struct {
		name        string
		opts        staleHookOpts
		clear       func(*patrolScanHost) (bool, error)
		wantCleared bool
	}{
		{"stale_hook_released", staleHookOpts{agent: "deepseek-flash-sandbox", hook: staleHookWork, workStatus: "closed"}, stale, true},
		{"released_claim", staleHookOpts{agent: "deepseek-flash-sandbox", hook: staleHookWork, workStatus: "open"}, claim, true},
		{"claim_still_held", staleHookOpts{agent: "deepseek-flash-sandbox", hook: staleHookWork, workStatus: "in_progress", workAssignee: "gastown/polecats/capable"}, claim, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := newClearStaleHook(t, tt.opts, beadsfake.Epoch.Add(time.Hour))
			seat := staleHookRig + "/" + staleHookPolecat
			s.host.d.noteOutboxApplyFailed(staleHookRig, seat, staleHookWork, "apply boom")
			s.host.d.noteOutboxApplyFailed(staleHookRig, seat+"#aside", staleHookWork, "move boom")
			cleared, err := tt.clear(s.host)
			kept := map[string]bool{}
			for _, f := range s.host.d.outboxApplyFailures() {
				kept[f.Seat] = true
			}
			applyGone, asideGone := !kept[seat], !kept[seat+"#aside"]
			if err != nil || cleared != tt.wantCleared || applyGone != tt.wantCleared || asideGone != tt.wantCleared {
				t.Fatalf("cleared = %v, apply failure gone = %v, move failure gone = %v, err = %v, want %v", cleared, applyGone, asideGone, err, tt.wantCleared)
			}
		})
	}
}
