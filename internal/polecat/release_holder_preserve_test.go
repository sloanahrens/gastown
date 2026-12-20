package polecat

import (
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/testutil/seatrecord"
)

// gt-sr7oyz: a rework sling must release an idle seat standing on an attempt
// the landing worker already rejected and origin has moved past, after pushing
// that head to the preserve ref nuke uses, so no commit is held by a local
// branch label alone and the seat reads reusable instead of git-unpushed.

// rejectionNote is the note a landing rejection leaves, naming head as the
// rejected attempt.
func rejectionNote(head string) string {
	return land.FormatRejectionNote(land.RejectionNote{Attempt: 1, Reason: "review blocked it", Branch: "polecat/beta/gt-sling+aaa", Target: "main", MR: "gt-sling", Head: head})
}

// preserveHolderFixture is a rig where beta, an idle flash seat whose sandbox
// is gone, stands on a rejected attempt on a branch origin has moved past. It
// returns the origin repository the push goes to.
func preserveHolderFixture(t *testing.T, notes func(head string) string) (mgr *Manager, w *world, beta *Polecat, branch, head, bead, origin string) {
	t.Helper()
	mgr, mayorRig, bd, added, w := canonicalWithPolecats(t, true, "beta")
	beta = added["beta"]
	branch = beta.Branch
	// The gateway reports the sandbox gone, so the reuse gate measures the host
	// worktree and its remote-ref proof (gt-zgoo3, gt-dah9j9).
	mgr.sandboxSeat = func(string, string) (LiveGitState, bool) {
		return SandboxSeatGitState("", false, nil, "sb"), true
	}
	head = w.writeAndCommit(t, beta.ClonePath, "the rejected attempt", map[string]string{"attempt.txt": "x\n"})
	w.checkout(t, beta.ClonePath)
	// Origin is a repository of its own, its branch at main while beta's local
	// branch carries the attempt the landing worker rejected.
	origin = filepath.Join(t.TempDir(), "origin.git")
	main := w.rev(t, mayorRig, "refs/heads/main")
	w.InitBare(t, origin)
	w.SetRef(t, origin, "refs/heads/main", main)
	w.SetRef(t, origin, "refs/heads/"+branch, main)
	w.AddRemote(t, beta.ClonePath, "origin", origin)
	w.SetRef(t, mayorRig, "refs/remotes/origin/"+branch, main)
	seatrecord.Write(t, mgr.townRoot, mgr.rig.Name, "beta", seatrecord.Fields{AgentState: "awaiting-gate", CleanupStatus: "clean", Agent: "flash"})
	bead = "gt-sling"
	bd.Seed(beads.Issue{ID: bead, Title: "the rework", Notes: notes(head)})
	return mgr, w, beta, branch, head, bead, origin
}

// slingRefused claims branch for bead and asserts the holder stayed on it.
func slingRefused(t *testing.T, mgr *Manager, w *world, beta *Polecat, branch, bead string) error {
	t.Helper()
	err := mgr.claimBranch(w.repo(beta.ClonePath), branch, bead)
	if !errors.Is(err, ErrBranchHeld) {
		t.Fatalf("claimBranch = %v, want ErrBranchHeld", err)
	}
	if b := w.branch(t, beta.ClonePath); b != branch {
		t.Errorf("beta is on %q, want it left on %q", b, branch)
	}
	return err
}

func TestReleaseHolderPreservesSupersededHead(t *testing.T) {
	t.Parallel()
	mgr, w, beta, branch, head, bead, origin := preserveHolderFixture(t, rejectionNote)
	if err := mgr.claimBranch(w.repo(beta.ClonePath), branch, bead); err != nil {
		t.Fatalf("claimBranch refused a superseded head: %v", err)
	}
	ref := git.PreserveRefName(branch, head)
	if got := w.Ref(origin, "refs/heads/"+ref); got != head {
		t.Errorf("origin %s = %q, want the rejected head %s", ref, got, head)
	}
	if b := w.branch(t, beta.ClonePath); b != "HEAD" {
		t.Errorf("beta is on %q, want its checkout released", b)
	}
	if d := mgr.ReuseDecisionForPolecat("beta", StateIdle); !d.Reusable {
		t.Errorf("beta reads %q, want reusable", d.Reason)
	}
}

func TestReleaseHolderPreserveFailureStaysBlocked(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		prep func(t *testing.T, mgr *Manager, w *world, beta *Polecat, branch, head, origin string)
		want string
	}{
		{"the push is refused", func(t *testing.T, _ *Manager, w *world, _ *Polecat, branch, head, origin string) {
			sib := w.Commit(t, origin, "sib", "another attempt", map[string]string{"sib.txt": "y\n"})
			w.SetRef(t, origin, "refs/heads/"+git.PreserveRefName(branch, head), sib)
		}, "non-fast-forward"},
		{"the read-back differs", func(_ *testing.T, mgr *Manager, _ *world, beta *Polecat, branch, head, _ string) {
			orig := mgr.gits.open
			mgr.gits.open = func(dir string) gitRepo {
				if sameWorktreePath(dir, beta.ClonePath) {
					return tamperList{gitRepo: orig(dir), prefix: "refs/heads/" + git.PreserveRefName(branch, head), hash: head[:7]}
				}
				return orig(dir)
			}
		}, "origin holds"},
		{"the read-back cannot be listed", func(_ *testing.T, mgr *Manager, _ *world, beta *Polecat, branch, head, _ string) {
			orig := mgr.gits.open
			mgr.gits.open = func(dir string) gitRepo {
				if sameWorktreePath(dir, beta.ClonePath) {
					return tamperList{gitRepo: orig(dir), prefix: "refs/heads/" + git.PreserveRefName(branch, head), err: errors.New("ls-remote failed")}
				}
				return orig(dir)
			}
		}, "ls-remote failed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mgr, w, beta, branch, head, bead, origin := preserveHolderFixture(t, rejectionNote)
			tc.prep(t, mgr, w, beta, branch, head, origin)
			if err := slingRefused(t, mgr, w, beta, branch, bead); !strings.Contains(err.Error(), tc.want) ||
				!strings.Contains(err.Error(), "preserving its head failed") {
				t.Errorf("failure %q does not carry %q", err, tc.want)
			}
		})
	}
}

type refspecRecorder struct {
	gitRepo
	refspecs *[]string
}

func (r refspecRecorder) Push(remote, refspec string, force bool) error {
	*r.refspecs = append(*r.refspecs, refspec)
	return r.gitRepo.Push(remote, refspec, force)
}

// TestReleaseHolderPreserveNamesFullRef: a commit source needs refs/heads/ as its destination.
func TestReleaseHolderPreserveNamesFullRef(t *testing.T) {
	t.Parallel()
	t.Run("the preserve push names a full ref", func(t *testing.T) {
		t.Parallel()
		mgr, w, beta, branch, _, bead, _ := preserveHolderFixture(t, rejectionNote)
		var refspecs []string
		orig := mgr.gits.open
		mgr.gits.open = func(dir string) gitRepo {
			if sameWorktreePath(dir, beta.ClonePath) {
				return refspecRecorder{gitRepo: orig(dir), refspecs: &refspecs}
			}
			return orig(dir)
		}
		if err := mgr.claimBranch(w.repo(beta.ClonePath), branch, bead); err != nil {
			t.Fatalf("claimBranch refused a superseded head: %v", err)
		}
		if len(refspecs) != 1 {
			t.Fatalf("pushes = %q, want one preserve push", refspecs)
		}
		if _, dst, _ := strings.Cut(refspecs[0], ":"); !strings.HasPrefix(dst, "refs/heads/") {
			t.Errorf("preserve push refspec %q does not name a full ref", refspecs[0])
		}
	})
}

// TestReleaseHolderPreservesNothingOnAReadFailure covers each read the preserve
// needs: a failed read refuses the holder and pushes nothing.
func TestReleaseHolderPreservesNothingOnAReadFailure(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		prep func(t *testing.T, mgr *Manager, w *world, beta *Polecat, branch, bead, origin string)
		want string
	}{
		{"the holder's HEAD is unreadable", func(_ *testing.T, mgr *Manager, _ *world, beta *Polecat, _, _, _ string) {
			orig := mgr.gits.open
			mgr.gits.open = func(dir string) gitRepo {
				if sameWorktreePath(dir, beta.ClonePath) {
					return headUnreadableRepo{orig(dir)}
				}
				return orig(dir)
			}
		}, "reading the holder's HEAD"},
		{"the bead is unreadable", func(_ *testing.T, mgr *Manager, _ *world, _ *Polecat, _, bead, _ string) {
			mgr.beads.(*polecatDB).forgetAgent(bead)
		}, "reading bead"},
		{"the bead reads as nothing", func(_ *testing.T, mgr *Manager, _ *world, _ *Polecat, _, _, _ string) {
			mgr.beads = nilIssueBeads{mgr.beads}
		}, "reading bead"},
		{"origin cannot be listed", func(t *testing.T, _ *Manager, w *world, _ *Polecat, _, _, origin string) {
			w.RemoveRepo(t, origin)
		}, "listing"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mgr, w, beta, branch, head, bead, origin := preserveHolderFixture(t, rejectionNote)
			tc.prep(t, mgr, w, beta, branch, bead, origin)
			err := slingRefused(t, mgr, w, beta, branch, bead)
			if !strings.Contains(err.Error(), "preserving its head failed") || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("failure %q does not carry %q", err, tc.want)
			}
			if got := w.Ref(origin, "refs/heads/"+git.PreserveRefName(branch, head)); got != "" {
				t.Errorf("origin holds %s, want no preserve push", got)
			}
		})
	}
}

// nilIssueBeads answers every bead read as nothing at all, as a store that
// reports neither an issue nor an error.
type nilIssueBeads struct{ polecatBeads }

func (nilIssueBeads) Show(string) (*beads.Issue, error) { return nil, nil }

// tamperList is a repository whose remote listing lies about one ref, as a
// remote that accepted a push but does not hold it.
type tamperList struct {
	gitRepo
	prefix, hash string
	err          error
}

func (r tamperList) ListRemoteRefsWithHashes(remote, prefix string) ([]git.RemoteRef, error) {
	if prefix == r.prefix {
		if r.err != nil {
			return nil, r.err
		}
		return []git.RemoteRef{{Name: prefix, Hash: r.hash}}, nil
	}
	return r.gitRepo.ListRemoteRefsWithHashes(remote, prefix)
}

// pushCounter counts the pushes that reach it, so a test can assert a holder
// was not pushed.
type pushCounter struct {
	gitRepo
	count *atomic.Int32
}

func (r pushCounter) Push(remote, refspec string, force bool) error {
	r.count.Add(1)
	return r.gitRepo.Push(remote, refspec, force)
}

func TestReleaseHolderPreservesOnlyARejectedHead(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		notes func(head string) string
	}{
		{"the head is in no rejection block", func(string) string {
			return rejectionNote("0000000000000000000000000000000000000000")
		}},
		{"the bead has no rejection block", func(string) string { return "plain notes" }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mgr, w, beta, branch, head, bead, origin := preserveHolderFixture(t, tc.notes)
			var pushes atomic.Int32
			orig := mgr.gits.open
			mgr.gits.open = func(dir string) gitRepo {
				if sameWorktreePath(dir, beta.ClonePath) {
					return pushCounter{gitRepo: orig(dir), count: &pushes}
				}
				return orig(dir)
			}
			slingRefused(t, mgr, w, beta, branch, bead)
			if got := pushes.Load(); got != 0 {
				t.Errorf("pushes = %d, want none", got)
			}
			if got := w.Ref(origin, "refs/heads/"+git.PreserveRefName(branch, head)); got != "" {
				t.Errorf("origin holds %s, want no preserve push", got)
			}
		})
	}
}
