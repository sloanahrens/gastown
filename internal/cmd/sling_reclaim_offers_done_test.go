package cmd

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/steveyegge/gastown/internal/polecat"
)

// The answers a fake worktree verifier gives the sweep.
func healthyWorktree(string) error { return nil }

func structurallyMissingWorktree(clonePath string) error {
	return &polecat.WorktreeIntegrityError{Path: clonePath, Err: errors.New("worktree directory does not exist")}
}

func unreadableWorktree(string) error {
	return errors.New("checking worktree directory: permission denied")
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

// TestSlingReclaimOffersDoneSkips: a done seat with a usable worktree or a
// live issue, a done seat whose worktree git cannot read, and a working or
// stuck seat, are not offered; an idle seat is offered as before (gt-xj1gq1).
func TestSlingReclaimOffersDoneSkips(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		seat        *polecat.Polecat
		verify      func(clonePath string) error
		wantOffered bool
	}{
		{"done with a usable worktree", &polecat.Polecat{Name: "agate", State: polecat.StateDone, ClonePath: "live"}, healthyWorktree, false},
		{"done with a worktree git cannot read", &polecat.Polecat{Name: "agate", State: polecat.StateDone, ClonePath: "unreadable"}, unreadableWorktree, false},
		{"done that still has an issue", &polecat.Polecat{Name: "agate", State: polecat.StateDone, Issue: "gt-bean", ClonePath: "gone"}, structurallyMissingWorktree, false},
		{"working", &polecat.Polecat{Name: "agate", State: polecat.StateWorking, ClonePath: "gone"}, structurallyMissingWorktree, false},
		{"stuck", &polecat.Polecat{Name: "agate", State: polecat.StateStuck, ClonePath: "gone"}, structurallyMissingWorktree, false},
		{"idle behaves as before", &polecat.Polecat{Name: "agate", State: polecat.StateIdle, ClonePath: "gone"}, structurallyMissingWorktree, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mgr := &reclaimOutcomeFake{brokenIdleReclaimerFake: brokenIdleReclaimerFake{polecats: []*polecat.Polecat{tc.seat}}}
			offered, err := reclaimBrokenIdlePolecatForSling(mgr, tc.verify)
			if err != nil {
				t.Fatalf("reclaimBrokenIdlePolecatForSling() error = %v", err)
			}
			if offered != tc.wantOffered {
				t.Fatalf("offered = %v, want %v", offered, tc.wantOffered)
			}
			var want []string
			if tc.wantOffered {
				want = []string{"agate"}
			}
			if !slices.Equal(mgr.reclaimed, want) {
				t.Fatalf("reclaimed seats = %v, want %v", mgr.reclaimed, want)
			}
		})
	}
}
