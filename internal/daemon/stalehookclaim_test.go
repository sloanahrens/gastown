package daemon

import (
	"errors"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
)

// staleHookClaimAt is the fixed clock the reap's clear stamps the record with.
var staleHookClaimAt = time.Date(2026, 12, 1, 19, 0, 0, 0, time.UTC)

// staleHookClaimSeat is the seat key whose intent record holds the claim.
var staleHookClaimSeat = intent.Seat{Rig: staleHookRig, Role: constants.RolePolecat, Name: staleHookPolecat}

// staleHookClaimed is the stale-sandbox reap with the agent bead hooked to
// hook, a claim on claim in the seat's intent record, and a fixed clock.
func staleHookClaimed(t *testing.T, hook, claim string) *staleHook {
	t.Helper()
	s := newStaleHook(t, staleHookOpts{
		agent: "deepseek-flash-sandbox", hook: hook, workStatus: "open",
	})
	s.host.d.clock = clockwork.NewFakeClockAt(staleHookClaimAt)
	if err := intent.RecordSlungBead(s.town, staleHookClaimSeat, claim, "gt sling", staleHookClaimAt.Add(-time.Hour)); err != nil {
		t.Fatalf("seeding the claim: %v", err)
	}
	return s
}

// staleHookClaim reads the claim the seat's intent record carries.
func staleHookClaim(t *testing.T, s *staleHook) intent.Record {
	t.Helper()
	rec, err := intent.Read(s.town, staleHookClaimSeat)
	if err != nil {
		t.Fatalf("reading the seat record: %v", err)
	}
	return rec
}

// staleHookDescription is the agent bead's whole description as the store
// holds it, so a test sees a write to any part of the bead, not only its hook.
func staleHookDescription(t *testing.T, s *staleHook) string {
	t.Helper()
	issue, err := s.agentDB.Show(s.agentBead)
	if err != nil {
		t.Fatal(err)
	}
	return issue.Description
}

// A dead sandbox seat whose work was handed back gives its claim back, and its
// agent bead's hook is left as it is.
func TestStaleHookClaimCleared(t *testing.T) {
	t.Parallel()
	s := staleHookClaimed(t, staleHookWork, staleHookWork)
	before := staleHookDescription(t, s)
	if !s.reap() {
		t.Fatal("reapStaleSandboxHook = false, want the claim released")
	}
	rec := staleHookClaim(t, s)
	if rec.SlungBead != "" || !rec.SlungAt.IsZero() {
		t.Errorf("record = %+v, want the claim cleared", rec)
	}
	if !rec.UpdatedAt.Equal(staleHookClaimAt) {
		t.Errorf("record updated at %v, want the injected clock %v", rec.UpdatedAt, staleHookClaimAt)
	}
	if got := s.agentBeadHook(); got != staleHookWork {
		t.Errorf("agent bead hook = %q, want %q untouched", got, staleHookWork)
	}
	if after := staleHookDescription(t, s); after != before {
		t.Errorf("agent bead description changed by the reap:\nbefore: %q\nafter:  %q", before, after)
	}
}

// A claim on another bead is not this reap's to give back: it stays, nothing
// is released, and the reap answers false.
func TestStaleHookClaimOther(t *testing.T) {
	t.Parallel()
	s := staleHookClaimed(t, staleHookWork, "gt-other")
	if s.reap() {
		t.Fatal("reapStaleSandboxHook = true, want nothing released")
	}
	if got := staleHookClaim(t, s).SlungBead; got != "gt-other" {
		t.Errorf("claim = %q, want the other bead's claim untouched", got)
	}
	if got := s.agentBeadHook(); got != staleHookWork {
		t.Errorf("agent bead hook = %q, want %q untouched", got, staleHookWork)
	}
}

// A clear that fails is reported as a failed reset is: the reap answers false,
// does not reset the agent bead, and leaves the claim as it is.
func TestStaleHookClaimError(t *testing.T) {
	t.Parallel()
	s := staleHookClaimed(t, staleHookWork, staleHookWork)
	before := staleHookDescription(t, s)
	var logged strings.Builder
	s.host.d.logger = log.New(&logged, "", 0)
	clearErr := errors.New("intent lock held")
	s.host.clearClaim = func(string, intent.Seat, string, string, time.Time) (bool, error) {
		return false, clearErr
	}
	if s.reap() {
		t.Fatal("reapStaleSandboxHook = true, want the failed clear reported")
	}
	if want := "not reaped: clearing the intent claim on " + staleHookWork + ": " + clearErr.Error(); !strings.Contains(logged.String(), want) {
		t.Errorf("log = %q, want the failed clear reported as %q", logged.String(), want)
	}
	if got := s.agentBeadHook(); got != staleHookWork {
		t.Errorf("agent bead hook = %q, want %q untouched", got, staleHookWork)
	}
	if got := staleHookClaim(t, s).SlungBead; got != staleHookWork {
		t.Errorf("claim = %q, want it left as it is", got)
	}
	if after := staleHookDescription(t, s); after != before {
		t.Errorf("agent bead description changed by a failed reap:\nbefore: %q\nafter:  %q", before, after)
	}
}

// A claim on the reaped bead is released even when the agent bead's hook has
// moved on to another bead: the claim is on a bead the seat no longer holds.
// The agent bead's hook is left as it is.
func TestStaleHookClaimReleasedWhenHookMovedOn(t *testing.T) {
	t.Parallel()
	s := staleHookClaimed(t, "gt-newer", staleHookWork)
	if !s.reap() {
		t.Fatal("reapStaleSandboxHook = false, want the claim released")
	}
	if got := staleHookClaim(t, s).SlungBead; got != "" {
		t.Errorf("claim = %q, want released", got)
	}
	if got := s.agentBeadHook(); got != "gt-newer" {
		t.Errorf("agent bead hook = %q, want %q untouched", got, "gt-newer")
	}
}
