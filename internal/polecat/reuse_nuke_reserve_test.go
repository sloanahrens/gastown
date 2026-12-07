package polecat

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestReserveForNuke_RefusesReuseUntilRelease: reserved means refused by ReuseIdlePolecat until release (gt-4j4wj6).
func TestReserveForNuke_RefusesReuseUntilRelease(t *testing.T) {
	t.Parallel()
	mgr, _, _, _, _ := canonicalWithPolecats(t, true, "alpha")
	settleSeat(t, mgr, "alpha")
	release, err := mgr.ReserveForNuke("alpha", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.ReuseIdlePolecat("alpha", AddOptions{HookBead: "gt-next"}); !errors.Is(err, ErrPolecatParked) {
		t.Fatalf("reserved seat reuse err = %v; want ErrPolecatParked", err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if found, err := mgr.FindIdlePolecat(); err != nil || found == nil {
		t.Fatalf("released seat not picked for reuse: found=%v err=%v", found, err)
	}
}

// TestReserveForNuke_RefuseReasonLeavesSeatUnparked: a refuse reason errors and leaves the seat unparked (gt-4j4wj6).
func TestReserveForNuke_RefuseReasonLeavesSeatUnparked(t *testing.T) {
	t.Parallel()
	mgr, _, _, _, _ := canonicalWithPolecats(t, true, "alpha")
	_, err := mgr.ReserveForNuke("alpha", func() string { return "claimed by a sling" })
	if err == nil || !strings.Contains(err.Error(), "claimed by a sling") {
		t.Fatalf("ReserveForNuke err = %v; want a refusal holding the reason", err)
	}
	if reason, parked := ParkedReuseBlocker(mgr.townRoot, mgr.rig.Name, "alpha"); parked {
		t.Fatalf("refused reserve parked alpha: %s", reason)
	}
}

// TestReserveForNuke_ParkedSeatRefusedLeavesPark: a parked seat still asks the
// refuse function first, so a claim on it errors and the park is left
// (gt-hbcl4d).
func TestReserveForNuke_ParkedSeatRefusedLeavesPark(t *testing.T) {
	t.Parallel()
	mgr, _, _, _, _ := canonicalWithPolecats(t, true, "alpha")
	parkPolecat(t, mgr, "alpha")
	release, err := mgr.ReserveForNuke("alpha", func() string { return "claimed by a sling" })
	if err == nil || !strings.Contains(err.Error(), "claimed by a sling") {
		t.Fatalf("ReserveForNuke err = %v; want the refuse reason on a parked seat", err)
	}
	if release != nil {
		t.Fatal("ReserveForNuke returned a release with its refusal")
	}
	if reason, parked := ParkedReuseBlocker(mgr.townRoot, mgr.rig.Name, "alpha"); !parked || !strings.Contains(reason, "operator parked") {
		t.Fatalf("after refusal reason = %q, parked = %v; want the operator's park left", reason, parked)
	}
}

// TestReserveForNuke_OperatorParkSurvivesRelease: an operator's park and reason survive release (gt-4j4wj6).
func TestReserveForNuke_OperatorParkSurvivesRelease(t *testing.T) {
	t.Parallel()
	mgr, _, _, _, _ := canonicalWithPolecats(t, true, "alpha")
	parkPolecat(t, mgr, "alpha")
	release, err := mgr.ReserveForNuke("alpha", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if reason, parked := ParkedReuseBlocker(mgr.townRoot, mgr.rig.Name, "alpha"); !parked || !strings.Contains(reason, "operator parked") {
		t.Fatalf("after release reason = %q, parked = %v; want the operator's park kept", reason, parked)
	}
}

// TestReserveForNuke_FailedParkOrUnparkIsReturned: a failed lock, park or unpark is an error (gt-4j4wj6).
func TestReserveForNuke_FailedParkOrUnparkIsReturned(t *testing.T) {
	t.Parallel()
	t.Run("lock", func(t *testing.T) {
		t.Parallel()
		mgr, _, _, _, _ := canonicalWithPolecats(t, true, "alpha")
		replaceWithFile(t, filepath.Join(mgr.rig.Path, ".runtime", "locks"))
		if _, err := mgr.ReserveForNuke("alpha", nil); err == nil {
			t.Fatal("unlockable seat reserved with a nil error")
		}
	})
	t.Run("park", func(t *testing.T) {
		t.Parallel()
		mgr, _, _, _, _ := canonicalWithPolecats(t, true, "alpha")
		replaceWithFile(t, filepath.Join(mgr.townRoot, ".runtime", "locks", "intent"))
		if _, err := mgr.ReserveForNuke("alpha", nil); err == nil {
			t.Fatal("unwritable park reserved with a nil error")
		}
	})
	t.Run("unpark", func(t *testing.T) {
		t.Parallel()
		mgr, _, _, _, _ := canonicalWithPolecats(t, true, "alpha")
		release, err := mgr.ReserveForNuke("alpha", nil)
		if err != nil {
			t.Fatal(err)
		}
		replaceWithFile(t, filepath.Join(mgr.townRoot, ".runtime", "locks", "intent"))
		if err := release(); err == nil {
			t.Fatal("unwritable unpark returned a nil error")
		}
	})
}

// replaceWithFile swaps path for a plain file, so anything written beneath it fails.
func replaceWithFile(t *testing.T, path string) {
	t.Helper()
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
}
