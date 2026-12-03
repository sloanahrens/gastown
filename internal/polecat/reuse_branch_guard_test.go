package polecat

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/intent"
)

// gt-0kk2: no polecat reuse may move a branch it does not own.

// TestReuseIdlePolecat_CrossedSwap_LeavesHeldBranchRefAlone is the regression:
// the branch the worktree was holding must still name its own commit after reuse.
func TestReuseIdlePolecat_CrossedSwap_LeavesHeldBranchRefAlone(t *testing.T) {
	t.Parallel()
	mgr, mayorRig, _, added, w := canonicalWithPolecats(t, false, "alpha")
	settleSeat(t, mgr, "alpha")
	alpha := added["alpha"]

	mainSHA := w.rev(t, mayorRig, "origin/main")

	// alpha's worktree starts out holding another polecat's branch, the state the
	// gt-9ed0 session woke up in. Its tip is already on origin (and at the tip of
	// main, so the reuse gate still reads the slot as reusable — the reset
	// happened inside a reuse that the gate had cleared).
	heldBranch := "polecat/quartz/gt-9ed0+mudclpwf"
	w.SetRef(t, mayorRig, "refs/heads/"+heldBranch, mainSHA)
	w.SetRef(t, mayorRig, "refs/remotes/origin/"+heldBranch, mainSHA)
	w.switchTo(t, alpha.ClonePath, heldBranch)

	heldBefore := w.rev(t, alpha.ClonePath, "refs/heads/"+heldBranch)

	// The resume target: a different bead's branch, one commit ahead of main.
	resumeBranch := "polecat/jasper/gt-bagu+mudcl5gv"
	resumeSHA := w.branchAtNewCommit(t, mayorRig, resumeBranch, mainSHA, "bagu work (gt-bagu)")
	w.SetRef(t, mayorRig, "refs/remotes/origin/"+resumeBranch, resumeSHA)

	reused, err := mgr.ReuseIdlePolecat("alpha", AddOptions{
		HookBead:     "gt-next",
		ResumeBranch: resumeBranch,
	})
	if err != nil {
		t.Fatalf("ReuseIdlePolecat: %v", err)
	}

	heldAfter := w.rev(t, reused.ClonePath, "refs/heads/"+heldBranch)
	if heldAfter != heldBefore {
		t.Errorf("refs/heads/%s moved from %s to %s during reuse — a polecat must never move the branch it merely holds",
			heldBranch, heldBefore, heldAfter)
	}

	// A branch of the seat's own at the resumed tip; the resumed ref stays put.
	if reused.Branch == resumeBranch || !strings.HasPrefix(reused.Branch, "polecat/alpha/") {
		t.Errorf("reused branch = %q, want a branch under polecat/alpha/", reused.Branch)
	}
	if head := w.branch(t, reused.ClonePath); head != reused.Branch {
		t.Errorf("HEAD = %q, want %q", head, reused.Branch)
	}
	if got := w.rev(t, mayorRig, "refs/heads/"+resumeBranch); got != resumeSHA {
		t.Errorf("refs/heads/%s = %s, want it left at %s", resumeBranch, got, resumeSHA)
	}
	if tip := w.rev(t, reused.ClonePath, "HEAD"); tip != resumeSHA {
		t.Errorf("HEAD = %s, want the resume branch's origin tip %s", tip, resumeSHA)
	}
	if w.dirty(t, reused.ClonePath) {
		t.Errorf("reused worktree is dirty")
	}
}

// TestReuseIdlePolecat_FreshSling_LeavesHeldBranchRefAlone covers the fresh path
// (no --branch): a reuse resets to origin/main, and the branch the worktree was
// holding must not follow it there.
func TestReuseIdlePolecat_FreshSling_LeavesHeldBranchRefAlone(t *testing.T) {
	t.Parallel()
	mgr, mayorRig, _, added, w := canonicalWithPolecats(t, false, "alpha")
	settleSeat(t, mgr, "alpha")
	alpha := added["alpha"]

	mainSHA := w.rev(t, mayorRig, "origin/main")

	// alpha's worktree holds another bead's branch, one commit ahead of main so a
	// reset to origin/main would be visible in the ref.
	heldBranch := "polecat/pearl/gt-mjll+mud9574c"
	heldSHA := w.branchAtNewCommit(t, mayorRig, heldBranch, mainSHA, "pearl work (gt-mjll)")
	w.switchTo(t, alpha.ClonePath, heldBranch)

	reused, err := mgr.ReuseIdlePolecat("alpha", AddOptions{HookBead: "gt-next"})
	if err != nil {
		t.Fatalf("ReuseIdlePolecat: %v", err)
	}

	heldAfter := w.rev(t, reused.ClonePath, "refs/heads/"+heldBranch)
	if heldAfter != heldSHA {
		t.Errorf("refs/heads/%s moved from %s to %s during a fresh sling — the reuse must not rewrite the branch it merely held",
			heldBranch, heldSHA, heldAfter)
	}
	if reused.Branch == heldBranch {
		t.Errorf("fresh sling reused branch %q instead of creating one", heldBranch)
	}
	if tip := w.rev(t, reused.ClonePath, "HEAD"); tip != mainSHA {
		t.Errorf("HEAD = %s, want the fresh branch at origin/main %s", tip, mainSHA)
	}
}

// TestReuseIdlePolecat_RefusesBranchHeldByAnotherWorktree covers the other half
// of the crossed swap: when the resume target is checked out in a different
// worktree, reuse must refuse loudly and leave both worktrees untouched.
func TestReuseIdlePolecat_RefusesBranchHeldByAnotherWorktree(t *testing.T) {
	t.Parallel()
	mgr, mayorRig, _, added, w := canonicalWithPolecats(t, false, "alpha")
	settleSeat(t, mgr, "alpha")
	alpha := added["alpha"]
	beta, err := mgr.AddWithOptions("beta", AddOptions{})
	if err != nil {
		t.Fatalf("AddWithOptions(beta): %v", err)
	}

	mainSHA := w.rev(t, mayorRig, "origin/main")

	// The branch beta is live on. Resuming it in alpha would put two worktrees on
	// one ref, which is how the crossed state that stranded gt-9ed0 was built.
	heldBranch := "polecat/alpha/gt-x+aaa"
	w.SetRef(t, mayorRig, "refs/heads/"+heldBranch, mainSHA)
	w.SetRef(t, mayorRig, "refs/remotes/origin/"+heldBranch, mainSHA)
	w.switchTo(t, beta.ClonePath, heldBranch)
	// Uncommitted edits make beta live work. A clean idle holder is released
	// instead of refused (gt-l9td).
	dirtyWorktree(t, beta.ClonePath)

	alphaBefore := w.branch(t, alpha.ClonePath)

	_, err = mgr.ReuseIdlePolecat("alpha", AddOptions{
		HookBead:     "gt-next",
		ResumeBranch: heldBranch,
	})
	if err == nil {
		t.Fatal("ReuseIdlePolecat resumed a branch checked out in another worktree; want refusal")
	}
	if !errors.Is(err, ErrBranchHeld) {
		t.Fatalf("refusal is not ErrBranchHeld, so callers cannot tell it from a recoverable failure: %v", err)
	}
	if !strings.Contains(err.Error(), "already checked out at") {
		t.Fatalf("refusal does not explain the conflict: %v", err)
	}
	if holder := holderFromRefusal(t, err.Error()); !sameWorktreePath(holder, beta.ClonePath) {
		t.Errorf("refusal named holder %q, want beta's worktree %q", holder, beta.ClonePath)
	}

	// Refusing must be inert: alpha keeps the branch it had, and neither ref moved.
	if alphaAfter := w.branch(t, alpha.ClonePath); alphaAfter != alphaBefore {
		t.Errorf("alpha's checked-out branch changed from %q to %q on a refused reuse", alphaBefore, alphaAfter)
	}
	if betaHead := w.branch(t, beta.ClonePath); betaHead != heldBranch {
		t.Errorf("beta's checked-out branch = %q, want %q", betaHead, heldBranch)
	}
	if tip := w.rev(t, beta.ClonePath, "refs/heads/"+heldBranch); tip != mainSHA {
		t.Errorf("refs/heads/%s moved to %s on a refused reuse, want %s", heldBranch, tip, mainSHA)
	}
}

// TestAddWithOptions_RefusesResumeBranchHeldByAnotherWorktree covers the fallback
// a refused reuse lands on: attaching a brand-new worktree to the held branch
// with `worktree add --force`, which git permits and so needs the same check.
func TestAddWithOptions_RefusesResumeBranchHeldByAnotherWorktree(t *testing.T) {
	t.Parallel()
	mgr, mayorRig, _, added, w := canonicalWithPolecats(t, false, "alpha")
	settleSeat(t, mgr, "alpha")
	alpha := added["alpha"]

	mainSHA := w.rev(t, mayorRig, "origin/main")
	heldBranch := "polecat/alpha/gt-x+aaa"
	w.SetRef(t, mayorRig, "refs/heads/"+heldBranch, mainSHA)
	w.SetRef(t, mayorRig, "refs/remotes/origin/"+heldBranch, mainSHA)
	w.switchTo(t, alpha.ClonePath, heldBranch)
	dirtyWorktree(t, alpha.ClonePath)

	_, err := mgr.AddWithOptions("beta", AddOptions{HookBead: "gt-next", ResumeBranch: heldBranch})
	if err == nil {
		t.Fatal("AddWithOptions attached a second worktree to a held branch; want refusal")
	}
	if !errors.Is(err, ErrBranchHeld) {
		t.Fatalf("refusal is not ErrBranchHeld: %v", err)
	}

	// The refused allocation must roll back: no beta directory left to occupy a slot.
	if mgr.exists("beta") {
		t.Error("refused AddWithOptions left beta behind")
	}
	if head := w.branch(t, alpha.ClonePath); head != heldBranch {
		t.Errorf("alpha's checked-out branch = %q, want %q", head, heldBranch)
	}
}

// TestHeldByOtherWorktree_FailsClosedOnUnreadableList pins the failure path: a
// worktree list that cannot be read must refuse, not report the branch free.
func TestHeldByOtherWorktree_FailsClosedOnUnreadableList(t *testing.T) {
	t.Parallel()
	notARepo := t.TempDir()
	branch := "polecat/other/gt-x+aaa"

	err := heldByOtherWorktree(newWorld().repo(notARepo), branch)
	if err == nil {
		t.Fatal("unreadable worktree list reported the branch as free; want a refusal")
	}
	if !errors.Is(err, ErrBranchHeld) {
		t.Fatalf("want ErrBranchHeld, got %v", err)
	}
	if !strings.Contains(err.Error(), branch) {
		t.Errorf("refusal does not name the branch: %v", err)
	}
}

// TestHeldByOtherWorktree_MessageNamesHolderAndReleaseCommand pins the two
// facts a caller needs to act on the refusal instead of reporting it: the
// worktree that holds the branch, and the command that frees it (gt-g3dgx).
func TestHeldByOtherWorktree_MessageNamesHolderAndReleaseCommand(t *testing.T) {
	t.Parallel()
	_, mayorRig, _, added, w := canonicalWithPolecats(t, false, "alpha")
	holder := added["alpha"].ClonePath

	branch := "polecat/other/gt-x+aaa"
	w.SetRef(t, mayorRig, "refs/heads/"+branch, w.rev(t, mayorRig, "origin/main"))
	w.switchTo(t, holder, branch)

	err := heldByOtherWorktree(w.repo(mayorRig), branch)
	if err == nil {
		t.Fatal("a branch checked out in alpha's worktree was reported free")
	}
	// Both paths are read through a symlink, the logical path a caller may hold
	// where git reports the physical one (macOS /var vs /private/var). The
	// refusal must compare equal to that path however it spells it, so a raw
	// string comparison against it would be wrong here (gt-s9oxo).
	logical := symlinkedAlias(t, holder)
	if named := holderFromRefusal(t, err.Error()); !sameWorktreePath(named, logical) {
		t.Errorf("refusal names holder %q, want the worktree holding the branch %q", named, logical)
	}
	if released := releasePathFromRefusal(t, err.Error()); !sameWorktreePath(released, logical) {
		t.Errorf("release command names worktree %q, want the worktree holding the branch %q", released, logical)
	}
}

// TestReuseIdlePolecat_IgnoresPrunableHolder covers a registration whose
// directory is gone: git still lists the branch for it, but there is no HEAD
// there to conflict with, and refusing would strand the resume until someone
// pruned the stale entry by hand.
func TestReuseIdlePolecat_IgnoresPrunableHolder(t *testing.T) {
	t.Parallel()
	mgr, mayorRig, _, w := canonicalRig(t)
	mainSHA := w.rev(t, mayorRig, "origin/main")

	// The holder: a worktree deleted without being pruned, left on the branch.
	deadPath := filepath.Join(t.TempDir(), "stale-worktree")
	resumeBranch := "polecat/jasper/gt-bagu+mudcl5gv"
	resumeSHA := w.branchAtNewCommit(t, mayorRig, resumeBranch, mainSHA, "bagu work (gt-bagu)")
	w.SetRef(t, mayorRig, "refs/remotes/origin/"+resumeBranch, resumeSHA)
	if err := w.OpenBranchRepo(mayorRig).WorktreeAddDetached(deadPath, mainSHA); err != nil {
		t.Fatal(err)
	}
	w.switchTo(t, deadPath, resumeBranch)
	if err := os.RemoveAll(deadPath); err != nil {
		t.Fatalf("removing the holder's directory: %v", err)
	}

	alpha, err := mgr.AddWithOptions("alpha", AddOptions{})
	if err != nil {
		t.Fatalf("AddWithOptions: %v", err)
	}
	// The seat finished clean: its record, not an agent bead, carries that.
	writeSeatRecord(t, mgr, "alpha", intent.Record{TurnState: "done", ExitType: "done", CleanupStatus: "clean"})

	reused, err := mgr.ReuseIdlePolecat("alpha", AddOptions{
		HookBead:     "gt-next",
		ResumeBranch: resumeBranch,
	})
	if err != nil {
		t.Fatalf("ReuseIdlePolecat refused a branch whose only holder is a deleted worktree: %v", err)
	}
	if tip := w.rev(t, reused.ClonePath, "HEAD"); tip != resumeSHA {
		t.Errorf("HEAD = %s, want the resume branch's origin tip %s (worktree %s)", tip, resumeSHA, alpha.ClonePath)
	}
	// The stale registration is pruned, not just ignored: git 2.50 refuses the
	// checkout above while it exists, and 2.42 does not, so this is the
	// assertion that holds the fix on either version (gt-22hdp.39).
	list, err := w.repo(mayorRig).WorktreeList()
	if err != nil {
		t.Fatal(err)
	}
	for _, wt := range list {
		if wt.Path == deadPath {
			t.Errorf("the deleted holder is still registered: %+v", list)
		}
	}
}

// holderFromRefusal pulls the holding worktree path out of a refusal message.
func holderFromRefusal(t *testing.T, message string) string {
	t.Helper()

	const marker = "already checked out at "
	idx := strings.Index(message, marker)
	if idx < 0 {
		t.Fatalf("no holder path in refusal: %s", message)
	}
	holder := message[idx+len(marker):]
	if nl := strings.IndexByte(holder, '\n'); nl >= 0 {
		holder = holder[:nl]
	}
	return holder
}

// releasePathFromRefusal pulls the worktree path out of the release command a
// refusal prints. The command quotes the path for a shell, so the quoted form
// is unquoted here; the caller compares it the same symlink-tolerant way it
// compares the holder name beside it.
func releasePathFromRefusal(t *testing.T, message string) string {
	t.Helper()

	const prefix = "git -C "
	const suffix = " checkout --detach"
	idx := strings.Index(message, prefix)
	if idx < 0 {
		t.Fatalf("no release command in refusal: %s", message)
	}
	rest := message[idx+len(prefix):]
	end := strings.Index(rest, suffix)
	if end < 0 {
		t.Fatalf("release command does not end in %q: %s", suffix, message)
	}
	return unquoteShellArg(rest[:end])
}

// unquoteShellArg reverses config.ShellQuote for one argument: a bare value, or
// a single-quoted one whose embedded single quotes are backslash-escaped.
func unquoteShellArg(arg string) string {
	if len(arg) < 2 || arg[0] != '\'' || arg[len(arg)-1] != '\'' {
		return arg
	}
	return strings.ReplaceAll(arg[1:len(arg)-1], `'\''`, `'`)
}

// TestReleasePathFromRefusal_UndoesTheShellQuoting pins that the extracted path
// is the worktree path itself, bare or shell-quoted, so it can be compared like
// the holder name next to it (gt-s9oxo).
func TestReleasePathFromRefusal_UndoesTheShellQuoting(t *testing.T) {
	t.Parallel()

	const head = "branch-held: b is already checked out at HOLDER\nrelease it with: "
	cases := []struct {
		name    string
		command string
		want    string
	}{
		{"bare path", "git -C /town/rig/polecats/alpha/rig checkout --detach", "/town/rig/polecats/alpha/rig"},
		{"path with a space", "git -C '/town/my rig/polecats/alpha/rig' checkout --detach", "/town/my rig/polecats/alpha/rig"},
		{"path with an embedded quote", `git -C '/town/o'\''brien/rig' checkout --detach`, `/town/o'brien/rig`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := releasePathFromRefusal(t, head+tc.command+"\n"); got != tc.want {
				t.Errorf("releasePathFromRefusal(%q) = %q, want %q", tc.command, got, tc.want)
			}
		})
	}
}

// resetFailingRepo is a gitRepo whose ResetHard fails, as a worktree the reset
// cannot move does; every other call reaches the world it wraps.
type resetFailingRepo struct {
	gitRepo
}

func (r resetFailingRepo) ResetHard(string) error {
	return errors.New("reset refused")
}

// TestReuseIdlePolecat_RefusesWhenTheResetFails: the resumed seat's own branch
// is cut at HEAD, so a reset the reuse cannot confirm is a refusal — never an
// own branch off a tip the resume did not name (gt-4ozhi8).
func TestReuseIdlePolecat_RefusesWhenTheResetFails(t *testing.T) {
	t.Parallel()
	mgr, mayorRig, _, _, w := canonicalWithPolecats(t, false, "alpha")
	settleSeat(t, mgr, "alpha")
	resume := "polecat/jasper/gt-bagu+aaa"
	resumeSHA := w.branchAtNewCommit(t, mayorRig, resume, w.rev(t, mayorRig, "origin/main"), "jasper work")
	w.SetRef(t, mayorRig, "refs/remotes/origin/"+resume, resumeSHA)

	base := w.opener()
	mgr.gits = gitOpener{
		open:     func(dir string) gitRepo { return resetFailingRepo{base.open(dir)} },
		openDir:  base.openDir,
		repoFile: base.repoFile,
	}

	_, err := mgr.ReuseIdlePolecat("alpha", AddOptions{HookBead: "gt-next", ResumeBranch: resume})
	if err == nil || !strings.Contains(err.Error(), "resetting worktree to origin/"+resume) {
		t.Fatalf("err = %v, want a refusal naming the reset it could not confirm", err)
	}
}

// An own branch the reuse cannot create fails it, naming both branches; the
// resume ref is untouched (gt-4ozhi8).
func TestReuseIdlePolecat_OwnBranchFailureNamesBothBranches(t *testing.T) {
	t.Parallel()
	mgr, mayorRig, _, _, w := canonicalWithPolecats(t, false, "alpha")
	settleSeat(t, mgr, "alpha")
	resume := "polecat/jasper/gt-bagu+aaa"
	resumeSHA := w.branchAtNewCommit(t, mayorRig, resume, w.rev(t, mayorRig, "origin/main"), "jasper work")
	w.SetRef(t, mayorRig, "refs/remotes/origin/"+resume, resumeSHA)
	// Pin and occupy the own branch name the reuse draws: the fixed clock makes
	// a fresh stamp sequence repeat it.
	mgr.now = func() time.Time { return time.UnixMilli(1_800_000_000_000) }
	mgr.stamps = &branchStampClock{}
	own := mgr.buildBranchName("alpha", "gt-next")
	mgr.stamps = &branchStampClock{}
	w.SetRef(t, mayorRig, "refs/heads/"+own, w.rev(t, mayorRig, "origin/main"))

	_, err := mgr.ReuseIdlePolecat("alpha", AddOptions{HookBead: "gt-next", ResumeBranch: resume})
	if err == nil {
		t.Fatal("the reuse succeeded with an own branch that cannot be created")
	}
	if msg := err.Error(); !strings.Contains(msg, own) || !strings.Contains(msg, resume) {
		t.Errorf("error names neither or only one of %q and %q: %v", own, resume, err)
	}
	if got := w.rev(t, mayorRig, "refs/heads/"+resume); got != resumeSHA {
		t.Errorf("refs/heads/%s = %s, want it left at %s", resume, got, resumeSHA)
	}
}

// symlinkedAlias returns a path to dir reached through a symlink, standing in
// for the logical path a caller holds where the filesystem reports a physical
// one (macOS /var vs /private/var).
func symlinkedAlias(t *testing.T, dir string) string {
	t.Helper()

	link := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatalf("symlinking an alias for %s: %v", dir, err)
	}
	return link
}
