package daemon

import (
	"errors"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/intent"
)

// staleHookDescription is the agent bead's description as the store holds it,
// so a test can tell whether the reap wrote to the agent bead.
func staleHookDescription(t *testing.T, s *staleHook) string {
	t.Helper()
	issue, err := s.agentDB.Show(s.agentBead)
	if err != nil {
		t.Fatal(err)
	}
	return issue.Description
}

// The stale-hook step frees the seat on its intent record and writes no agent
// bead: the claim on the hooked bead is cleared at the injected clock, and the
// agent bead's description is the same after the reap.
func TestStaleHookNoBead(t *testing.T) {
	t.Parallel()
	s := staleHookClaimed(t, staleHookWork, staleHookWork)
	before := staleHookDescription(t, s)
	if !s.reap() {
		t.Fatal("reapStaleSandboxHook = false, want the claim released")
	}
	rec := staleHookClaim(t, s)
	if rec.SlungBead != "" || !rec.SlungAt.IsZero() {
		t.Errorf("record = %+v, want the claim released", rec)
	}
	if !rec.UpdatedAt.Equal(staleHookClaimAt) {
		t.Errorf("record updated at %v, want the injected clock %v", rec.UpdatedAt, staleHookClaimAt)
	}
	if after := staleHookDescription(t, s); after != before {
		t.Errorf("agent bead description changed by the reap:\nbefore: %q\nafter:  %q", before, after)
	}
}

// A failed claim clear is a failed release: the reap answers false, logs the
// failure, and neither releases the claim nor writes the agent bead.
func TestStaleHookNoBeadError(t *testing.T) {
	t.Parallel()
	s := staleHookClaimed(t, staleHookWork, staleHookWork)
	var logged strings.Builder
	s.host.d.logger = log.New(&logged, "", 0)
	clearErr := errors.New("intent lock held")
	s.host.clearClaim = func(string, intent.Seat, string, string, time.Time) (bool, error) {
		return false, clearErr
	}
	before := staleHookDescription(t, s)
	if s.reap() {
		t.Fatal("reapStaleSandboxHook = true, want the failed clear reported as a failed release")
	}
	if want := "not reaped: clearing the intent claim on " + staleHookWork + ": " + clearErr.Error(); !strings.Contains(logged.String(), want) {
		t.Errorf("log = %q, want it to contain %q", logged.String(), want)
	}
	if got := staleHookClaim(t, s).SlungBead; got != staleHookWork {
		t.Errorf("claim = %q, want it left as it is", got)
	}
	if after := staleHookDescription(t, s); after != before {
		t.Errorf("agent bead description changed by a failed reap:\nbefore: %q\nafter:  %q", before, after)
	}
}
