package cmd

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/supervisor"
)

// startupDeathFixedClock is the fixed clock the rollback tests inject.
func startupDeathFixedClock() time.Time { return time.Date(2026, 12, 1, 19, 0, 0, 0, time.UTC) }

var startupDeathCause = errors.New("session likely died during startup")

func startupDeathSeat() intent.Seat {
	return supervisor.IntentSeat(supervisor.SeatFor("gastown", constants.RolePolecat, "capable"))
}

// startupDeathClaimed is a gastown/capable spawn whose seat holds claim on its hook bead.
func startupDeathClaimed(t *testing.T, claim string) (*SpawnedPolecatInfo, string) {
	t.Helper()
	town := t.TempDir()
	s := &SpawnedPolecatInfo{RigName: "gastown", PolecatName: "capable", SessionName: "gt-capable", HookBead: "gt-nad3h"}
	if err := intent.RecordSlungBead(town, startupDeathSeat(), claim, "gt sling", startupDeathFixedClock().Add(-time.Hour)); err != nil {
		t.Fatalf("seeding the claim: %v", err)
	}
	return s, town
}

// A session that dies at startup gives the seat's claim back at the injected clock.
func TestStartupDeathClaimCleared(t *testing.T) {
	t.Parallel()
	s, town := startupDeathClaimed(t, "gt-nad3h")
	if err := s.startupDeathRollback(nil, town, startupDeathFixedClock)(startupDeathCause); !errors.Is(err, startupDeathCause) {
		t.Fatalf("rollback = %v, want the cause", err)
	}
	rec, err := intent.Read(town, startupDeathSeat())
	if err != nil || rec.SlungBead != "" || !rec.SlungAt.IsZero() || !rec.UpdatedAt.Equal(startupDeathFixedClock()) {
		t.Errorf("record = %+v, error %v; want the claim given back at the injected clock", rec, err)
	}
}

// A clear the record refuses (it no longer holds the bead) is not an error,
// but it warns naming the seat and bead.
//
//testpolicy:allow parallel — captures the process stderr the warning goes to
func TestStartupDeathClaimRefused(t *testing.T) {
	s, town := startupDeathClaimed(t, "gt-other")
	f, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatalf("temp stderr: %v", err)
	}
	old := os.Stderr
	os.Stderr = f                      //testpolicy:allow no-global-swap — the warning goes to process stderr
	defer func() { os.Stderr = old }() //testpolicy:allow no-global-swap — restores stderr for later tests
	got := s.startupDeathRollback(nil, town, startupDeathFixedClock)(startupDeathCause)
	if err := f.Close(); err != nil {
		t.Fatalf("closing captured stderr: %v", err)
	}
	warned, readErr := os.ReadFile(f.Name())
	if got != startupDeathCause || readErr != nil {
		t.Fatalf("rollback = %v, stderr read %v; want the bare cause and a readable warning", got, readErr)
	}
	if w := string(warned); !strings.Contains(w, "gastown/polecat/capable") || !strings.Contains(w, "gt-nad3h") || !strings.Contains(w, "not given back") {
		t.Errorf("warning = %q, want it naming the seat and bead as not given back", w)
	}
}

// A blank hook bead clears no claim.
func TestStartupDeathClaimBlankHook(t *testing.T) {
	t.Parallel()
	s, town := startupDeathClaimed(t, "gt-nad3h")
	s.HookBead = "  "
	if err := s.startupDeathRollback(nil, town, startupDeathFixedClock)(startupDeathCause); err != startupDeathCause {
		t.Fatalf("rollback = %v, want the cause unchanged", err)
	}
	if rec, err := intent.Read(town, startupDeathSeat()); err != nil || rec.SlungBead != "gt-nad3h" {
		t.Fatalf("record = %+v, error %v; want the claim untouched", rec, err)
	}
}
