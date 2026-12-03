package daemon

import (
	"errors"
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
	bd := newWorkBD(t)
	bd.showErr = errors.New("dolt: connection refused")
	s.host.d.openWorkBeads = bd.open
	// The fixture's intent claim would answer the agent record on its own; with
	// no intent record the read falls back to the agent bead, which is the
	// unreadable one.
	if err := os.Remove(staleHookClaimSeat.Path(s.town)); err != nil {
		t.Fatalf("remove the intent record: %v", err)
	}
	cleared, err := s.host.ClearStaleHook(staleHookRig, staleHookPolecat)
	if err == nil || cleared {
		t.Fatalf("cleared = %v, err = %v, want the unreadable record reported", cleared, err)
	}
	if got := s.agentBeadHook(); got != staleHookWork {
		t.Errorf("agent bead hook = %q, want %q untouched", got, staleHookWork)
	}
}
