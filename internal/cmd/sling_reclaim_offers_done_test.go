package cmd

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/steveyegge/gastown/internal/polecat"
)

// presentWorktree makes a directory the worktree check accepts as a live
// worktree: a .git directory with the HEAD, objects and refs git needs.
func presentWorktree(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, sub := range []string{".git/objects", ".git/refs"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestSlingReclaimOffersDoneMissingWorktree: a done seat with no issue and a
// structurally missing worktree is offered, and the reclaim is reported
// (gt-xj1gq1).
func TestSlingReclaimOffersDoneMissingWorktree(t *testing.T) {
	t.Parallel()
	mgr := &reclaimOutcomeFake{brokenIdleReclaimerFake: brokenIdleReclaimerFake{
		polecats: []*polecat.Polecat{{Name: "agate", State: polecat.StateDone, ClonePath: filepath.Join(t.TempDir(), "gone")}},
	}}
	if got, want := runReclaimSweepSummary(mgr, SlingSpawnOptions{}), "reclaim 0s (reclaimed agate), total 0s"; got != want {
		t.Fatalf("Summary() = %q, want %q", got, want)
	}
	if want := []string{"agate"}; !slices.Equal(mgr.reclaimed, want) {
		t.Fatalf("reclaimed seats = %v, want %v", mgr.reclaimed, want)
	}
}

// TestSlingReclaimOffersDoneSkips: a done seat with a present worktree or a
// live issue, and a working or stuck seat, are not offered; an idle seat is
// offered as before (gt-xj1gq1).
func TestSlingReclaimOffersDoneSkips(t *testing.T) {
	t.Parallel()
	present := presentWorktree(t)
	missing := filepath.Join(t.TempDir(), "gone")
	tests := []struct {
		name        string
		seat        *polecat.Polecat
		wantReclaim bool
	}{
		{"done with a present worktree", &polecat.Polecat{Name: "agate", State: polecat.StateDone, ClonePath: present}, false},
		{"done that still has an issue", &polecat.Polecat{Name: "agate", State: polecat.StateDone, Issue: "gt-bean", ClonePath: missing}, false},
		{"working", &polecat.Polecat{Name: "agate", State: polecat.StateWorking, ClonePath: missing}, false},
		{"stuck", &polecat.Polecat{Name: "agate", State: polecat.StateStuck, ClonePath: missing}, false},
		{"idle behaves as before", &polecat.Polecat{Name: "agate", State: polecat.StateIdle, ClonePath: missing}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mgr := &reclaimOutcomeFake{brokenIdleReclaimerFake: brokenIdleReclaimerFake{polecats: []*polecat.Polecat{tc.seat}}}
			reclaimed, err := reclaimBrokenIdlePolecatForSling(mgr)
			if err != nil {
				t.Fatalf("reclaimBrokenIdlePolecatForSling() error = %v", err)
			}
			if reclaimed != tc.wantReclaim {
				t.Fatalf("reclaimBrokenIdlePolecatForSling() = %v, want %v (reclaimed %v)", reclaimed, tc.wantReclaim, mgr.reclaimed)
			}
			if want := []string{"agate"}; tc.wantReclaim && !slices.Equal(mgr.reclaimed, want) {
				t.Fatalf("reclaimed seats = %v, want %v", mgr.reclaimed, want)
			} else if !tc.wantReclaim && len(mgr.reclaimed) != 0 {
				t.Fatalf("reclaimed seats = %v, want none offered", mgr.reclaimed)
			}
		})
	}
}
