package polecat

import (
	"errors"
	"strings"
	"testing"
)

// TestClaimBranchRefusalIsOneLine pins that a refusal claimBranch cannot fix
// says why the holder was kept on the one line a dispatcher records (gt-pugp1q).
func TestClaimBranchRefusalIsOneLine(t *testing.T) {
	t.Parallel()
	mgr, mayorRig, _, added, w := canonicalWithPolecats(t, false, "beta")
	settleSeat(t, mgr, "beta")
	// Uncommitted edits make beta a holder with something to lose.
	heldBranch := "polecat/beta/gt-x+aaa"
	tip := w.rev(t, mayorRig, "origin/main")
	w.SetRef(t, mayorRig, "refs/heads/"+heldBranch, tip)
	w.SetRef(t, mayorRig, "refs/remotes/origin/"+heldBranch, tip)
	w.switchTo(t, added["beta"].ClonePath, heldBranch)
	dirtyWorktree(t, added["beta"].ClonePath)

	repoGit, err := mgr.repoBase()
	if err != nil {
		t.Fatalf("repoBase: %v", err)
	}
	err = mgr.claimBranch(repoGit, heldBranch, "gt-next")
	if !errors.Is(err, ErrBranchHeld) {
		t.Fatalf("claimBranch: want ErrBranchHeld, got %v", err)
	}
	first, _, _ := strings.Cut(err.Error(), "\n")
	if !strings.Contains(first, "holder not released:") || !strings.Contains(first, "git-dirty") {
		t.Errorf("refusal's first line %q does not say why the holder was kept", first)
	}
}
