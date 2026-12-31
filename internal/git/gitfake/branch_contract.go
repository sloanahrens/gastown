package gitfake

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/git"
)

// BranchRepo is Repo plus what a consumer that manages worktrees and
// branches needs (internal/polecat): worktree and branch lifecycle, remote
// listings, config, and the uncommitted-work and preservation verdicts.
// *git.Git satisfies it, and RunBranchContract pins the fake to it.
type BranchRepo interface {
	Repo
	git.IndexSkewClassifier

	TopLevel() (string, error)
	GitDir() (string, error)
	ConfigGet(key string) (string, error)
	ConfigSet(key, value string) error

	RefExists(ref string) (bool, error)
	FirstParentContains(commit, descendant string) (bool, error)
	Cherry(upstream, head string) (string, error)
	// MergeCommitsAhead counts a branch's merge commits beyond a base, which
	// Cherry omits: it lists non-merge commits only.
	MergeCommitsAhead(base, branch string) (int, error)
	CountCommitsBehind(ref string) (int, error)
	CurrentBranch() (string, error)
	ListBranches(pattern string) ([]string, error)
	MergedPolecatBranches(ref string) ([]git.LocalBranchTip, error)
	RemoteRefsContaining(sha string) ([]string, error)
	DeleteBranch(name string, force bool) error
	DeleteLocalBranchIfAt(branch, expectedHash string) error
	RemoteDefaultBranch() string

	Fetch(remote string) error
	FetchBranch(remote, branch string) error
	FetchBranchWithTimeout(remote, branch string, timeout time.Duration) error
	FetchPrune(remote string) error
	FetchPruneWithTimeout(remote string, timeout time.Duration) error
	Push(remote, branch string, force bool) error
	DeleteRemoteBranchIfAt(remote, branch, expectedHash string) error
	GC() error
	ListRemoteRefsWithHashes(remote, prefix string) ([]git.RemoteRef, error)
	ListRemoteRefsWithHashesTimeout(remote, prefix string, timeout time.Duration) ([]git.RemoteRef, error)

	Checkout(ref string) error
	CheckoutNewBranch(branch, startPoint string) error
	CheckoutResetBranch(branch, startPoint string) error
	CheckoutDetachForce(ref string) error
	CleanForce() error

	WorktreeAddFromRef(path, branch, startPoint string) error
	WorktreeAddExistingForce(path, branch string) error
	WorktreeMove(oldPath, newPath string) error
	WorktreeList() ([]git.Worktree, error)

	CheckUncommittedWork() (*git.UncommittedWorkStatus, error)
	CheckUncommittedWorkLocal() (*git.UncommittedWorkStatus, error)
	BranchPushedToRemote(localBranch, remote string) (bool, int, error)
	BranchPreservationStatus(localBranch, remote string, targets []string) (git.BranchPreservationStatus, error)
	BranchPreservationStatusLocal(localBranch, remote string, targets []string) (git.BranchPreservationStatus, error)
	BranchTargetStatus(localBranch, remote string, targets []string) (git.BranchPreservationStatus, error)
	RefPreservedByRef(head, ref string) (git.BranchPreservationStatus, error)
}

var (
	_ BranchRepo = (*git.Git)(nil)
	_ BranchRepo = (*handle)(nil)
)

// BranchEnv is Env plus the fixtures RunBranchContract needs: commits
// made from a checkout's files, stashes, and opening a bare repository by
// its git directory.
type BranchEnv interface {
	Env
	// CommitWorktree commits the checkout at dir as it is on disk onto its
	// HEAD and returns the commit's id.
	CommitWorktree(t testing.TB, dir, message string) string
	// Stash stashes the checkout at dir's tracked changes with message.
	Stash(t testing.TB, dir, message string)
	// OpenBranchRepo opens the repository or worktree at dir.
	OpenBranchRepo(dir string) BranchRepo
}

var _ BranchEnv = (*Fake)(nil)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// wtFixture is fixture plus the clone opened with the wider surface.
func newWtFixture(t *testing.T, env BranchEnv) (*fixture, BranchRepo) {
	t.Helper()
	fx := newFixture(t, env)
	return fx, env.OpenBranchRepo(fx.clone)
}

// RunBranchContract checks the BranchRepo behavior every implementation
// must share. A case that fails against *git.Git means the case is wrong;
// correct it to what git does, then make the fake copy it.
func RunBranchContract(t *testing.T, newEnv func(t *testing.T) BranchEnv) {
	t.Run("TopLevel and GitDir for a clone, a subdirectory and a linked worktree", func(t *testing.T) {
		t.Parallel()
		env := newEnv(t)
		fx, g := newWtFixture(t, env)
		top, err := g.TopLevel()
		if err != nil || !samePath(top, fx.clone) {
			t.Errorf("TopLevel = %q, %v; want %s", top, err, fx.clone)
		}
		sub := filepath.Join(fx.clone, "sub", "deeper")
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		if top, err := env.OpenBranchRepo(sub).TopLevel(); err != nil || !samePath(top, fx.clone) {
			t.Errorf("TopLevel from a subdirectory = %q, %v; want the enclosing %s", top, err, fx.clone)
		}
		if gd, err := g.GitDir(); err != nil || !samePath(gd, filepath.Join(fx.clone, ".git")) {
			t.Errorf("GitDir = %q, %v", gd, err)
		}
		wt := filepath.Join(fx.root, "linked")
		if err := g.WorktreeAddFromRef(wt, "linked-branch", "origin/main"); err != nil {
			t.Fatal(err)
		}
		lg := env.OpenBranchRepo(wt)
		if top, err := lg.TopLevel(); err != nil || !samePath(top, wt) {
			t.Errorf("linked TopLevel = %q, %v", top, err)
		}
		if gd, err := lg.GitDir(); err != nil || samePath(gd, filepath.Join(fx.clone, ".git")) {
			t.Errorf("linked GitDir = %q, %v; want its own directory", gd, err)
		} else if _, err := os.Stat(gd); err != nil {
			t.Errorf("linked GitDir %s does not exist: %v", gd, err)
		}
		if _, err := os.Stat(filepath.Join(wt, ".git")); err != nil {
			t.Errorf("linked worktree has no .git: %v", err)
		}
		if _, err := env.OpenWithDir(fx.origin, "").(BranchRepo).TopLevel(); err == nil {
			t.Error("TopLevel of a bare repository succeeded")
		}
		if _, err := env.OpenBranchRepo(t.TempDir()).TopLevel(); err == nil {
			t.Error("TopLevel outside a repository succeeded")
		}
	})

	t.Run("config set and get", func(t *testing.T) {
		t.Parallel()
		_, g := newWtFixture(t, newEnv(t))
		if v, err := g.ConfigGet("beads.role"); err != nil || v != "" {
			t.Errorf("unset key = %q, %v", v, err)
		}
		if err := g.ConfigSet("beads.role", "contributor"); err != nil {
			t.Fatal(err)
		}
		if v, _ := g.ConfigGet("beads.role"); v != "contributor" {
			t.Errorf("ConfigGet after set = %q", v)
		}
	})

	t.Run("UpdateRef creates a full ref and moves it", func(t *testing.T) {
		t.Parallel()
		fx, g := newWtFixture(t, newEnv(t))
		env := fx.env.(BranchEnv)
		ref := "refs/landed/gt-abc"
		if err := g.UpdateRef(ref, fx.base); err != nil {
			t.Fatalf("UpdateRef: %v", err)
		}
		if id, err := g.Rev(ref); err != nil || id != fx.base {
			t.Errorf("%s after UpdateRef = %s, %v; want %s", ref, id, err, fx.base)
		}
		writeFile(t, filepath.Join(fx.clone, "landed.txt"), "landed\n")
		later := env.CommitWorktree(t, fx.clone, "later")
		if err := g.UpdateRef(ref, later); err != nil {
			t.Fatalf("UpdateRef to a new commit: %v", err)
		}
		if id, err := g.Rev(ref); err != nil || id != later {
			t.Errorf("%s after the second UpdateRef = %s, %v; want %s", ref, id, err, later)
		}
		if err := g.UpdateRef(ref, "no-such-commit"); err == nil {
			t.Error("UpdateRef to an unknown commit succeeded")
		}
	})

	t.Run("a pushed refs/landed ref is listed, and a lease moves it", func(t *testing.T) {
		t.Parallel()
		fx, g := newWtFixture(t, newEnv(t))
		env := fx.env.(BranchEnv)
		ref := "refs/landed/gt-abc"
		if refs, err := g.ListRemoteRefsWithHashes("origin", ref); err != nil || len(refs) != 0 {
			t.Fatalf("before any push ListRemoteRefsWithHashes = %+v, %v", refs, err)
		}
		if err := g.Push("origin", fx.base+":"+ref, false); err != nil {
			t.Fatalf("Push of %s: %v", ref, err)
		}
		refs, err := g.ListRemoteRefsWithHashes("origin", ref)
		if err != nil || len(refs) != 1 || refs[0].Name != ref || refs[0].Hash != fx.base {
			t.Fatalf("ListRemoteRefsWithHashes = %+v, %v; want %s at %s", refs, err, ref, fx.base)
		}
		writeFile(t, filepath.Join(fx.clone, "landed.txt"), "landed\n")
		later := env.CommitWorktree(t, fx.clone, "later")
		if err := g.PushForceWithLease("origin", later+":"+ref, ref, later); err == nil {
			t.Error("PushForceWithLease with a stale lease moved the ref")
		}
		if err := g.PushForceWithLease("origin", later+":"+ref, ref, fx.base); err != nil {
			t.Fatalf("PushForceWithLease on a matching lease: %v", err)
		}
		refs, err = g.ListRemoteRefsWithHashes("origin", ref)
		if err != nil || len(refs) != 1 || refs[0].Hash != later {
			t.Errorf("after the lease push ListRemoteRefsWithHashes = %+v, %v; want %s", refs, err, later)
		}
	})

	t.Run("refs, branches and the default branch", func(t *testing.T) {
		t.Parallel()
		fx, g := newWtFixture(t, newEnv(t))
		for ref, want := range map[string]bool{
			"refs/remotes/origin/main": true, "origin/" + fixtureBranch: true, "main": true,
			"refs/heads/nope": false, "origin/nope": false,
		} {
			if got, err := g.RefExists(ref); err != nil || got != want {
				t.Errorf("RefExists(%s) = %v, %v; want %v", ref, got, err, want)
			}
		}
		if b, err := g.CurrentBranch(); err != nil || b != "main" {
			t.Errorf("CurrentBranch = %q, %v", b, err)
		}
		if d := g.RemoteDefaultBranch(); d != "main" {
			t.Errorf("RemoteDefaultBranch = %q", d)
		}
		for _, b := range []string{"polecat/a", "polecat/b", "other"} {
			if err := g.CheckoutNewBranch(b, "main"); err != nil {
				t.Fatal(err)
			}
		}
		if got, err := g.ListBranches("polecat/*"); err != nil || !reflect.DeepEqual(got, []string{"polecat/a", "polecat/b"}) {
			t.Errorf("ListBranches(polecat/*) = %v, %v", got, err)
		}
		if err := g.CheckoutNewBranch("other", "main"); err == nil {
			t.Error("CheckoutNewBranch over an existing branch succeeded")
		}
		if err := g.DeleteBranch("other", false); err == nil {
			t.Error("deleting the checked-out branch succeeded")
		}
		if err := g.Checkout("main"); err != nil {
			t.Fatal(err)
		}
		if err := g.DeleteBranch("other", false); err != nil {
			t.Errorf("deleting a merged branch: %v", err)
		}
		if err := g.CheckoutNewBranch("ahead", "main"); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(fx.clone, "ahead.txt"), "ahead\n")
		fx.env.(BranchEnv).CommitWorktree(t, fx.clone, "ahead")
		if err := g.Checkout("main"); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(fx.clone, "ahead.txt")); !os.IsNotExist(err) {
			t.Errorf("checking out main left ahead.txt: %v", err)
		}
		if err := g.DeleteBranch("ahead", false); err == nil {
			t.Error("deleting an unmerged branch without force succeeded")
		}
		if err := g.DeleteBranch("ahead", true); err != nil {
			t.Errorf("force-deleting an unmerged branch: %v", err)
		}
		if err := g.DeleteBranch("gone", true); err == nil {
			t.Error("deleting a missing branch succeeded")
		}
	})

	t.Run("merged polecat branches with no worktree checkout", func(t *testing.T) {
		t.Parallel()
		fx, g := newWtFixture(t, newEnv(t))
		env := fx.env.(BranchEnv)
		for _, b := range []string{"polecat/zeta", "polecat/alpha", "polecat/ahead"} {
			if err := g.CheckoutNewBranch(b, "main"); err != nil {
				t.Fatal(err)
			}
		}
		writeFile(t, filepath.Join(fx.clone, "ahead.txt"), "ahead\n")
		env.CommitWorktree(t, fx.clone, "ahead")
		if err := g.CheckoutNewBranch("other/x", "main"); err != nil {
			t.Fatal(err)
		}
		if err := g.Checkout("main"); err != nil {
			t.Fatal(err)
		}
		if err := g.WorktreeAddFromRef(filepath.Join(fx.root, "wts", "busy"), "polecat/busy", "main"); err != nil {
			t.Fatal(err)
		}
		want := []git.LocalBranchTip{{Name: "polecat/alpha", Tip: fx.base}, {Name: "polecat/zeta", Tip: fx.base}}
		if got, err := g.MergedPolecatBranches("refs/heads/main"); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("MergedPolecatBranches = %+v, %v; want %+v", got, err, want)
		}
		if got, err := g.MergedPolecatBranches("refs/heads/nosuch"); err == nil {
			t.Errorf("MergedPolecatBranches of a missing ref = %+v, want an error", got)
		}
		if got, err := env.OpenBranchRepo(t.TempDir()).MergedPolecatBranches("refs/heads/main"); err == nil {
			t.Errorf("MergedPolecatBranches outside a repository = %+v, want an error", got)
		}
	})

	t.Run("fetch, push and remote listings", func(t *testing.T) {
		t.Parallel()
		fx, g := newWtFixture(t, newEnv(t))
		env := fx.env.(BranchEnv)
		later := env.Commit(t, fx.origin, "polecat/x", "x", map[string]string{"x.txt": "x\n"})
		if err := g.FetchBranch("origin", "polecat/x"); err != nil {
			t.Fatal(err)
		}
		if id, _ := g.Rev("origin/polecat/x"); id != later {
			t.Errorf("after FetchBranch origin/polecat/x = %s, want %s", id, later)
		}
		if err := g.FetchBranch("origin", "gone"); err == nil {
			t.Error("FetchBranch of a missing branch succeeded")
		}
		moved := env.Commit(t, fx.origin, "main", "main moves", map[string]string{"m.txt": "m\n"})
		if err := g.Fetch("origin"); err != nil {
			t.Fatal(err)
		}
		if id, _ := g.Rev("origin/main"); id != moved {
			t.Errorf("after Fetch origin/main = %s, want %s", id, moved)
		}
		refs, err := g.ListRemoteRefsWithHashes("origin", "refs/heads/polecat/")
		if err != nil || len(refs) != 1 || refs[0].Name != "refs/heads/polecat/x" || refs[0].Hash != later {
			t.Errorf("ListRemoteRefsWithHashes = %+v, %v", refs, err)
		}
		if err := g.CheckoutNewBranch("polecat/y", "origin/main"); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(fx.clone, "y.txt"), "y\n")
		y := env.CommitWorktree(t, fx.clone, "y")
		if err := g.Push("origin", "polecat/y", false); err != nil {
			t.Fatalf("Push: %v", err)
		}
		if tip, _ := g.PushRemoteBranchTip("origin", "polecat/y"); tip != y {
			t.Errorf("remote polecat/y = %s, want %s", tip, y)
		}
		if id, _ := g.Rev("origin/polecat/y"); id != y {
			t.Errorf("push did not update origin/polecat/y: %s", id)
		}
		if err := g.CheckoutResetBranch("polecat/y", "origin/main"); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(fx.clone, "z.txt"), "z\n")
		env.CommitWorktree(t, fx.clone, "z")
		if err := g.Push("origin", "polecat/y", false); err == nil {
			t.Error("a non-fast-forward push without force succeeded")
		}
		if err := g.Push("origin", "polecat/y", true); err != nil {
			t.Errorf("forced push: %v", err)
		}
	})

	t.Run("remote branches containing a commit", func(t *testing.T) {
		t.Parallel()
		env := newEnv(t)
		fx, g := newWtFixture(t, env)
		if got, err := g.RemoteRefsContaining("HEAD"); err != nil || !reflect.DeepEqual(got, []string{"origin/" + fixtureBranch, "origin/main"}) {
			t.Errorf("RemoteRefsContaining(HEAD) = %v, %v; want origin/%s and origin/main", got, err, fixtureBranch)
		}
		if got, err := g.RemoteRefsContaining(fx.head); err != nil || !reflect.DeepEqual(got, []string{"origin/" + fixtureBranch}) {
			t.Errorf("RemoteRefsContaining(remote tip) = %v, %v; want [origin/%s]", got, err, fixtureBranch)
		}
		if err := g.CheckoutNewBranch("local-only", "main"); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(fx.clone, "local.txt"), "local\n")
		local := fx.env.(BranchEnv).CommitWorktree(t, fx.clone, "local only")
		if got, err := g.RemoteRefsContaining(local); err != nil || len(got) != 0 {
			t.Errorf("RemoteRefsContaining(unpushed commit) = %v, %v; want none", got, err)
		}
		if err := g.Push("origin", "local-only", false); err != nil {
			t.Fatalf("Push: %v", err)
		}
		if got, err := g.RemoteRefsContaining(local); err != nil || !reflect.DeepEqual(got, []string{"origin/local-only"}) {
			t.Errorf("RemoteRefsContaining(pushed commit) = %v, %v; want [origin/local-only]", got, err)
		}
		for _, rev := range []string{"", "no-such-revision"} {
			if got, err := g.RemoteRefsContaining(rev); err == nil {
				t.Errorf("RemoteRefsContaining(%q) = %v, want an error", rev, got)
			}
		}
		if got, err := env.OpenBranchRepo(t.TempDir()).RemoteRefsContaining(fx.head); err == nil {
			t.Errorf("RemoteRefsContaining outside a repository = %v, want an error", got)
		}
	})

	t.Run("lease-guarded remote delete, fetch --prune and gc", func(t *testing.T) {
		t.Parallel()
		fx, g := newWtFixture(t, newEnv(t))
		if _, err := g.Rev("origin/" + fixtureBranch); err != nil {
			t.Fatalf("clone has no origin/%s: %v", fixtureBranch, err)
		}
		if err := g.DeleteRemoteBranchIfAt("origin", fixtureBranch, fx.base); err == nil {
			t.Error("delete with a stale lease succeeded")
		}
		if err := g.DeleteRemoteBranchIfAt("origin", fixtureBranch, fx.head); err != nil {
			t.Fatalf("delete at the remote's tip: %v", err)
		}
		if tip, _ := g.PushRemoteBranchTip("origin", fixtureBranch); tip != "" {
			t.Errorf("remote %s still at %s after delete", fixtureBranch, tip)
		}
		if ok, _ := g.RefExists("refs/remotes/origin/" + fixtureBranch); ok {
			t.Error("delete left the remote-tracking ref")
		}

		env := fx.env.(BranchEnv)
		gone := env.Commit(t, fx.origin, "gone", "gone", map[string]string{"g.txt": "g\n"})
		if err := g.Fetch("origin"); err != nil {
			t.Fatal(err)
		}
		if id, _ := g.Rev("origin/gone"); id != gone {
			t.Fatalf("origin/gone = %s, want %s", id, gone)
		}
		other := filepath.Join(fx.root, "other")
		env.Clone(t, fx.origin, other)
		if err := env.OpenBranchRepo(other).DeleteRemoteBranchIfAt("origin", "gone", gone); err != nil {
			t.Fatal(err)
		}
		if err := g.FetchPrune("origin"); err != nil {
			t.Fatal(err)
		}
		if ok, _ := g.RefExists("refs/remotes/origin/gone"); ok {
			t.Error("FetchPrune kept a ref the remote no longer has")
		}
		if ok, _ := g.RefExists("refs/remotes/origin/main"); !ok {
			t.Error("FetchPrune dropped origin/main")
		}
		if err := g.GC(); err != nil {
			t.Errorf("GC: %v", err)
		}
		if err := env.OpenBranchRepo(fx.root).GC(); err == nil {
			t.Error("GC outside a repository succeeded")
		}
	})

	t.Run("lease-guarded local delete takes the branch's old value", func(t *testing.T) {
		t.Parallel()
		fx, g := newWtFixture(t, newEnv(t))
		if err := g.CheckoutNewBranch("at-head", "main"); err != nil {
			t.Fatal(err)
		}
		if err := g.DeleteLocalBranchIfAt("at-head", fx.head); err == nil {
			t.Error("deleting a branch at another commit succeeded")
		}
		if ok, _ := g.RefExists("refs/heads/at-head"); !ok {
			t.Error("the refused delete took the branch anyway")
		}
		if err := g.DeleteLocalBranchIfAt("at-head", fx.base); err != nil {
			t.Errorf("deleting a branch at its own tip: %v", err)
		}
		if ok, _ := g.RefExists("refs/heads/at-head"); ok {
			t.Error("the branch deleted at its own tip is still there")
		}
		if err := g.DeleteLocalBranchIfAt("gone", fx.base); err == nil {
			t.Error("deleting a branch the repository lacks succeeded")
		}
	})

	t.Run("worktrees: add from a ref, add existing, list, move, remove", func(t *testing.T) {
		t.Parallel()
		fx, g := newWtFixture(t, newEnv(t))
		a := filepath.Join(fx.root, "wts", "a")
		if err := g.WorktreeAddFromRef(a, "polecat/a", "origin/main"); err != nil {
			t.Fatal(err)
		}
		if err := g.WorktreeAddFromRef(filepath.Join(fx.root, "wts", "a2"), "polecat/a", "origin/main"); err == nil {
			t.Error("adding a worktree on an existing branch name with -b succeeded")
		}
		if got := readFile(t, filepath.Join(a, "a.txt")); got != "one\ntwo\nthree\n" {
			t.Errorf("a.txt = %q", got)
		}
		b := filepath.Join(fx.root, "wts", "b")
		if err := g.WorktreeAddExistingForce(b, "polecat/a"); err != nil {
			t.Fatalf("WorktreeAddExistingForce on a held branch: %v", err)
		}
		list, err := g.WorktreeList()
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, w := range list {
			got[resolved(w.Path)] = w.Branch
		}
		want := map[string]string{resolved(fx.clone): "main", resolved(a): "polecat/a", resolved(b): "polecat/a"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("WorktreeList = %v, want %v", got, want)
		}
		c := filepath.Join(fx.root, "wts", "c")
		if err := g.WorktreeMove(b, c); err != nil {
			t.Fatalf("WorktreeMove: %v", err)
		}
		if b, err := fx.env.(BranchEnv).OpenBranchRepo(c).CurrentBranch(); err != nil || b != "polecat/a" {
			t.Errorf("moved worktree branch = %q, %v", b, err)
		}
		if err := g.WorktreeRemove(c, true); err != nil {
			t.Fatal(err)
		}
		list, _ = g.WorktreeList()
		if len(list) != 2 {
			t.Errorf("after remove WorktreeList = %+v", list)
		}
		bare := fx.env.OpenWithDir(fx.origin, "").(BranchRepo)
		d := filepath.Join(fx.root, "wts", "d")
		if err := bare.WorktreeAddFromRef(d, "polecat/d", "main"); err != nil {
			t.Fatalf("worktree from a bare repository: %v", err)
		}
		if b, _ := fx.env.(BranchEnv).OpenBranchRepo(d).CurrentBranch(); b != "polecat/d" {
			t.Errorf("bare repo's worktree branch = %q", b)
		}
	})

	t.Run("checkout, reset and clean keep untracked files as git does", func(t *testing.T) {
		t.Parallel()
		fx, g := newWtFixture(t, newEnv(t))
		writeFile(t, filepath.Join(fx.clone, ".gitignore"), "ignored.txt\n")
		fx.env.(BranchEnv).CommitWorktree(t, fx.clone, "ignore")
		// info/exclude in the common git dir ignores like .gitignore does.
		writeFile(t, filepath.Join(fx.clone, ".git", "info", "exclude"), ".runtime/\n")
		writeFile(t, filepath.Join(fx.clone, ".runtime", "state"), "x\n")
		writeFile(t, filepath.Join(fx.clone, "a.txt"), "edited\n")
		writeFile(t, filepath.Join(fx.clone, "untracked.txt"), "u\n")
		writeFile(t, filepath.Join(fx.clone, "newdir", "n.txt"), "n\n")
		writeFile(t, filepath.Join(fx.clone, "ignored.txt"), "i\n")
		st, err := g.CheckUncommittedWork()
		if err != nil {
			t.Fatal(err)
		}
		if !st.HasUncommittedChanges || !reflect.DeepEqual(st.ModifiedFiles, []string{"a.txt"}) || !reflect.DeepEqual(sorted(st.UntrackedFiles), []string{"newdir/n.txt", "untracked.txt"}) {
			t.Errorf("status: changes=%v modified=%q untracked=%q", st.HasUncommittedChanges, st.ModifiedFiles, st.UntrackedFiles)
		}
		if err := g.ResetHard("HEAD"); err != nil {
			t.Fatal(err)
		}
		if got := readFile(t, filepath.Join(fx.clone, "a.txt")); got != "one\ntwo\nthree\n" {
			t.Errorf("a.txt after reset = %q", got)
		}
		if _, err := os.Stat(filepath.Join(fx.clone, "untracked.txt")); err != nil {
			t.Errorf("reset --hard removed an untracked file: %v", err)
		}
		if err := g.CleanForce(); err != nil {
			t.Fatal(err)
		}
		for p, want := range map[string]bool{"untracked.txt": false, "newdir": false, "ignored.txt": true} {
			_, err := os.Stat(filepath.Join(fx.clone, p))
			if (err == nil) != want {
				t.Errorf("after clean, %s exists = %v, want %v", p, err == nil, want)
			}
		}
		if st, _ := g.CheckUncommittedWork(); st.HasUncommittedChanges {
			t.Errorf("status after reset and clean = %+v", st)
		}
		// A switch that would overwrite a local edit is refused, and leaves
		// the checkout where it was.
		writeFile(t, filepath.Join(fx.clone, "b.txt"), "local edit\n")
		if err := g.CheckoutNewBranch("from-head", fx.head); err == nil {
			t.Error("checkout over an untracked file the target tracks succeeded")
		}
		if b, _ := g.CurrentBranch(); b != "main" {
			t.Errorf("refused checkout moved HEAD to %q", b)
		}
		if err := os.Remove(filepath.Join(fx.clone, "b.txt")); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(fx.clone, "a.txt"), "dirty\n")
		env := fx.env.(BranchEnv)
		env.Commit(t, fx.origin, "main", "change a", map[string]string{"a.txt": "changed upstream\n"})
		if err := g.Fetch("origin"); err != nil {
			t.Fatal(err)
		}
		if err := g.CheckoutNewBranch("upstream-a", "origin/main"); err == nil {
			t.Error("checkout over a locally edited file the switch changes succeeded")
		}
		if err := g.CheckoutNewBranch("keeps-edit", "HEAD"); err != nil {
			t.Errorf("a switch that leaves the edited file alone was refused: %v", err)
		}
		if got := readFile(t, filepath.Join(fx.clone, "a.txt")); got != "dirty\n" {
			t.Errorf("the local edit did not survive the switch: %q", got)
		}
		if err := g.CheckoutDetachForce(fx.head); err != nil {
			t.Fatal(err)
		}
		if b, _ := g.CurrentBranch(); b != "HEAD" {
			t.Errorf("CurrentBranch detached = %q", b)
		}
		if got := readFile(t, filepath.Join(fx.clone, "b.txt")); got != "work\n" {
			t.Errorf("b.txt at the detached head = %q", got)
		}
	})

	t.Run("stashes count on their own branch", func(t *testing.T) {
		t.Parallel()
		fx, g := newWtFixture(t, newEnv(t))
		env := fx.env.(BranchEnv)
		writeFile(t, filepath.Join(fx.clone, "a.txt"), "stash me\n")
		env.Stash(t, fx.clone, "on main")
		if got := readFile(t, filepath.Join(fx.clone, "a.txt")); got != "one\ntwo\nthree\n" {
			t.Errorf("a.txt after stash = %q", got)
		}
		if st, _ := g.CheckUncommittedWork(); st.StashCount != 1 || st.HasUncommittedChanges {
			t.Errorf("status on main = %+v", st)
		}
		if err := g.CheckoutNewBranch("elsewhere", "main"); err != nil {
			t.Fatal(err)
		}
		if st, _ := g.CheckUncommittedWork(); st.StashCount != 0 {
			t.Errorf("another branch counts main's stash: %+v", st)
		}
	})

	t.Run("history queries: Cherry, FirstParentContains, CountCommitsBehind", func(t *testing.T) {
		t.Parallel()
		fx, g := newWtFixture(t, newEnv(t))
		env := fx.env.(BranchEnv)
		replay := env.Commit(t, fx.origin, "main", "replay b", map[string]string{"b.txt": "work\n"})
		extra := env.Commit(t, fx.origin, fixtureBranch, "extra", map[string]string{"e.txt": "e\n"})
		if err := g.Fetch("origin"); err != nil {
			t.Fatal(err)
		}
		out, err := g.Cherry("origin/main", "origin/"+fixtureBranch)
		if err != nil || out != "- "+fx.head+"\n+ "+extra {
			t.Errorf("Cherry = %q, %v", out, err)
		}
		if ok, err := g.FirstParentContains(fx.base, replay); err != nil || !ok {
			t.Errorf("FirstParentContains(base, main) = %v, %v", ok, err)
		}
		if ok, _ := g.FirstParentContains(fx.head, replay); ok {
			t.Error("the branch head is on main's first-parent line")
		}
		if !g.CommitLandedOnTarget("origin", "main", fx.head) {
			t.Error("the branch head's patch is replay's on main; want landed")
		}
		if g.CommitLandedOnTarget("origin", "main", extra) {
			t.Error("the branch's extra commit is not on main; want not landed")
		}
		if n, err := g.CountCommitsBehind("origin/main"); err != nil || n != 1 {
			t.Errorf("CountCommitsBehind = %d, %v; want 1", n, err)
		}

		// A merge commit is the one thing Cherry cannot list, so the count
		// reads the range rather than the patch marks: none here, then one,
		// then two.
		if n, err := g.MergeCommitsAhead("origin/main", "origin/"+fixtureBranch); err != nil || n != 0 {
			t.Errorf("MergeCommitsAhead of a branch with no merge = %d, %v; want 0", n, err)
		}
		if _, err := g.MergeCommitsAhead("origin/main", "no-such-branch"); err == nil {
			t.Error("MergeCommitsAhead of an unknown branch succeeded")
		}
		for _, merge := range []struct{ branch, file string }{
			{branch: "mergework", file: "m.txt"},
			{branch: "mergework2", file: "n.txt"},
		} {
			if err := g.CheckoutNewBranch(merge.branch, "origin/"+fixtureBranch); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(fx.clone, merge.file), merge.branch+"\n")
			env.CommitWorktree(t, fx.clone, merge.branch+": keep")
			if err := g.Checkout("main"); err != nil {
				t.Fatal(err)
			}
			if err := g.MergeNoFF(merge.branch, "merge "+merge.branch); err != nil {
				t.Fatal(err)
			}
		}
		if n, err := g.MergeCommitsAhead("origin/main", "main"); err != nil || n != 2 {
			t.Errorf("MergeCommitsAhead after two merges = %d, %v; want 2", n, err)
		}
	})

	t.Run("preservation verdicts", func(t *testing.T) {
		t.Parallel()
		fx, g := newWtFixture(t, newEnv(t))
		env := fx.env.(BranchEnv)
		wtPath := filepath.Join(fx.root, "pc")
		if err := g.WorktreeAddFromRef(wtPath, "polecat/p", "origin/main"); err != nil {
			t.Fatal(err)
		}
		pc := env.OpenBranchRepo(wtPath)
		writeFile(t, filepath.Join(wtPath, "p.txt"), "p\n")
		env.CommitWorktree(t, wtPath, "p work")

		st, err := pc.CheckUncommittedWork()
		if err != nil || st.UnpushedCommits != 1 || st.HasUncommittedChanges {
			t.Errorf("unpushed work: %+v, %v", st, err)
		}
		if ok, n, err := pc.BranchPushedToRemote("polecat/p", "origin"); err != nil || ok || n != 1 {
			t.Errorf("BranchPushedToRemote before push = %v %d %v", ok, n, err)
		}
		if err := pc.Push("origin", "polecat/p", false); err != nil {
			t.Fatal(err)
		}
		if ok, _, err := pc.BranchPushedToRemote("polecat/p", "origin"); err != nil || !ok {
			t.Errorf("BranchPushedToRemote after push = %v %v", ok, err)
		}
		if st, _ := pc.CheckUncommittedWork(); st.UnpushedCommits != 0 {
			t.Errorf("pushed work still unpushed: %+v", st)
		}
		// Target status ignores the pushed branch: the work is not on main.
		ts, err := pc.BranchTargetStatus("polecat/p", "origin", []string{"main"})
		if err != nil || ts.Preserved || ts.UnpreservedPatchCount != 1 {
			t.Errorf("BranchTargetStatus against main = %+v, %v", ts, err)
		}
		// Squash-landing the change on main preserves it by patch.
		env.Commit(t, fx.origin, "main", "squash p", map[string]string{"p.txt": "p\n"})
		if err := pc.Fetch("origin"); err != nil {
			t.Fatal(err)
		}
		ts, err = pc.BranchTargetStatus("polecat/p", "origin", []string{"main"})
		if err != nil || !ts.Preserved {
			t.Errorf("BranchTargetStatus after the squash = %+v, %v", ts, err)
		}
		rp, err := pc.RefPreservedByRef("HEAD", "origin/main")
		if err != nil || !rp.Preserved {
			t.Errorf("RefPreservedByRef = %+v, %v", rp, err)
		}
		if rp, _ := pc.RefPreservedByRef("origin/"+fixtureBranch, "origin/main"); rp.Preserved {
			t.Errorf("the unlanded branch reads preserved: %+v", rp)
		}
		// A detached HEAD at a pushed branch tip is in custody.
		if err := pc.CheckoutDetachForce("origin/polecat/p"); err != nil {
			t.Fatal(err)
		}
		bp, err := pc.BranchPreservationStatus("", "origin", nil)
		if err != nil || !bp.Preserved {
			t.Errorf("detached at a pushed tip = %+v, %v", bp, err)
		}
		if lbp, err := pc.BranchPreservationStatusLocal("", "origin", nil); err != nil || !lbp.Preserved {
			t.Errorf("local: detached at a pushed tip = %+v, %v", lbp, err)
		}
		if ls, err := pc.CheckUncommittedWorkLocal(); err != nil || ls.UnpushedCommits != 0 {
			t.Errorf("CheckUncommittedWorkLocal = %+v, %v", ls, err)
		}
		if skew := pc.ClassifyIndexSkew(nil); len(skew) != 0 {
			t.Errorf("ClassifyIndexSkew(nil) = %v", skew)
		}
	})

	t.Run("live preservation refreshes the remote default branch before judging it", func(t *testing.T) {
		t.Parallel()
		fx, g := newWtFixture(t, newEnv(t))
		env := fx.env.(BranchEnv)
		// A seat's branch, with work the remote has never seen.
		if err := g.CheckoutNewBranch("polecat/refresh", "origin/main"); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(fx.clone, "r.txt"), "r\n")
		env.CommitWorktree(t, fx.clone, "seat work")

		// The remote lands that work on main as a squash, and nothing tells
		// this clone: its origin/main still points at the pre-landing tip,
		// while the remote's main has moved. This is what a landing that runs
		// on the remote (a Forgejo merge) leaves behind.
		env.Commit(t, fx.origin, "main", "squash the seat", map[string]string{"r.txt": "r\n"})

		// The local level stays offline, so it still reads the stale
		// origin/main and calls the landed work unpushed — measured before the
		// live probe, which refreshes the shared ref the local probe reads.
		if st, err := g.CheckUncommittedWorkLocal(); err != nil || st.UnpushedCommits != 1 {
			t.Errorf("local check after the landing = %+v, %v; want the stale main's one unpushed commit", st, err)
		}
		if st, err := g.CheckUncommittedWork(); err != nil || st.UnpushedCommits != 0 {
			t.Errorf("live check after the landing = %+v, %v; want nothing unpushed", st, err)
		}

		// Work that is on no remote branch and not in the remote's main is
		// still flagged: the refresh must not launder unpushed commits.
		writeFile(t, filepath.Join(fx.clone, "only-local.txt"), "l\n")
		env.CommitWorktree(t, fx.clone, "local only")
		if st, err := g.CheckUncommittedWork(); err != nil || st.UnpushedCommits == 0 {
			t.Errorf("live check of local-only work = %+v, %v; want it flagged", st, err)
		}
	})

	t.Run("a comparison nothing can judge is unjudgeable, not preserved", func(t *testing.T) {
		t.Parallel()
		fx, g := newWtFixture(t, newEnv(t))
		env := fx.env.(BranchEnv)
		// The remote's polecat/x has a tip this clone never fetched. The
		// exact-branch arm names that tip as the comparison, and nothing can
		// judge it.
		env.Commit(t, fx.origin, "polecat/x", "elsewhere", map[string]string{"e.txt": "e\n"})
		// Start from a commit, not origin/main: a remote-tracking start point
		// makes the branch track main, and the upstream then judges it.
		if err := g.CheckoutNewBranch("polecat/x", fx.base); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(fx.clone, "x.txt"), "x\n")
		env.CommitWorktree(t, fx.clone, "local only")

		st, err := g.BranchPreservationStatus("polecat/x", "origin", nil)
		if !errors.Is(err, git.ErrComparisonUnjudgeable) || st.Preserved {
			t.Errorf("unjudged exact tip = %+v, %v; want ErrComparisonUnjudgeable and no verdict", st, err)
		}

		// A caller that does not use the count still needs the worktree facts,
		// which come back beside the error.
		if s, err := g.CheckUncommittedWork(); !errors.Is(err, git.ErrComparisonUnjudgeable) || s == nil {
			t.Errorf("unjudged CheckUncommittedWork = %+v, %v; want the status read so far beside ErrComparisonUnjudgeable", s, err)
		}

		// BranchPushedToRemote reads the same comparison, so it reports the same
		// error and no count: a zero count here would read as nothing unpushed.
		if ok, n, err := g.BranchPushedToRemote("polecat/x", "origin"); !errors.Is(err, git.ErrComparisonUnjudgeable) || ok || n != 0 {
			t.Errorf("unjudged BranchPushedToRemote = %v %d %v; want ErrComparisonUnjudgeable and no verdict", ok, n, err)
		}

		// Once the clone fetches the tip, the same comparison can be judged.
		if err := g.Fetch("origin"); err != nil {
			t.Fatal(err)
		}
		st, err = g.BranchPreservationStatus("polecat/x", "origin", nil)
		if err != nil || st.Preserved || st.UnpreservedPatchCount == 0 || st.ComparisonBase != "origin/polecat/x" {
			t.Errorf("judged exact tip = %+v, %v; want unpreserved work against origin/polecat/x", st, err)
		}
	})

	t.Run("AddedLinesBetween counts an exact move and a lock file as no added line", func(t *testing.T) {
		t.Parallel()
		fx, g := newWtFixture(t, newEnv(t))
		env := fx.env.(BranchEnv)
		if err := os.Remove(filepath.Join(fx.clone, "a.txt")); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(fx.clone, "moved.txt"), "one\ntwo\nthree\n")
		writeFile(t, filepath.Join(fx.clone, "go.sum"), "example.com/mod v1.0.0 h1:abc\n")
		writeFile(t, filepath.Join(fx.clone, "new.txt"), "fresh\n")
		next := env.CommitWorktree(t, fx.clone, "move a.txt and add two files")
		got, err := g.AddedLinesBetween(fx.base, next)
		if err != nil {
			t.Fatalf("AddedLinesBetween: %v", err)
		}
		if got != 1 {
			t.Errorf("AddedLinesBetween = %d, want 1: a lock file and an exact move add no line", got)
		}
		if _, err := g.AddedLinesBetween("no-such-rev", next); err == nil {
			t.Error("AddedLinesBetween(no-such-rev, next) succeeded; want an unknown revision error")
		}
		env.Commit(t, fx.clone, "orphan", "orphan", map[string]string{"o.txt": "o\n"})
		if _, err := g.AddedLinesBetween(fx.base, "refs/heads/orphan"); err == nil {
			t.Error("AddedLinesBetween(fx.base, refs/heads/orphan) succeeded; want a no merge base error")
		}
	})
}

func samePath(a, b string) bool { return resolved(a) == resolved(b) }

func resolved(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

func sorted(s []string) []string {
	out := append([]string(nil), s...)
	sort.Strings(out)
	return out
}
