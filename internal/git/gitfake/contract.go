package gitfake

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/git"
)

// Env builds the contract's fixtures and opens the implementation under
// test. *Fake is one; the integration tier builds the same fixtures with git
// commands and opens *git.Git.
type Env interface {
	// InitBare makes an empty bare repository at dir with HEAD on main.
	InitBare(t testing.TB, dir string)
	// Commit makes a commit in the repository at dir on branch whose parent
	// is the branch's tip (none when the branch is new) and whose tree is
	// the parent's with files written over it, and returns its id.
	Commit(t testing.TB, dir, branch, message string, files map[string]string) string
	// SetRef points ref (a full ref name) at id in the repository at dir.
	SetRef(t testing.TB, dir, ref, id string)
	// SetHead points HEAD of the repository at dir at branch, which need not
	// exist yet, as git symbolic-ref HEAD does.
	SetHead(t testing.TB, dir, branch string)
	// Clone clones the repository at src to a non-bare repository at dest,
	// with src as origin.
	Clone(t testing.TB, src, dest string)
	// Open returns the implementation under test for the repository or
	// worktree at dir, as git.NewGit(dir).
	Open(dir string) Repo
	// OpenWithDir is Open for git.NewGitWithDir(gitDir, workDir), the way
	// a bare repository is opened.
	OpenWithDir(gitDir, workDir string) Repo
}

var _ Env = (*Fake)(nil)

// fixture is an origin with main (a.txt) and a branch that adds b.txt,
// cloned to a working clone whose origin is it.
type fixture struct {
	env    Env
	origin string
	clone  string
	root   string
	base   string // main
	head   string // the branch
}

const fixtureBranch = "feature"

func newFixture(t *testing.T, env Env) *fixture {
	t.Helper()
	root := t.TempDir()
	fx := &fixture{env: env, origin: filepath.Join(root, "origin.git"), clone: filepath.Join(root, "clone"), root: root}
	env.InitBare(t, fx.origin)
	fx.base = env.Commit(t, fx.origin, "main", "main: seed", map[string]string{"a.txt": "one\ntwo\nthree\n"})
	env.SetRef(t, fx.origin, "refs/heads/"+fixtureBranch, fx.base)
	fx.head = env.Commit(t, fx.origin, fixtureBranch, "feat: add b\n\nThe body says why.", map[string]string{"b.txt": "work\n"})
	env.Clone(t, fx.origin, fx.clone)
	return fx
}

// fetch fetches branch from origin into refs/remotes/origin/<branch>.
func (fx *fixture) fetch(t *testing.T, g Repo, branch string) {
	t.Helper()
	if err := g.FetchRefspecWithTimeout("origin", "+refs/heads/"+branch+":refs/remotes/origin/"+branch, time.Minute); err != nil {
		t.Fatalf("fetch %s: %v", branch, err)
	}
}

// worktree adds a detached worktree of the clone at rev and opens it.
func (fx *fixture) worktree(t *testing.T, rev string) (string, Repo) {
	t.Helper()
	dir := filepath.Join(fx.root, "wt-"+strings.ReplaceAll(t.Name(), "/", "-"))
	if err := fx.env.Open(fx.clone).WorktreeAddDetached(dir, rev); err != nil {
		t.Fatalf("WorktreeAddDetached: %v", err)
	}
	return dir, fx.env.Open(dir)
}

// sameDir reports whether a and b name the same directory, symlinks
// resolved (a temporary directory can sit behind one).
func sameDir(t *testing.T, a, b string) bool {
	t.Helper()
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && ra == rb
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

// RunRepoContract checks the behavior every Repo implementation must share.
// A case that fails against *git.Git means the case is wrong; correct it to
// what git does, then make the fake copy it.
func RunRepoContract(t *testing.T, newEnv func(t *testing.T) Env) {
	t.Run("Rev resolves branches, remote-tracking refs, ids and HEAD", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t, newEnv(t))
		g := fx.env.Open(fx.clone)
		if id, err := g.Rev("HEAD"); err != nil || id != fx.base {
			t.Errorf("Rev(HEAD) = %q, %v; want main %s", id, err, fx.base)
		}
		if id, err := g.Rev("origin/main"); err != nil || id != fx.base {
			t.Errorf("Rev(origin/main) = %q, %v; want %s", id, err, fx.base)
		}
		if id, err := g.Rev("main"); err != nil || id != fx.base {
			t.Errorf("Rev(main) = %q, %v; want %s", id, err, fx.base)
		}
		if id, err := g.Rev(fx.head + "^{commit}"); err != nil || id != fx.head {
			t.Errorf("Rev(head^{commit}) = %q, %v; the clone fetched every branch", id, err)
		}
		// rev-parse echoes a full id without looking it up; ^{commit} checks it.
		unknown := strings.Repeat("1", 40)
		if id, err := g.Rev(unknown); err != nil || id != unknown {
			t.Errorf("Rev(unknown full id) = %q, %v; want it echoed", id, err)
		}
		for _, bad := range []string{"no-such-branch", strings.Repeat("1", 40) + "^{commit}"} {
			if id, err := g.Rev(bad); err == nil || id != "" {
				t.Errorf("Rev(%q) = %q, %v; want an error", bad, id, err)
			}
		}
		if _, err := fx.env.Open(t.TempDir()).Rev("HEAD"); err == nil {
			t.Error("Rev outside a repository succeeded")
		}
	})

	t.Run("fetch creates and force-updates remote-tracking refs, and fails on a missing ref", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t, newEnv(t))
		g := fx.env.Open(fx.clone)
		later := fx.env.Commit(t, fx.origin, "later", "later", map[string]string{"c.txt": "c\n"})
		if _, err := g.Rev(later + "^{commit}"); err == nil {
			t.Fatal("a commit the clone never fetched resolves")
		}
		fx.fetch(t, g, "later")
		if id, err := g.Rev("origin/later"); err != nil || id != later {
			t.Errorf("after fetch, origin/later = %q, %v; want %s", id, err, later)
		}
		// A rewritten branch: + forces the non-fast-forward update.
		fx.env.SetRef(t, fx.origin, "refs/heads/later", fx.base)
		rewritten := fx.env.Commit(t, fx.origin, "later", "rewritten", map[string]string{"d.txt": "d\n"})
		fx.fetch(t, g, "later")
		if id, _ := g.Rev("origin/later"); id != rewritten {
			t.Errorf("forced fetch left origin/later at %s, want %s", id, rewritten)
		}
		if err := g.FetchRefspecWithTimeout("origin", "+refs/heads/gone:refs/remotes/origin/gone", time.Minute); err == nil {
			t.Error("fetching a missing branch succeeded")
		}
		if err := g.FetchRefspecWithTimeout("nowhere", "+refs/heads/main:refs/remotes/nowhere/main", time.Minute); err == nil {
			t.Error("fetching from a missing remote succeeded")
		}
	})

	t.Run("FetchRefWithoutTracking copies the objects and writes no remote-tracking ref", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t, newEnv(t))
		g := fx.env.Open(fx.clone)
		later := fx.env.Commit(t, fx.origin, "later", "later", map[string]string{"c.txt": "c\n"})
		if err := g.FetchRefWithoutTracking("origin", "refs/heads/later", time.Minute); err != nil {
			t.Fatalf("FetchRefWithoutTracking: %v", err)
		}
		if id, err := g.Rev(later + "^{commit}"); err != nil || id != later {
			t.Errorf("after the fetch, Rev(%s) = %q, %v; want the fetched commit", later, id, err)
		}
		// The clone maps refs/heads/* to refs/remotes/origin/*, so a fetch without
		// --refmap= would write this ref.
		if id, err := g.Rev("origin/later"); err == nil {
			t.Errorf("FetchRefWithoutTracking wrote origin/later = %s; want no tracking ref", id)
		}
	})

	t.Run("IsAncestor", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t, newEnv(t))
		g := fx.env.Open(fx.clone)
		for _, c := range []struct {
			a, d string
			want bool
		}{{fx.base, fx.head, true}, {fx.head, fx.base, false}, {fx.head, fx.head, true}} {
			if got, err := g.IsAncestor(c.a, c.d); err != nil || got != c.want {
				t.Errorf("IsAncestor(%s, %s) = %v, %v; want %v", c.a, c.d, got, err, c.want)
			}
		}
		if _, err := g.IsAncestor(strings.Repeat("1", 40), fx.head); err == nil {
			t.Error("IsAncestor of an unknown commit succeeded")
		}
	})

	t.Run("HasObject holds the commits and reports a missing one as false", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t, newEnv(t))
		g := fx.env.Open(fx.clone)
		for _, id := range []string{fx.base, fx.head} {
			if ok, err := g.HasObject(id); err != nil || !ok {
				t.Errorf("HasObject(%s) = %v, %v; want true, nil", id, ok, err)
			}
		}
		if ok, err := g.HasObject(strings.Repeat("1", 40)); err != nil || ok {
			t.Errorf("HasObject of an unknown object = %v, %v; want false, nil", ok, err)
		}
		if _, err := fx.env.Open(t.TempDir()).HasObject(fx.base); err == nil {
			t.Error("HasObject in a directory that is not a repository succeeded; want an error")
		}
	})

	t.Run("PushRemoteBranchTip reads the remote, empty for a missing branch", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t, newEnv(t))
		g := fx.env.Open(fx.clone)
		moved := fx.env.Commit(t, fx.origin, fixtureBranch, "more", map[string]string{"b.txt": "more\n"})
		if tip, err := g.PushRemoteBranchTip("origin", fixtureBranch); err != nil || tip != moved {
			t.Errorf("tip = %q, %v; want the remote's %s, not the clone's stale ref", tip, err, moved)
		}
		if tip, err := g.PushRemoteBranchTip("origin", "gone"); err != nil || tip != "" {
			t.Errorf("tip of a missing branch = %q, %v; want empty", tip, err)
		}
	})

	t.Run("RemoteBranchTip reads the fetch side, PushRemoteBranchTip the push side", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t, newEnv(t))
		g := fx.env.Open(fx.clone)
		fork := filepath.Join(fx.root, "fork.git")
		fx.env.InitBare(t, fork)
		forkTip := fx.env.Commit(t, fork, fixtureBranch, "fork: another tip", map[string]string{"b.txt": "fork\n"})
		if err := g.ConfigurePushURL("origin", fork); err != nil {
			t.Fatalf("ConfigurePushURL: %v", err)
		}
		if tip, err := g.RemoteBranchTip("origin", fixtureBranch); err != nil || tip != fx.head {
			t.Errorf("RemoteBranchTip = %q, %v; want the fetch side's %s", tip, err, fx.head)
		}
		if tip, err := g.PushRemoteBranchTip("origin", fixtureBranch); err != nil || tip != forkTip {
			t.Errorf("PushRemoteBranchTip = %q, %v; want the push side's %s", tip, err, forkTip)
		}
		if tip, err := g.RemoteBranchTip("origin", "gone"); err != nil || tip != "" {
			t.Errorf("RemoteBranchTip of a missing branch = %q, %v; want empty", tip, err)
		}
		if tip, err := g.PushRemoteBranchTip("origin", "gone"); err != nil || tip != "" {
			t.Errorf("PushRemoteBranchTip of a missing branch = %q, %v; want empty", tip, err)
		}
	})

	t.Run("TreesIdentical compares trees, not commits", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t, newEnv(t))
		g := fx.env.Open(fx.clone)
		same := fx.env.Commit(t, fx.origin, "main", "main: b by another route", map[string]string{"b.txt": "work\n"})
		fx.fetch(t, g, "main")
		if ok, err := g.TreesIdentical(same, fx.head); err != nil || !ok {
			t.Errorf("TreesIdentical(same tree) = %v, %v", ok, err)
		}
		if ok, err := g.TreesIdentical(fx.base, fx.head); err != nil || ok {
			t.Errorf("TreesIdentical(different trees) = %v, %v", ok, err)
		}
		if _, err := g.TreesIdentical("no-such-ref", fx.head); err == nil {
			t.Error("TreesIdentical of an unknown ref succeeded")
		}
	})

	t.Run("DiffNameOnly names the change, ShowFileAtRev reads one file", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t, newEnv(t))
		g := fx.env.Open(fx.clone)
		// The branch adds b.txt, so the change base..head is exactly b.txt.
		if got, err := g.DiffNameOnly(fx.base, fx.head); err != nil || !reflect.DeepEqual(got, []string{"b.txt"}) {
			t.Errorf("DiffNameOnly = %q, %v; want [b.txt]", got, err)
		}
		if got, err := g.ShowFileAtRev(fx.head, "b.txt"); err != nil || got != "work" {
			t.Errorf("ShowFileAtRev(b.txt) = %q, %v; want work", got, err)
		}
		// The byte read keeps the file's trailing newline; the trimmed read does not.
		if got, err := g.ShowFileBytesAtRev(fx.head, "b.txt"); err != nil || string(got) != "work\n" {
			t.Errorf("ShowFileBytesAtRev(b.txt) = %q, %v; want the exact bytes work\\n", got, err)
		}
		if _, err := g.ShowFileBytesAtRev(fx.base, "b.txt"); !errors.Is(err, git.ErrNotAtRef) {
			t.Errorf("ShowFileBytesAtRev of a missing path = %v; want ErrNotAtRef", err)
		}
		// A path not in the ref's tree is an answer, not a failure.
		if got, err := g.ShowFileAtRev(fx.base, "b.txt"); !errors.Is(err, git.ErrNotAtRef) {
			t.Errorf("ShowFileAtRev of a missing path = %q, %v; want ErrNotAtRef", got, err)
		}
		// A ref that does not resolve stays a real error: absent and broken
		// must not read the same.
		if _, err := g.ShowFileAtRev("no-such-ref", "b.txt"); err == nil || errors.Is(err, git.ErrNotAtRef) {
			t.Errorf("ShowFileAtRev of an unknown ref = %v; want a real error", err)
		}
		if _, err := g.ShowFileAtRev("no-such-ref", "b.txt"); !errors.Is(err, git.ErrRefNotFound) {
			t.Errorf("ShowFileAtRev of an unknown ref = %v; want it to wrap ErrRefNotFound", err)
		}
	})

	t.Run("GrepFilesAtRev lists matching files at a ref", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t, newEnv(t))
		g := fx.env.Open(fx.clone)
		if got, err := g.GrepFilesAtRev(fx.head, "work"); err != nil || !reflect.DeepEqual(got, []string{"b.txt"}) {
			t.Errorf("GrepFilesAtRev(head, work) = %q, %v; want [b.txt]", got, err)
		}
		if got, err := g.GrepFilesAtRev(fx.head, "no-such-needle"); err != nil || len(got) != 0 {
			t.Errorf("GrepFilesAtRev(head, no-such-needle) = %q, %v; want no match", got, err)
		}
		for _, bad := range [][]string{{"no-such-ref", "work"}, {"", "work"}, {"-rev", "work"}, {fx.head}, {fx.head, ""}, {fx.head, "a\nb"}} {
			if got, err := g.GrepFilesAtRev(bad[0], bad[1:]...); err == nil || got != nil {
				t.Errorf("GrepFilesAtRev(%q) = %q, %v; want an error and no list", bad, got, err)
			}
		}
		if _, err := fx.env.Open(t.TempDir()).GrepFilesAtRev(fx.head, "work"); err == nil {
			t.Error("GrepFilesAtRev outside a repository succeeded")
		}
	})

	t.Run("DiffNumstat counts the lines each changed file adds and removes", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t, newEnv(t))
		g := fx.env.Open(fx.clone)
		// The branch adds b.txt with one line, so the change base..head is one
		// added line in one file.
		if got, err := g.DiffNumstat(fx.base, fx.head); err != nil || got != "1\t0\tb.txt" {
			t.Errorf("DiffNumstat = %q, %v; want one added line in b.txt", got, err)
		}
		if got, err := g.DiffNumstat(fx.head, fx.head); err != nil || got != "" {
			t.Errorf("DiffNumstat of an empty range = %q, %v; want nothing", got, err)
		}
		// A directory that is no repository fails the read rather than
		// answering an empty diff.
		if got, err := fx.env.Open(t.TempDir()).DiffNumstat(fx.base, fx.head); err == nil {
			t.Errorf("DiffNumstat outside a repository = %q, nil; want an error", got)
		}
	})

	t.Run("CommitMessages lists base..head newest first with bodies", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t, newEnv(t))
		second := fx.env.Commit(t, fx.origin, fixtureBranch, "fix: second\n\nCo-Authored-By: Someone <s@example.com>", map[string]string{"b.txt": "work\nmore\n"})
		g := fx.env.Open(fx.clone)
		fx.fetch(t, g, fixtureBranch)
		msgs, err := g.CommitMessages(fx.base, second)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, m := range msgs {
			got = append(got, m.SHA+" "+m.Message)
		}
		want := []string{second + " fix: second\n\nCo-Authored-By: Someone <s@example.com>", fx.head + " feat: add b\n\nThe body says why."}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("CommitMessages = %q, want %q", got, want)
		}
		if msgs, err := g.CommitMessages(second, second); err != nil || len(msgs) != 0 {
			t.Errorf("empty range = %v, %v", msgs, err)
		}
	})

	t.Run("CommitLineStatsInRange counts lines per commit, newest first, merges skipped", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t, newEnv(t))
		edit := fx.env.Commit(t, fx.origin, fixtureBranch, "edit a", map[string]string{"a.txt": "one\nTWO\nthree\nfour\n"})
		cut := fx.env.Commit(t, fx.origin, fixtureBranch, "cut a", map[string]string{"a.txt": "one\n"})
		g := fx.env.Open(fx.clone)
		fx.fetch(t, g, fixtureBranch)
		stats, err := g.CommitLineStatsInRange(fx.base+".."+cut, 20)
		if err != nil {
			t.Fatal(err)
		}
		type row struct {
			commit, subject string
			added, removed  int
		}
		var got []row
		for _, s := range stats {
			got = append(got, row{s.Commit, s.Subject, s.Added, s.Removed})
		}
		want := []row{{cut, "cut a", 0, 3}, {edit, "edit a", 2, 1}, {fx.head, "feat: add b", 1, 0}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("stats = %+v, want %+v", got, want)
		}
		if stats, _ := g.CommitLineStatsInRange(fx.base+".."+cut, 1); len(stats) != 1 || stats[0].Commit != cut {
			t.Errorf("limit 1 = %+v, want only the newest", stats)
		}

		// A merge commit in the range contributes no row of its own.
		_, wt := fx.worktree(t, fx.base)
		if err := wt.MergeNoFF(cut, "merge"); err != nil {
			t.Fatal(err)
		}
		merged, _ := wt.Rev("HEAD")
		stats, err = wt.CommitLineStatsInRange(fx.base+".."+merged, 20)
		if err != nil || len(stats) != 3 {
			t.Errorf("stats through a merge = %+v, %v; want the three branch commits", stats, err)
		}
	})

	t.Run("PatchID is the change, not the commit", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t, newEnv(t))
		// The same change (add b.txt) on top of a moved main.
		moved := fx.env.Commit(t, fx.origin, "main", "main: c", map[string]string{"c.txt": "c\n"})
		replay := fx.env.Commit(t, fx.origin, "main", "replay b", map[string]string{"b.txt": "work\n"})
		other := fx.env.Commit(t, fx.origin, "main", "other", map[string]string{"b.txt": "different\n"})
		g := fx.env.Open(fx.clone)
		fx.fetch(t, g, "main")
		want, err := g.PatchID(fx.base, fx.head)
		if err != nil || want == "" {
			t.Fatalf("PatchID = %q, %v", want, err)
		}
		if got, err := g.PatchID(moved, replay); err != nil || got != want {
			t.Errorf("the same change on another base: %q, %v; want %q", got, err, want)
		}
		if got, err := g.PatchID(replay, other); err != nil || got == want {
			t.Errorf("a different change: %q, %v; want something other than %q", got, err, want)
		}
		if _, err := g.PatchID(fx.base, fx.base); err == nil {
			t.Error("PatchID of an empty range succeeded")
		}
	})

	t.Run("PatchIDZeroContext ignores the lines around the change", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t, newEnv(t))
		file := func(edits map[int]string) string {
			var b strings.Builder
			for i := 1; i <= 12; i++ {
				if s, ok := edits[i]; ok {
					b.WriteString(s + "\n")
				} else {
					fmt.Fprintf(&b, "line %d\n", i)
				}
			}
			return b.String()
		}
		// The same edit of line 6 on two bases, one of which also edited line 4,
		// inside the three lines of context git diff puts around line 6.
		plain := fx.env.Commit(t, fx.origin, "main", "n: plain", map[string]string{"n.txt": file(nil)})
		plainEdit := fx.env.Commit(t, fx.origin, "main", "n: edit 6", map[string]string{"n.txt": file(map[int]string{6: "six"})})
		near := fx.env.Commit(t, fx.origin, "main", "n: edit 4", map[string]string{"n.txt": file(map[int]string{4: "four"})})
		nearEdit := fx.env.Commit(t, fx.origin, "main", "n: edit 4 and 6", map[string]string{"n.txt": file(map[int]string{4: "four", 6: "six"})})
		g := fx.env.Open(fx.clone)
		fx.fetch(t, g, "main")
		a, err := g.PatchIDZeroContext(plain, plainEdit)
		if err != nil || a == "" {
			t.Fatalf("PatchIDZeroContext = %q, %v", a, err)
		}
		if b, err := g.PatchIDZeroContext(near, nearEdit); err != nil || b != a {
			t.Errorf("the same edit beside another: %q, %v; want %q", b, err, a)
		}
		full, err := g.PatchID(plain, plainEdit)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := g.PatchID(near, nearEdit); err != nil || got == full {
			t.Errorf("PatchID of the same edit beside another: %q, %v; want it to differ from %q", got, err, full)
		}
		if _, err := g.PatchIDZeroContext(plain, plain); err == nil {
			t.Error("PatchIDZeroContext of an empty range succeeded")
		}
	})

	t.Run("a detached worktree checks out the ref and is removed", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t, newEnv(t))
		dir, wt := fx.worktree(t, fx.base)
		if id, err := wt.Rev("HEAD"); err != nil || id != fx.base {
			t.Errorf("worktree HEAD = %q, %v; want %s", id, err, fx.base)
		}
		if got := readFile(t, filepath.Join(dir, "a.txt")); got != "one\ntwo\nthree\n" {
			t.Errorf("a.txt = %q", got)
		}
		if _, err := os.Stat(filepath.Join(dir, "b.txt")); !os.IsNotExist(err) {
			t.Errorf("b.txt from the branch is checked out on main: %v", err)
		}
		if err := fx.env.Open(fx.clone).WorktreeAddDetached(dir, fx.base); err == nil {
			t.Error("adding a worktree over an existing one succeeded")
		}
		g := fx.env.Open(fx.clone)
		if err := g.WorktreeRemove(dir, true); err != nil {
			t.Fatalf("WorktreeRemove: %v", err)
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("worktree dir still there: %v", err)
		}
		if err := g.WorktreePrune(); err != nil {
			t.Errorf("WorktreePrune: %v", err)
		}
		if err := g.WorktreeRemove(dir, true); err == nil {
			t.Error("removing a removed worktree succeeded")
		}
	})

	t.Run("MergeNoFF makes a two-parent commit with both sides' files", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t, newEnv(t))
		moved := fx.env.Commit(t, fx.origin, "main", "main: c", map[string]string{"c.txt": "c\n"})
		g := fx.env.Open(fx.clone)
		fx.fetch(t, g, "main")
		dir, wt := fx.worktree(t, moved)
		if err := wt.MergeNoFF(fx.head, "land: feature"); err != nil {
			t.Fatalf("MergeNoFF: %v", err)
		}
		merged, _ := wt.Rev("HEAD")
		msgs, _ := wt.CommitMessages(moved, merged)
		if len(msgs) != 2 || msgs[0].SHA != merged || msgs[0].Message != "land: feature" {
			t.Errorf("messages after the merge = %+v", msgs)
		}
		for _, p := range []string{moved, fx.head} {
			if ok, err := wt.IsAncestor(p, merged); err != nil || !ok {
				t.Errorf("%s is not a parent side of the merge: %v", p, err)
			}
		}
		if got := readFile(t, filepath.Join(dir, "b.txt")) + readFile(t, filepath.Join(dir, "c.txt")); got != "work\nc\n" {
			t.Errorf("merged checkout b.txt+c.txt = %q", got)
		}
		if files, err := wt.GetConflictingFiles(); err != nil || len(files) != 0 {
			t.Errorf("conflicts after a clean merge = %v, %v", files, err)
		}
	})

	t.Run("a conflicting MergeNoFF lists the files and aborts back to HEAD", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t, newEnv(t))
		clash := fx.env.Commit(t, fx.origin, "main", "main: b", map[string]string{"b.txt": "main's b\n"})
		g := fx.env.Open(fx.clone)
		fx.fetch(t, g, "main")
		dir, wt := fx.worktree(t, clash)
		if err := wt.MergeNoFF(fx.head, "land: feature"); err == nil {
			t.Fatal("a conflicting merge succeeded")
		}
		if files, err := wt.GetConflictingFiles(); err != nil || !reflect.DeepEqual(files, []string{"b.txt"}) {
			t.Errorf("conflicting files = %v, %v; want [b.txt]", files, err)
		}
		if err := wt.AbortMerge(); err != nil {
			t.Fatalf("AbortMerge: %v", err)
		}
		if id, _ := wt.Rev("HEAD"); id != clash {
			t.Errorf("HEAD after abort = %s, want %s", id, clash)
		}
		if got := readFile(t, filepath.Join(dir, "b.txt")); got != "main's b\n" {
			t.Errorf("b.txt after abort = %q", got)
		}
		if err := wt.AbortMerge(); err == nil {
			t.Error("aborting with no merge in progress succeeded")
		}
	})

	t.Run("MergeSquash makes a one-parent commit; a conflict cannot be aborted", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t, newEnv(t))
		moved := fx.env.Commit(t, fx.origin, "main", "main: c", map[string]string{"c.txt": "c\n"})
		g := fx.env.Open(fx.clone)
		fx.fetch(t, g, "main")
		_, wt := fx.worktree(t, moved)
		if err := wt.MergeSquash(fx.head, "land: squashed"); err != nil {
			t.Fatalf("MergeSquash: %v", err)
		}
		squashed, _ := wt.Rev("HEAD")
		if ok, _ := wt.IsAncestor(fx.head, squashed); ok {
			t.Error("the squashed branch is an ancestor of the squash commit")
		}
		if msgs, _ := wt.CommitMessages(moved, squashed); len(msgs) != 1 || msgs[0].Message != "land: squashed" {
			t.Errorf("squash commit = %+v", msgs)
		}
		if ok, _ := wt.TreesIdentical(squashed, fx.head); ok {
			t.Error("the squash lost main's c.txt")
		}
		if err := wt.MergeSquash(fx.head, "again"); err == nil {
			t.Error("squashing a branch whose change is already in HEAD committed")
		}

		clash := fx.env.Commit(t, fx.origin, "main", "main: b", map[string]string{"b.txt": "main's b\n"})
		fx.fetch(t, g, "main")
		fx2dir := filepath.Join(fx.root, "wt-squash-clash")
		if err := g.WorktreeAddDetached(fx2dir, clash); err != nil {
			t.Fatal(err)
		}
		wt2 := fx.env.Open(fx2dir)
		if err := wt2.MergeSquash(fx.head, "land: squashed"); err == nil {
			t.Fatal("a conflicting squash succeeded")
		}
		if files, err := wt2.GetConflictingFiles(); err != nil || !reflect.DeepEqual(files, []string{"b.txt"}) {
			t.Errorf("conflicting files = %v, %v", files, err)
		}
		if err := wt2.AbortMerge(); err == nil {
			t.Error("git merge --abort after a squash conflict succeeded; a squash writes no MERGE_HEAD")
		}
	})

	t.Run("PushForceWithLease pushes on a matching lease and refuses a stale one", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t, newEnv(t))
		g := fx.env.Open(fx.clone)
		_, wt := fx.worktree(t, fx.base)
		if err := wt.MergeNoFF(fx.head, "land"); err != nil {
			t.Fatal(err)
		}
		merged, _ := wt.Rev("HEAD")
		stale := strings.Repeat("0", 39) + "1"
		if err := wt.PushForceWithLease("origin", "HEAD:refs/heads/main", "refs/heads/main", stale); err == nil {
			t.Fatal("a stale lease pushed")
		}
		if tip, _ := g.PushRemoteBranchTip("origin", "main"); tip != fx.base {
			t.Fatalf("a refused push moved main to %s", tip)
		}
		if err := wt.VerifyPushedCommit("origin", "main", merged); err == nil {
			t.Error("VerifyPushedCommit passed before the push")
		}
		if err := wt.PushForceWithLease("origin", "HEAD:refs/heads/main", "refs/heads/main", fx.base); err != nil {
			t.Fatalf("PushForceWithLease: %v", err)
		}
		if err := wt.VerifyPushedCommit("origin", "main", merged); err != nil {
			t.Errorf("VerifyPushedCommit after the push: %v", err)
		}
		if err := wt.VerifyPushedCommit("origin", "gone", merged); err == nil {
			t.Error("VerifyPushedCommit on a missing branch passed")
		}
		// The pushed commit's objects reached origin: a fresh clone has it.
		fresh := filepath.Join(fx.root, "fresh")
		fx.env.Clone(t, fx.origin, fresh)
		if id, err := fx.env.Open(fresh).Rev("origin/main"); err != nil || id != merged {
			t.Errorf("fresh clone origin/main = %q, %v; want %s", id, err, merged)
		}
	})
	t.Run("VerifyPushedCommitReachableFromPushTarget accepts a commit the target moved past", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t, newEnv(t))
		_, wt := fx.worktree(t, fx.base)
		if err := wt.MergeNoFF(fx.head, "land: "+fixtureBranch+" onto main"); err != nil {
			t.Fatal(err)
		}
		merged, _ := wt.Rev("HEAD")
		if err := wt.PushForceWithLease("origin", "HEAD:refs/heads/main", "refs/heads/main", fx.base); err != nil {
			t.Fatal(err)
		}
		if err := wt.VerifyPushedCommitReachableFromPushTarget("origin", "main", merged); err != nil {
			t.Errorf("reachable-from-target with the commit at the tip: %v", err)
		}
		// Another landing advances the target, so the commit is history now
		// rather than the tip — which the read-back must still accept.
		moved := fx.env.Commit(t, fx.origin, "main", "main: another landing", map[string]string{"c.txt": "next\n"})
		if moved == "" || moved == merged {
			t.Fatalf("the target did not advance past %s", merged)
		}
		if err := wt.VerifyPushedCommit("origin", "main", merged); err == nil {
			t.Error("the exact-tip check passed with the target moved")
		}
		if err := wt.VerifyPushedCommitReachableFromPushTarget("origin", "main", merged); err != nil {
			t.Errorf("reachable-from-target after the target moved: %v", err)
		}
		if err := wt.VerifyPushedCommitReachableFromPushTarget("origin", "gone", merged); err == nil {
			t.Error("reachable-from-target passed on a missing branch")
		}
		if err := wt.VerifyPushedCommitReachableFromPushTarget("origin", "main", strings.Repeat("0", 40)); err == nil {
			t.Error("reachable-from-target passed for a commit on no branch")
		}
	})
	t.Run("FindCommitMatching names the newest commit carrying the pattern", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t, newEnv(t))
		older := fx.env.Commit(t, fx.origin, "main", "land: "+fixtureBranch+" (aaaa) onto main (bbbb)\n\nWork: gt-abi", map[string]string{"c.txt": "one\n"})
		newer := fx.env.Commit(t, fx.origin, "main", "land: "+fixtureBranch+" (cccc) onto main (dddd)\n\nWork: gt-abi", map[string]string{"d.txt": "two\n"})
		g := fx.env.Open(fx.clone)
		fx.fetch(t, g, "main")
		if got, err := g.FindCommitMatching("origin/main", "Work: gt-abi"); err != nil || got != newer {
			t.Errorf("FindCommitMatching = %q, %v; want the newest match %s", got, err, newer)
		}
		if got, err := g.FindCommitMatching("origin/main", "land: "+fixtureBranch+" (aaaa) onto main ("); err != nil || got != older {
			t.Errorf("FindCommitMatching(subject) = %q, %v; want %s", got, err, older)
		}
		if got, err := g.FindCommitMatching("origin/main", "Work: gt-none"); err != nil || got != "" {
			t.Errorf("FindCommitMatching with no match = %q, %v; want empty", got, err)
		}
		if _, err := g.FindCommitMatching("no-such-ref", "Work: gt-abi"); err == nil {
			t.Error("FindCommitMatching on an unknown ref succeeded")
		}
	})
	t.Run("FindCommitMatchingSubject reads the subject, not a message quoting it", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t, newEnv(t))
		marker := "land: " + fixtureBranch + " (aaaa) onto main ("
		landed := fx.env.Commit(t, fx.origin, "main", marker+"bbbb)\n\nWork: gt-abi", map[string]string{"c.txt": "one\n"})
		fx.env.Commit(t, fx.origin, "main", "Revert \""+marker+"bbbb)\"\n\nThis reverts commit "+landed+".", map[string]string{"d.txt": "two\n"})
		g := fx.env.Open(fx.clone)
		fx.fetch(t, g, "main")
		if got, err := g.FindCommitMatchingSubject("origin/main", marker); err != nil || got != landed {
			t.Errorf("FindCommitMatchingSubject = %q, %v; want the landing %s", got, err, landed)
		}
		// The whole-message grep is the shape the case guards against: it is
		// the newest commit quoting the marker, which here is the revert.
		if got, err := g.FindCommitMatching("origin/main", marker); err != nil || got == landed {
			t.Errorf("FindCommitMatching = %q, %v; want the newer commit that quotes the marker", got, err)
		}
		if got, err := g.FindCommitMatchingSubject("origin/main", "Work: gt-abi"); err != nil || got != "" {
			t.Errorf("FindCommitMatchingSubject on a body-only pattern = %q, %v; want empty", got, err)
		}
		if _, err := g.FindCommitMatchingSubject("no-such-ref", marker); err == nil {
			t.Error("FindCommitMatchingSubject on an unknown ref succeeded")
		}
	})

	t.Run("PushWithEnv pushes a refspec like Push, under an environment git runs with", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t, newEnv(t))
		_, wt := fx.worktree(t, fx.base)
		env := []string{"GIT_SSH_COMMAND=ssh -i /tmp/promote.key -o IdentitiesOnly=yes"}
		if err := wt.PushWithEnv("origin", fx.head+":refs/heads/promoted", false, env); err != nil {
			t.Fatalf("PushWithEnv: %v", err)
		}
		fresh := filepath.Join(fx.root, "promoted")
		fx.env.Clone(t, fx.origin, fresh)
		if id, err := fx.env.Open(fresh).Rev("origin/promoted"); err != nil || id != fx.head {
			t.Errorf("origin/promoted = %q, %v; want %s", id, err, fx.head)
		}
		if err := wt.PushWithEnv("origin", fx.base+":refs/heads/promoted", false, nil); err == nil {
			t.Error("a non-fast-forward PushWithEnv succeeded")
		}
	})
	t.Run("a bare clone takes the remote HEAD branch alone, or the branch named", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t, newEnv(t))
		town := fx.env.Open(fx.root) // clones run from outside any repository
		bare := filepath.Join(fx.root, "bare.git")
		if err := town.CloneBareWithBranch(fx.origin, bare, ""); err != nil {
			t.Fatalf("CloneBareWithBranch: %v", err)
		}
		g := fx.env.OpenWithDir(bare, "")
		if got := g.DefaultBranch(); got != "main" {
			t.Errorf("DefaultBranch = %q, want the remote HEAD's main", got)
		}
		for ref, want := range map[string]bool{
			"refs/heads/main": true, "refs/remotes/origin/main": true, "origin/main": true,
			"refs/heads/" + fixtureBranch: false, "origin/" + fixtureBranch: false,
		} {
			if got, err := g.RefExists(ref); err != nil || got != want {
				t.Errorf("RefExists(%s) = %v, %v; want %v (a single-branch clone)", ref, got, err, want)
			}
		}
		if empty, err := g.IsEmpty(); err != nil || empty {
			t.Errorf("IsEmpty = %v, %v", empty, err)
		}
		if url, err := g.RemoteURL("origin"); err != nil || url != fx.origin {
			t.Errorf("RemoteURL(origin) = %q, %v; want %s", url, err, fx.origin)
		}
		variants := []func(dest string) error{
			func(dest string) error { return town.CloneBareWithBranch(fx.origin, dest, fixtureBranch) },
			func(dest string) error {
				return town.CloneBareWithReferenceAndBranch(fx.origin, dest, bare, fixtureBranch)
			},
			func(dest string) error {
				return town.CloneBarePartialWithBranch(fx.origin, dest, "blob:none", fixtureBranch)
			},
			func(dest string) error {
				return town.CloneBarePartialWithReferenceAndBranch(fx.origin, dest, "blob:none", bare, fixtureBranch)
			},
		}
		for i, clone := range variants {
			dest := filepath.Join(fx.root, fmt.Sprintf("bare-%d.git", i))
			if err := clone(dest); err != nil {
				t.Fatalf("variant %d: %v", i, err)
			}
			g := fx.env.OpenWithDir(dest, "")
			if got := g.DefaultBranch(); got != fixtureBranch {
				t.Errorf("variant %d: DefaultBranch = %q, want %s", i, got, fixtureBranch)
			}
			if id, err := g.Rev("origin/" + fixtureBranch); err != nil || id != fx.head {
				t.Errorf("variant %d: origin/%s = %q, %v; want %s", i, fixtureBranch, id, err, fx.head)
			}
		}
		if err := town.CloneBareWithBranch(fx.origin, filepath.Join(fx.root, "gone.git"), "gone"); err == nil {
			t.Error("cloning a missing branch succeeded")
		}
	})

	t.Run("an empty remote clones empty, and has no branch to name", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t, newEnv(t))
		town := fx.env.Open(fx.root)
		empty := filepath.Join(fx.root, "empty.git")
		fx.env.InitBare(t, empty)
		if has, err := town.RemoteHasRefs(empty); err != nil || has {
			t.Errorf("RemoteHasRefs(empty) = %v, %v", has, err)
		}
		if has, err := town.RemoteHasRefs(fx.origin); err != nil || !has {
			t.Errorf("RemoteHasRefs(origin) = %v, %v", has, err)
		}
		if _, err := town.RemoteHasRefs(filepath.Join(fx.root, "nowhere.git")); err == nil {
			t.Error("RemoteHasRefs of a missing repository succeeded")
		}
		dest := filepath.Join(fx.root, "empty-clone.git")
		if err := town.CloneBareWithBranch(empty, dest, ""); err != nil {
			t.Fatalf("cloning an empty repository: %v", err)
		}
		if isEmpty, err := fx.env.OpenWithDir(dest, "").IsEmpty(); err != nil || !isEmpty {
			t.Errorf("IsEmpty of the clone = %v, %v", isEmpty, err)
		}
		if err := town.CloneBareWithBranch(empty, filepath.Join(fx.root, "empty-main.git"), "main"); err == nil {
			t.Error("bare-cloning main from an empty repository succeeded")
		}
		if err := town.CloneBranch(empty, filepath.Join(fx.root, "empty-main"), "main"); err == nil {
			t.Error("cloning main from an empty repository succeeded")
		}
	})

	t.Run("a branch clone checks the branch out", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t, newEnv(t))
		town := fx.env.Open(fx.root)
		variants := []func(dest string) error{
			func(dest string) error { return town.CloneBranch(fx.origin, dest, fixtureBranch) },
			func(dest string) error {
				return town.CloneBranchWithReference(fx.origin, dest, fixtureBranch, fx.origin)
			},
			func(dest string) error { return town.CloneBranchPartial(fx.origin, dest, fixtureBranch, "blob:none") },
			func(dest string) error {
				return town.CloneBranchPartialWithReference(fx.origin, dest, fixtureBranch, "blob:none", fx.origin)
			},
		}
		for i, clone := range variants {
			dest := filepath.Join(fx.root, fmt.Sprintf("checkout-%d", i))
			if err := clone(dest); err != nil {
				t.Fatalf("variant %d: %v", i, err)
			}
			g := fx.env.Open(dest)
			if id, err := g.Rev("HEAD"); err != nil || id != fx.head {
				t.Errorf("variant %d: HEAD = %q, %v; want %s", i, id, err, fx.head)
			}
			if got := g.DefaultBranch(); got != fixtureBranch {
				t.Errorf("variant %d: DefaultBranch = %q", i, got)
			}
			if got := readFile(t, filepath.Join(dest, "b.txt")); got != "work\n" {
				t.Errorf("variant %d: b.txt = %q", i, got)
			}
			if !g.IsRepo() {
				t.Errorf("variant %d: IsRepo = false", i)
			}
		}
		if err := town.CloneBranch(fx.origin, filepath.Join(fx.root, "gone"), "gone"); err == nil {
			t.Error("cloning a missing branch succeeded")
		}
		outside := fx.env.Open(t.TempDir())
		if outside.IsRepo() {
			t.Error("IsRepo outside a repository")
		}
		if got := outside.DefaultBranch(); got != "main" {
			t.Errorf("DefaultBranch outside a repository = %q, want the main fallback", got)
		}
	})

	t.Run("push URLs and the upstream remote", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t, newEnv(t))
		bare := filepath.Join(fx.root, "bare.git")
		if err := fx.env.Open(fx.root).CloneBareWithBranch(fx.origin, bare, ""); err != nil {
			t.Fatal(err)
		}
		fork := filepath.Join(fx.root, "fork.git")
		for name, g := range map[string]Repo{"clone": fx.env.Open(fx.clone), "bare": fx.env.OpenWithDir(bare, "")} {
			if url, err := g.GetPushURL("origin"); err != nil || url != fx.origin {
				t.Errorf("%s: push URL before one is set = %q, %v; want the fetch URL", name, url, err)
			}
			if err := g.ConfigurePushURL("origin", fork); err != nil {
				t.Fatalf("%s: ConfigurePushURL: %v", name, err)
			}
			if url, err := g.GetPushURL("origin"); err != nil || url != fork {
				t.Errorf("%s: push URL = %q, %v; want %s", name, url, err, fork)
			}
			if url, err := g.RemoteURL("origin"); err != nil || url != fx.origin {
				t.Errorf("%s: fetch URL after a push URL = %q, %v", name, url, err)
			}
			for i := 0; i < 2; i++ { // clearing an unset push URL succeeds
				if err := g.ClearPushURL("origin"); err != nil {
					t.Errorf("%s: ClearPushURL #%d: %v", name, i, err)
				}
			}
			if url, _ := g.GetPushURL("origin"); url != fx.origin {
				t.Errorf("%s: push URL after clearing = %q", name, url)
			}
			if err := g.ConfigurePushURL("nope", fork); err == nil {
				t.Errorf("%s: ConfigurePushURL on a missing remote succeeded", name)
			}
			for _, get := range []func(string) (string, error){g.RemoteURL, g.GetPushURL} {
				if _, err := get("nope"); err == nil {
					t.Errorf("%s: a missing remote has a URL", name)
				}
			}
			for _, up := range []string{filepath.Join(fx.root, "up.git"), filepath.Join(fx.root, "up2.git")} {
				if err := g.AddUpstreamRemote(up); err != nil {
					t.Fatalf("%s: AddUpstreamRemote(%s): %v", name, up, err)
				}
				if url, err := g.RemoteURL("upstream"); err != nil || url != up {
					t.Errorf("%s: upstream = %q, %v; want %s", name, url, err, up)
				}
			}
		}
	})

	t.Run("a bare clone fetches a branch; CommonDir is shared with worktrees", func(t *testing.T) {
		t.Parallel()
		fx := newFixture(t, newEnv(t))
		bare := filepath.Join(fx.root, "bare.git")
		if err := fx.env.Open(fx.root).CloneBareWithBranch(fx.origin, bare, ""); err != nil {
			t.Fatal(err)
		}
		b := fx.env.OpenWithDir(bare, "")
		if err := b.FetchBranchShallow("origin", fixtureBranch); err != nil {
			t.Fatalf("FetchBranchShallow: %v", err)
		}
		for _, ref := range []string{"origin/" + fixtureBranch, "refs/remotes/origin/" + fixtureBranch} {
			if ok, err := b.RefExists(ref); err != nil || !ok {
				t.Errorf("RefExists(%s) after the fetch = %v, %v", ref, ok, err)
			}
		}
		if err := b.FetchBranchShallow("origin", "gone"); err == nil {
			t.Error("fetching a missing branch succeeded")
		}
		wtDir := filepath.Join(fx.root, "wt-main")
		if err := b.WorktreeAddDetached(wtDir, "main"); err != nil {
			t.Fatalf("WorktreeAddDetached on the bare clone: %v", err)
		}
		wt := fx.env.Open(wtDir)

		_, linked := fx.worktree(t, fx.base)
		for _, c := range []struct {
			name string
			g    Repo
			want string
		}{
			{"bare", b, bare}, {"bare's worktree", wt, bare},
			{"clone", fx.env.Open(fx.clone), filepath.Join(fx.clone, ".git")},
			{"clone's linked worktree", linked, filepath.Join(fx.clone, ".git")},
		} {
			if dir, err := c.g.CommonDir(); err != nil || !sameDir(t, dir, c.want) {
				t.Errorf("%s: CommonDir = %q, %v; want %s", c.name, dir, err, c.want)
			}
		}
		if _, err := fx.env.Open(t.TempDir()).CommonDir(); err == nil {
			t.Error("CommonDir outside a repository succeeded")
		}
	})
}
