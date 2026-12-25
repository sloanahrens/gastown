package polecat

import (
	"time"

	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/rig"
)

// gitRepo is the part of *git.Git polecat works through: the rig's repo base
// (the shared .repo.git), each polecat worktree, and the
// holders of branches it claims (docs/testing.md, "Seams for external
// tools"). Unit tests open gitfake repositories instead.
type gitRepo interface {
	git.IndexSkewClassifier

	TopLevel() (string, error)
	GitDir() (string, error)
	CommonDir() (string, error)
	ConfigGet(key string) (string, error)
	ConfigSet(key, value string) error

	Rev(ref string) (string, error)
	RefExists(ref string) (bool, error)
	IsAncestor(ancestor, descendant string) (bool, error)
	RemoteRefsContaining(sha string) ([]string, error)
	// MergeBase, DiffNameOnly, DiffPathsNameOnly and CommitLandedOnTarget are
	// what land.WorkLandedOnTarget reads to prove a seat's leftover commits
	// actually landed (gt-jol0i).
	MergeBase(a, b string) (string, error)
	DiffNameOnly(base, head string) ([]string, error)
	DiffPathsNameOnly(a, b string, paths []string) ([]string, error)
	CommitLandedOnTarget(remote, target, commit string) bool
	FirstParentContains(commit, descendant string) (bool, error)
	Cherry(upstream, head string) (string, error)
	CountCommitsBehind(ref string) (int, error)
	CurrentBranch() (string, error)
	ListBranches(pattern string) ([]string, error)
	MergedPolecatBranches(ref string) ([]git.LocalBranchTip, error)
	DeleteBranch(name string, force bool) error
	RemoteDefaultBranch() string

	Fetch(remote string) error
	FetchBranch(remote, branch string) error
	FetchBranchWithTimeout(remote, branch string, timeout time.Duration) error
	FetchRefspecWithTimeout(remote, refspec string, timeout time.Duration) error
	Push(remote, branch string, force bool) error
	ListRemoteRefsWithHashes(remote, prefix string) ([]git.RemoteRef, error)
	ListRemoteRefsWithHashesTimeout(remote, prefix string, timeout time.Duration) ([]git.RemoteRef, error)

	Checkout(ref string) error
	CheckoutNewBranch(branch, startPoint string) error
	CheckoutResetBranch(branch, startPoint string) error
	CheckoutDetachForce(ref string) error
	ResetHard(ref string) error
	CleanForce() error

	WorktreeAddFromRef(path, branch, startPoint string) error
	WorktreeAddExistingForce(path, branch string) error
	WorktreeRemove(path string, force bool) error
	WorktreeMove(oldPath, newPath string) error
	WorktreePrune() error
	WorktreeList() ([]git.Worktree, error)

	CheckUncommittedWork() (*git.UncommittedWorkStatus, error)
	CheckUncommittedWorkLocal() (*git.UncommittedWorkStatus, error)
	BranchPushedToRemote(localBranch, remote string) (bool, int, error)
	BranchPreservationStatus(localBranch, remote string, targets []string) (git.BranchPreservationStatus, error)
	BranchPreservationStatusLocal(localBranch, remote string, targets []string) (git.BranchPreservationStatus, error)
	BranchTargetStatus(localBranch, remote string, targets []string) (git.BranchPreservationStatus, error)
	RefPreservedByRef(head, ref string) (git.BranchPreservationStatus, error)
}

var _ gitRepo = (*git.Git)(nil)

// gitOpener opens git on a working directory (open), on a bare repository's
// git directory (openDir), or as the tracked-file reader a rig config
// resolution reads (repoFile). Its zero value opens *git.Git; tests set the
// funcs to a gitfake world's openers. observe, when set, is the run observer
// each *git.Git it opens carries (git.Git.WithRunObserver).
//
// exec, when set, is the runner every handle Open returns sends its git calls
// through (git.ExecFunc); nil runs the real git on PATH, as the zero opener
// does. timeout, when positive, is the deadline those calls run under
// (git.Git.WithTimeout). An opener that carries exec is not the plain handle
// git's file-read shortcuts need, so isWorktreeRoot asks git instead.
type gitOpener struct {
	open     func(workDir string) gitRepo
	openDir  func(gitDir, workDir string) gitRepo
	observe  func()
	repoFile func(repoPath string) rig.RepoFileReader
	exec     git.ExecFunc
	timeout  time.Duration
}

// withObserver returns a copy of the opener whose *git.Git handles call
// observe once per git process, as git.Git.WithRunObserver does. The receiver
// is left as it was, as that method leaves its own handle.
func (o gitOpener) withObserver(observe func()) gitOpener {
	c := o
	c.observe = observe
	return c
}

// Open is a *git.Git on workDir (the real git on PATH unless the opener
// carries a runner), or the test's opener. It carries the runner and deadline
// the opener holds, so a caller that bounds one handle's git runs every call
// under that bound.
func (o gitOpener) Open(workDir string) gitRepo {
	if o.open == nil {
		g := git.NewGitWithExec(workDir, o.exec).WithRunObserver(o.observe)
		if o.timeout > 0 {
			g = g.WithTimeout(o.timeout)
		}
		return g
	}
	return o.open(workDir)
}

// OpenDir is git.NewGitWithDir(gitDir, workDir), or the test's opener.
func (o gitOpener) OpenDir(gitDir, workDir string) gitRepo {
	if o.openDir == nil {
		return git.NewGitWithDir(gitDir, workDir).WithRunObserver(o.observe)
	}
	return o.openDir(gitDir, workDir)
}

// RepoFile is the tracked-file reader at repoPath: git.NewGit(repoPath), or
// the test's opener. It is the seam rig.ReadRepoFile takes and is separate
// from gitRepo so a caller that reads a rig config does not widen the
// interface every polecat git read is declared through (gt-gfp7a).
func (o gitOpener) RepoFile(repoPath string) rig.RepoFileReader {
	if o.repoFile == nil {
		return git.NewGit(repoPath).WithRunObserver(o.observe)
	}
	return o.repoFile(repoPath)
}
