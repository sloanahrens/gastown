package daemon

import (
	"log"
	"os"
	"path/filepath"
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

// A dead sandbox seat whose work was handed back gives its claim back too.
func TestStaleHookClaimCleared(t *testing.T) {
	t.Parallel()
	s := staleHookClaimed(t, staleHookWork, staleHookWork)
	if !s.reap() {
		t.Fatal("reapStaleSandboxHook = false, want the hook cleared")
	}
	rec := staleHookClaim(t, s)
	if rec.SlungBead != "" || !rec.SlungAt.IsZero() {
		t.Errorf("record = %+v, want the claim cleared", rec)
	}
	if !rec.UpdatedAt.Equal(staleHookClaimAt) {
		t.Errorf("record updated at %v, want the injected clock %v", rec.UpdatedAt, staleHookClaimAt)
	}
	if got := s.hook(); got != "" {
		t.Errorf("agent bead hook = %q, want cleared", got)
	}
}

// A claim on another bead is not this reap's to give back: it stays.
func TestStaleHookClaimOther(t *testing.T) {
	t.Parallel()
	s := staleHookClaimed(t, staleHookWork, "gt-other")
	if !s.reap() {
		t.Fatal("reapStaleSandboxHook = false, want the hook cleared")
	}
	if got := staleHookClaim(t, s).SlungBead; got != "gt-other" {
		t.Errorf("claim = %q, want the other bead's claim untouched", got)
	}
	if got := s.hook(); got != "" {
		t.Errorf("agent bead hook = %q, want cleared", got)
	}
}

// A clear that fails is reported as a failed reset is: the reap answers false
// and does not reset the agent bead.
func TestStaleHookClaimError(t *testing.T) {
	t.Parallel()
	s := staleHookClaimed(t, staleHookWork, staleHookWork)
	var logged strings.Builder
	s.host.d.logger = log.New(&logged, "", 0)
	// The record stays readable; only its lock cannot be made, so the clear fails.
	locks := filepath.Join(s.town, ".runtime", "locks")
	if err := os.RemoveAll(locks); err != nil {
		t.Fatalf("removing the lock dir: %v", err)
	}
	if err := os.WriteFile(locks, nil, 0o644); err != nil {
		t.Fatalf("blocking the lock dir: %v", err)
	}
	if s.reap() {
		t.Fatal("reapStaleSandboxHook = true, want the failed clear reported")
	}
	if want := "not reaped: clearing the seat's claim on " + staleHookWork; !strings.Contains(logged.String(), want) {
		t.Errorf("log = %q, want the failed clear reported as %q", logged.String(), want)
	}
	if got := s.hook(); got != staleHookWork {
		t.Errorf("agent bead hook = %q, want %q untouched", got, staleHookWork)
	}
	if got := staleHookClaim(t, s).SlungBead; got != staleHookWork {
		t.Errorf("claim = %q, want %q kept after the failed clear", got, staleHookWork)
	}
}

// A clear before a reset that does not apply leaves the claim cleared and the
// reap false: the claim was on a bead the seat no longer holds.
func TestStaleHookClaimResetNotApplied(t *testing.T) {
	t.Parallel()
	s := staleHookClaimed(t, "gt-newer", staleHookWork)
	if s.reap() {
		t.Fatal("reapStaleSandboxHook = true, want the reset not applied")
	}
	if got := staleHookClaim(t, s).SlungBead; got != "" {
		t.Errorf("claim = %q, want it cleared before the reset was refused", got)
	}
	if got := s.hook(); got != "gt-newer" {
		t.Errorf("agent bead hook = %q, want %q untouched", got, "gt-newer")
	}
}
