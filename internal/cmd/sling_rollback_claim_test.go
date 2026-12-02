package cmd

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/seatfacts"
)

var claimAt = time.Date(2026, 11, 30, 9, 30, 0, 0, time.UTC)

// claimRollback rolls back a failed sling of gt-own on Toast whose record carries claim.
func claimRollback(t *testing.T, claim string, facts seatfacts.Facts, clear func(string, intent.Seat, string, string, time.Time) (bool, error)) (*rollbackFixture, string) {
	t.Helper()
	f := newRollbackFixture(t, nil, &fakeWorkReleaser{beads: map[string][2]string{"gt-own": {"hooked", "gastown/polecats/Toast"}}})
	if err := intent.RecordClaim(f.r.townRoot, polecatIntentSeat("gastown", "Toast"), "agent", claim, "gt sling", claimAt); err != nil {
		t.Fatal(err)
	}
	f.r.readSeatFacts = func(string, intent.Seat) (seatfacts.Facts, error) { return facts, nil }
	f.r.now = func() time.Time { return claimAt }
	f.r.clearClaim = clear
	var out strings.Builder
	f.r.log = func(format string, args ...any) { fmt.Fprintf(&out, format, args...) }
	f.r.cleanupSpawned(&SpawnedPolecatInfo{RigName: "gastown", PolecatName: "Toast", HookBead: "gt-own"}, "gastown", "gt-own", "")
	return f, out.String()
}

// TestSlingRollbackClaimCleared: a failed sling leaves the seat unclaimed, at the injected clock.
func TestSlingRollbackClaimCleared(t *testing.T) {
	t.Parallel()
	f, out := claimRollback(t, "gt-own", seatfacts.Facts{SlungBead: "gt-own"}, nil)
	if rec, err := intent.Read(f.r.townRoot, polecatIntentSeat("gastown", "Toast")); err != nil || rec.SlungBead != "" || !rec.UpdatedAt.Equal(claimAt) || out != "" {
		t.Fatalf("record=%+v err=%v out=%q, want the claim cleared at %s", rec, err, out, claimAt)
	}
}

// TestSlingRollbackClaimOther: a claim for another bead stays; only this sling's bead is cleared.
func TestSlingRollbackClaimOther(t *testing.T) {
	t.Parallel()
	f, out := claimRollback(t, "gt-other", seatfacts.Facts{SlungBead: "gt-other"}, nil)
	if rec, err := intent.Read(f.r.townRoot, polecatIntentSeat("gastown", "Toast")); err != nil || rec.SlungBead != "gt-other" || !rec.SlungAt.Equal(claimAt) || strings.Contains(out, "Could not give back") {
		t.Fatalf("record=%+v err=%v out=%q, want the other bead's claim kept", rec, err, out)
	}
}

// TestSlingRollbackClaimError: a failed clear is reported with the bead and the failure.
func TestSlingRollbackClaimError(t *testing.T) {
	t.Parallel()
	_, out := claimRollback(t, "gt-own", seatfacts.Facts{SlungBead: "gt-own"},
		func(string, intent.Seat, string, string, time.Time) (bool, error) {
			return false, fmt.Errorf("record is locked")
		})
	if !strings.Contains(out, "gt-own") || !strings.Contains(out, "record is locked") {
		t.Fatalf("no warning names the bead and the failed clear: %q", out)
	}
}
