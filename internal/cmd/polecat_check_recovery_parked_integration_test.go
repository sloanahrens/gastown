//go:build integration

package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/agentpause"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/rig"
)

// TestIntegrationCheckRecoveryReportsParkedAsNotReusable is the gt-b2jk0
// regression, driven through checkRecoveryForPolecatWith — the body
// checkRecoveryForPolecat hands both `gt polecat check-recovery
// <rig>/<polecat>` and `gt polecat check-recovery-batch <rig>`. The check
// answers a seat's fields from its intent record, so each case supplies the
// record read through the sandboxSeatEnv seam; the one case that must fail
// closed on a malformed record instead reads the real temp-town record.
//
// Before the fix, an operator (or script) reading check-recovery for a parked
// seat was told reusable=true / idle-preserved while the allocator refused to
// reuse that seat and `gt polecat list` showed it idle-recovery-needed. The
// workstate verdict does not model the agentpause marker, so this body has to
// overlay the same park refusal the list applies (polecat.ParkedReuseBlocker
// via WorkstateDisposition.WithParked).
//
// The park is a reuse gate only: verdict, safe_to_nuke, needs_recovery and
// counts_toward_capacity must stay exactly as DecideWorkstate computed them, so
// a clean landed parked seat is still SAFE_TO_NUKE. The worktree is a real
// repository (the verdict re-derives from live git) but the database is a
// beadsfake and the pause marker lives in the test's own temp town, so this
// file costs no Docker slot of its own.
func TestIntegrationCheckRecoveryReportsParkedAsNotReusable(t *testing.T) {
	t.Parallel()

	const (
		rigName     = "gastown"
		polecatName = "slate"
		branch      = "polecat/slate/gt-2knum"
	)

	// newFixture builds one isolated seat: an idle polecat whose intent record
	// reported a clean cleanup_status, in a fresh clean worktree on a
	// polecat/-prefixed branch. This is the exact baseline the allocator calls
	// reusable and the list calls idle-preserved. The full check answers the
	// seat's fields from its record, not its agent bead, so the record function
	// is the seat's answer; the park marker stays a real file in the temp town.
	newFixture := func(t *testing.T) (*rig.Rig, string, *recoveryDB, *polecat.Polecat, sandboxSeatEnv) {
		t.Helper()
		townRoot := t.TempDir()
		r := &rig.Rig{Name: rigName, Path: filepath.Join(townRoot, rigName)}

		repo := setupGitStateRemoteRepo(t)
		runGitCmd(t, repo, "switch", "-c", branch, "main")

		record := func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error) {
			return &beads.AgentFields{AgentState: "idle", CleanupStatus: "clean"}, nil
		}

		p := &polecat.Polecat{
			Name: polecatName, Rig: rigName, State: polecat.StateIdle,
			ClonePath: repo, Branch: branch,
		}
		return r, townRoot, &recoveryDB{Fake: beadsfake.New()}, p, sandboxSeatEnv{seatFields: record}
	}

	parkMarker := func(t *testing.T, townRoot string) {
		t.Helper()
		if err := agentpause.Pause(townRoot, rigName, constants.RolePolecat, polecatName, "operator hold", "human", "idle"); err != nil {
			t.Fatalf("agentpause.Pause: %v", err)
		}
	}

	// wantParked asserts the fields the park owns and the fields it must not
	// touch, for the same seat shape under three marker states.
	assertStatus := func(t *testing.T, status RecoveryStatus, wantReusable bool, wantReuseStatus string) {
		t.Helper()
		if status.Reusable != wantReusable {
			t.Errorf("reusable = %v, want %v (status %+v)", status.Reusable, wantReusable, status)
		}
		if status.ReuseStatus != wantReuseStatus {
			t.Errorf("reuse_status = %q, want %q (status %+v)", status.ReuseStatus, wantReuseStatus, status)
		}
		// The park is a reuse gate, not a lifecycle fact: these stay as the
		// workstate decision computed them.
		if status.Verdict != polecat.WorkstateVerdictSafeToNuke {
			t.Errorf("verdict = %q, want %q", status.Verdict, polecat.WorkstateVerdictSafeToNuke)
		}
		if !status.SafeToNuke {
			t.Errorf("safe_to_nuke = false, want true (status %+v)", status)
		}
		if status.NeedsRecovery {
			t.Errorf("needs_recovery = true, want false (status %+v)", status)
		}
		if status.CountsTowardCapacity {
			t.Errorf("counts_toward_capacity = true, want false (status %+v)", status)
		}
	}

	t.Run("an unparked seat is unchanged", func(t *testing.T) {
		t.Parallel()
		r, _, db, p, env := newFixture(t)
		status := checkRecoveryForPolecatWith(env, db, r, rigName, polecatName, p, false)
		assertStatus(t, status, true, "idle-preserved")
	})

	t.Run("a parked seat is not reusable", func(t *testing.T) {
		t.Parallel()
		r, townRoot, db, p, env := newFixture(t)
		parkMarker(t, townRoot)

		status := checkRecoveryForPolecatWith(env, db, r, rigName, polecatName, p, false)
		assertStatus(t, status, false, polecat.WorkstateReuseStatusParked)
		if status.Reason != polecat.WorkstateReasonParked {
			t.Errorf("reason = %q, want %q", status.Reason, polecat.WorkstateReasonParked)
		}
		// The park reason the allocator reports must be surfaced, the way the
		// list reports it, not just a bare "parked".
		if !containsSubstring(status.Blockers, "operator hold") {
			t.Errorf("blockers = %v, want one naming the park reason", status.Blockers)
		}
	})

	t.Run("the by-ID agent bead read reports the same", func(t *testing.T) {
		t.Parallel()
		r, townRoot, db, p, env := newFixture(t)
		parkMarker(t, townRoot)

		// The record answers the seat's fields; the agent bead the old by-ID
		// read seeded is gone, so this case pins that the record-driven path
		// still reports the park refusal.
		status := checkRecoveryForPolecatWith(env, db, r, rigName, polecatName, p, false)
		assertStatus(t, status, false, polecat.WorkstateReuseStatusParked)
	})

	t.Run("an unreadable marker fails closed with the reason shown", func(t *testing.T) {
		t.Parallel()
		r, townRoot, db, p, _ := newFixture(t)

		// The marker file and the intent record share one path, so this
		// "{not json" file is an unreadable intent record. check-recovery reads
		// the seat's intent facts first, and an unreadable record fails closed:
		// the seat is needs-recovery and occupies capacity, never a free seat.
		markerPath := agentpause.FilePath(townRoot, rigName, constants.RolePolecat, polecatName)
		if err := os.MkdirAll(filepath.Dir(markerPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(markerPath, []byte("{not json"), 0o644); err != nil {
			t.Fatal(err)
		}

		status := checkRecoveryForPolecat(db, r, rigName, polecatName, p, false)
		if status.Verdict != polecat.WorkstateVerdictNeedsRecovery {
			t.Errorf("verdict = %q, want %q", status.Verdict, polecat.WorkstateVerdictNeedsRecovery)
		}
		if !status.NeedsRecovery || !status.CountsTowardCapacity {
			t.Errorf("needs_recovery = %v, counts_toward_capacity = %v, want both true", status.NeedsRecovery, status.CountsTowardCapacity)
		}
		if status.Reusable {
			t.Errorf("reusable = true, want false (status %+v)", status)
		}
		if !containsSubstring(status.Blockers, "malformed intent record") {
			t.Errorf("blockers = %v, want one naming the malformed intent record", status.Blockers)
		}
	})
}

func containsSubstring(values []string, want string) bool {
	for _, v := range values {
		if strings.Contains(v, want) {
			return true
		}
	}
	return false
}
