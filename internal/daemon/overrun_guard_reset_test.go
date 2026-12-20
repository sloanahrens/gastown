package daemon

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/git/gitfake"
)

// resetWorld is a stopped seat's worktree in a gitfake world: origin holds main,
// and the worktree is on the seat's kept branch one commit ahead of it, the
// commit not yet pushed.
type resetWorld struct {
	d       *Daemon
	f       *gitfake.Fake
	log     *bytes.Buffer
	origin  string
	work    string
	tip     string
	baseSHA string
}

func newResetWorld(t *testing.T) *resetWorld {
	t.Helper()
	d, buf := newOverrunDaemon(t, false)
	f := useGitfake(t, d)
	w := &resetWorld{d: d, f: f, log: buf}
	w.origin = filepath.Join(t.TempDir(), "origin.git")
	w.work = filepath.Join(d.config.TownRoot, stopSeat.Rig, "polecats", stopSeat.Polecat, stopSeat.Rig)
	f.InitBare(t, w.origin)
	w.baseSHA = f.Commit(t, w.origin, "main", "initial", map[string]string{"a.txt": "a\n"})
	f.Clone(t, w.origin, w.work)
	if err := os.MkdirAll(filepath.Join(w.work, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.SetRef(t, w.work, "refs/heads/"+stopSeat.Branch, w.baseSHA)
	if err := f.OpenBranchRepo(w.work).Checkout(stopSeat.Branch); err != nil {
		t.Fatal(err)
	}
	writeWorkFiles(t, w.work, map[string]string{"work.txt": "work\n"})
	w.tip = f.CommitWorktree(t, w.work, "the seat's work")
	return w
}

func (w *resetWorld) git() daemonGit { return w.d.gitAt(w.work) }

func (w *resetWorld) branches(t *testing.T) []string {
	t.Helper()
	got, err := w.git().ListBranches("")
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// resetRecordingGit is the seat's git with the calls the reset makes to compare
// the branch with origin recorded, so a test can pin that an origin holding no
// branch is asked for no comparison at all. When isAncestorErr is set the
// ancestry test answers it, while every other method asks the handle it wraps.
type resetRecordingGit struct {
	daemonGit
	isAncestorErr error
	calls         []string
}

func (g *resetRecordingGit) IsAncestor(ancestor, descendant string) (bool, error) {
	g.calls = append(g.calls, "IsAncestor")
	if g.isAncestorErr != nil {
		return false, g.isAncestorErr
	}
	return g.daemonGit.IsAncestor(ancestor, descendant)
}

func (g *resetRecordingGit) HasObject(sha string) (bool, error) {
	g.calls = append(g.calls, "HasObject")
	return g.daemonGit.HasObject(sha)
}

func (g *resetRecordingGit) FetchRefspecWithTimeout(remote, refspec string, timeout time.Duration) error {
	g.calls = append(g.calls, "FetchRefspecWithTimeout")
	return g.daemonGit.FetchRefspecWithTimeout(remote, refspec, timeout)
}

func (g *resetRecordingGit) Cherry(upstream, head string) (string, error) {
	g.calls = append(g.calls, "Cherry")
	return g.daemonGit.Cherry(upstream, head)
}

// recordGit puts a resetRecordingGit in place of the seat's git, with the
// ancestry test answering err when it is not nil.
func (w *resetWorld) recordGit(err error) *resetRecordingGit {
	open := w.d.openGitFn
	rec := &resetRecordingGit{daemonGit: open(w.work), isAncestorErr: err}
	w.d.openGitFn = func(dir string) daemonGit {
		if dir == w.work {
			return rec
		}
		return open(dir)
	}
	return rec
}

// resetUpstreamBaseGit answers upstream/main for the clean base ref, as a fork clone's git does.
type resetUpstreamBaseGit struct{ daemonGit }

func (g *resetUpstreamBaseGit) CleanDefaultBranchBaseRef(remote, defaultBranch string) string {
	return "upstream/main"
}

// upstreamBaseGit puts a resetUpstreamBaseGit in place of the seat's git, as
// recordGit does for its wrapper.
func (w *resetWorld) upstreamBaseGit() *resetUpstreamBaseGit {
	open := w.d.openGitFn
	up := &resetUpstreamBaseGit{daemonGit: open(w.work)}
	w.d.openGitFn = func(dir string) daemonGit {
		if dir == w.work {
			return up
		}
		return open(dir)
	}
	return up
}

// A fork clone resets at origin's main when upstream/main does not resolve, and at upstream/main when it does.
func TestOverrunResetUpstreamBase(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		upRef bool
	}{
		{"upstream/main does not resolve", false},
		{"upstream/main resolves", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newResetWorld(t)
			w.f.SetRef(t, w.origin, "refs/heads/"+stopSeat.Branch, w.tip)
			want := w.baseSHA
			if tc.upRef {
				want = w.f.Commit(t, w.origin, "main", "upstream's main", map[string]string{"up.txt": "up\n"})
				w.f.SetRef(t, w.work, "refs/remotes/upstream/main", want)
			}
			w.upstreamBaseGit()
			if err := w.d.overrunResetWorktree(stopSeat); err != nil {
				t.Fatalf("reset: %v, want nil", err)
			}
			if head, err := w.git().Rev("HEAD"); err != nil || head != want {
				t.Errorf("HEAD = %q (%v), want %s", head, err, want)
			}
			if logged := strings.Contains(w.log.String(), "upstream/main does not resolve"); logged == tc.upRef {
				t.Errorf("log says upstream/main does not resolve = %v, want %v:\n%s", logged, !tc.upRef, w.log.String())
			}
			if got := w.branches(t); slices.Contains(got, stopSeat.Branch) {
				t.Errorf("branches %v still hold %s", got, stopSeat.Branch)
			}
		})
	}
}

// A stop whose push the ls-remote read-back confirms leaves the worktree
// detached at origin's main with no local branch, and the hand-back that ran
// before still names the pushed branch.
func TestStop_ConfirmedPushResetsTheWorktreeToOriginMain(t *testing.T) {
	t.Parallel()
	w := newResetWorld(t)
	if got := w.branches(t); !slices.Contains(got, stopSeat.Branch) {
		t.Fatalf("setup: branches %v lack %s", got, stopSeat.Branch)
	}
	f := newOverrunFake(20*time.Minute, stopSeat)
	s := f.seams()
	s.push = func(seat overrunSeat) error {
		f.calls = append(f.calls, "push "+seat.Rig+"/"+seat.Polecat)
		return w.d.overrunPushBranch(seat)
	}
	s.resetWorktree = func(seat overrunSeat) error {
		f.calls = append(f.calls, "reset-worktree "+seat.Rig+"/"+seat.Polecat)
		return w.d.overrunResetWorktree(seat)
	}

	w.d.runOverrunGuard(s)

	if got := w.f.Ref(w.origin, "refs/heads/"+stopSeat.Branch); got != w.tip {
		t.Fatalf("origin holds %q for the branch, want the seat's tip %s", got, w.tip)
	}
	handBack := slices.Index(f.calls, "hand-back gastown/capable")
	reset := slices.Index(f.calls, "reset-worktree gastown/capable")
	record := slices.Index(f.calls, "record-cleanup gastown/capable")
	if handBack < 0 || reset < handBack || record < reset {
		t.Errorf("calls = %q, want hand-back, then reset-worktree, then record-cleanup", f.calls)
	}
	if len(f.handedBack) != 1 || !strings.HasPrefix(f.handedBack[0], "gt-aaa11 "+stopSeat.Branch+" ") {
		t.Errorf("hand-back %q, want one naming the pushed branch %s", f.handedBack, stopSeat.Branch)
	}
	g := w.git()
	if branch, _ := g.CurrentBranch(); branch != "" && branch != "HEAD" {
		t.Errorf("worktree is on branch %q, want detached", branch)
	}
	if head, err := g.Rev("HEAD"); err != nil || head != w.baseSHA {
		t.Errorf("HEAD = %q (%v), want origin/main %s", head, err, w.baseSHA)
	}
	if got := w.branches(t); slices.Contains(got, stopSeat.Branch) {
		t.Errorf("branches %v still hold %s", got, stopSeat.Branch)
	}
	if _, err := os.Stat(filepath.Join(w.work, "work.txt")); !os.IsNotExist(err) {
		t.Errorf("the branch's file is still in the worktree (stat err %v)", err)
	}
	if st, _ := readOverrunState(w.d.config.TownRoot, "gt-aaa11"); st.StoppedAt.IsZero() {
		t.Errorf("state %+v, want the stop finished", st)
	}
}

// A stop whose push failed, or was given up on, leaves the worktree and its
// branch exactly as they were: the reset is never reached.
func TestStop_FailedPushLeavesTheWorktreeAndBranch(t *testing.T) {
	t.Parallel()
	w := newResetWorld(t)
	f := newOverrunFake(20*time.Minute, stopSeat)
	s := f.seams()
	s.push = func(seat overrunSeat) error {
		f.calls = append(f.calls, "push "+seat.Rig+"/"+seat.Polecat)
		return errors.New("remote unreachable")
	}
	s.resetWorktree = func(seat overrunSeat) error {
		f.calls = append(f.calls, "reset-worktree "+seat.Rig+"/"+seat.Polecat)
		return w.d.overrunResetWorktree(seat)
	}

	w.d.runOverrunGuard(s)
	for i := 2; i <= overrunPushMaxAttempts; i++ {
		f.seats = nil
		f.now = f.now.Add(time.Minute)
		w.d.runOverrunGuard(s)
	}

	if slices.Contains(f.calls, "reset-worktree gastown/capable") {
		t.Fatalf("calls = %q, want no reset after a push that failed", f.calls)
	}
	st, _ := readOverrunState(w.d.config.TownRoot, "gt-aaa11")
	if !st.PushGaveUp {
		t.Fatalf("state %+v, want the push given up on", st)
	}
	g := w.git()
	if head, _ := g.Rev("HEAD"); head != w.tip {
		t.Errorf("HEAD = %s, want the seat's tip %s", head, w.tip)
	}
	if got := w.branches(t); !slices.Contains(got, stopSeat.Branch) {
		t.Errorf("branches %v lost %s", got, stopSeat.Branch)
	}
	if _, err := os.Stat(filepath.Join(w.work, "work.txt")); err != nil {
		t.Errorf("the seat's file is gone: %v", err)
	}
}

// The reset itself confirms the push: origin must hold the branch at the
// worktree's HEAD, read back now. A branch origin lacks, holds at another
// commit, or cannot be asked about leaves the worktree alone.
func TestOverrunResetWorktree_NeedsOriginToHoldTheBranchTip(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		prep func(t *testing.T, w *resetWorld)
		// wantLog is the refusal the reset logs.
		wantLog string
		// recordCalls has the reset ask a handle that records the comparisons,
		// and a row without compares then asserts it asked git none of them.
		recordCalls bool
		// compares marks a row that drives a comparison with recordCalls set:
		// the handle must have seen a call. Without that check the zero-call
		// row above passes when the recording handle was never installed.
		compares bool
	}{
		{"origin lacks the branch", func(*testing.T, *resetWorld) {}, "origin does not hold", false, false},
		{"origin holds no branch, so git is asked nothing", func(*testing.T, *resetWorld) {}, "origin does not hold", true, false},
		{"origin holds another commit", func(t *testing.T, w *resetWorld) {
			w.f.Commit(t, w.origin, stopSeat.Branch, "someone else's", map[string]string{"x.txt": "x\n"})
		}, "origin does not hold", false, false},
		{"origin holds another commit, so git is asked to compare it", func(t *testing.T, w *resetWorld) {
			w.f.Commit(t, w.origin, stopSeat.Branch, "someone else's", map[string]string{"x.txt": "x\n"})
		}, "origin does not hold", true, true},
		{"origin cannot be asked", func(t *testing.T, w *resetWorld) {
			w.f.RemoveRemote(t, w.work, "origin")
		}, "origin does not hold", false, false},
		{"the worktree holds uncommitted work", func(t *testing.T, w *resetWorld) {
			if err := w.git().Push("origin", w.tip+":refs/heads/"+stopSeat.Branch, false); err != nil {
				t.Fatal(err)
			}
			writeWorkFiles(t, w.work, map[string]string{"dirty.txt": "unsaved\n"})
		}, "worktree is", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newResetWorld(t)
			tc.prep(t, w)
			var rec *resetRecordingGit
			if tc.recordCalls {
				rec = w.recordGit(nil)
			}

			if err := w.d.overrunResetWorktree(stopSeat); err != nil {
				t.Fatalf("reset: %v, want nil (nothing to reset is not a failure)", err)
			}

			if tc.recordCalls {
				switch {
				case tc.compares && len(rec.calls) == 0:
					t.Errorf("reset made no comparison the recording handle saw, so the recording wrapper is not in the path")
				case !tc.compares && len(rec.calls) != 0:
					t.Errorf("reset asked git %v for an origin that holds no branch, want no comparison", rec.calls)
				}
			}
			if !strings.Contains(w.log.String(), tc.wantLog) {
				t.Errorf("log does not carry the refusal %q:\n%s", tc.wantLog, w.log.String())
			}
			if head, _ := w.git().Rev("HEAD"); head != w.tip {
				t.Errorf("HEAD = %s, want the seat's tip %s", head, w.tip)
			}
			if got := w.branches(t); !slices.Contains(got, stopSeat.Branch) {
				t.Errorf("branches %v lost %s", got, stopSeat.Branch)
			}
		})
	}
}

// Origin's tip may be a descendant of the worktree tip: the tip is in origin's
// history, so the push step counts that as done and the reset confirms it the
// same way, detaching the worktree and dropping the branch. The worktree never
// fetched that commit, so the reset fetches it before comparing. The exact-tip
// comparison left such a seat behind (gt-czoguq, gt-7rv1ee on 2026-11-19).
func TestOverrunResetOriginDescendant(t *testing.T) {
	t.Parallel()
	w := newResetWorld(t)
	if err := w.git().Push("origin", w.tip+":refs/heads/"+stopSeat.Branch, false); err != nil {
		t.Fatal(err)
	}
	w.f.Commit(t, w.origin, stopSeat.Branch, "someone's later work", map[string]string{"later.txt": "later\n"})

	if err := w.d.overrunResetWorktree(stopSeat); err != nil {
		t.Fatalf("reset: %v, want nil", err)
	}

	if strings.Contains(w.log.String(), "origin does not hold") {
		t.Errorf("log says origin does not hold the branch:\n%s", w.log.String())
	}
	g := w.git()
	if branch, _ := g.CurrentBranch(); branch != "" && branch != "HEAD" {
		t.Errorf("worktree is on branch %q, want detached", branch)
	}
	if head, err := g.Rev("HEAD"); err != nil || head != w.baseSHA {
		t.Errorf("HEAD = %q (%v), want origin/main %s", head, err, w.baseSHA)
	}
	if got := w.branches(t); slices.Contains(got, stopSeat.Branch) {
		t.Errorf("branches %v still hold %s", got, stopSeat.Branch)
	}
}

// Origin may hold the tip's patches in commits of its own (a rebase or
// cherry-pick): the push step counts that as done, so the reset detaches the
// worktree, but it keeps the branch, because the commits themselves are not in
// origin and deleting the branch would drop them. The branch still points at
// the seat's tip.
func TestOverrunResetOriginPatchEquivalentKeepsTheBranch(t *testing.T) {
	t.Parallel()
	w := newResetWorld(t)
	w.f.SetRef(t, w.origin, "refs/heads/"+stopSeat.Branch, w.baseSHA)
	w.f.Commit(t, w.origin, stopSeat.Branch, "the same work, rebased", map[string]string{"work.txt": "work\n"})

	if err := w.d.overrunResetWorktree(stopSeat); err != nil {
		t.Fatalf("reset: %v, want nil", err)
	}

	if strings.Contains(w.log.String(), "origin does not hold") {
		t.Errorf("log says origin does not hold the branch:\n%s", w.log.String())
	}
	if !strings.Contains(w.log.String(), "branch "+stopSeat.Branch+" kept") {
		t.Errorf("log does not say the branch was kept:\n%s", w.log.String())
	}
	g := w.git()
	if branch, _ := g.CurrentBranch(); branch != "" && branch != "HEAD" {
		t.Errorf("worktree is on branch %q, want detached", branch)
	}
	if head, err := g.Rev("HEAD"); err != nil || head != w.baseSHA {
		t.Errorf("HEAD = %q (%v), want origin/main %s", head, err, w.baseSHA)
	}
	if head, err := g.Rev("refs/heads/" + stopSeat.Branch); err != nil || head != w.tip {
		t.Errorf("branch %s = %q (%v), want the seat's tip %s kept", stopSeat.Branch, head, err, w.tip)
	}
}

// The lines that refuse or treat a push as done name the tip the check judged
// and origin's tip, so a log reader sees whether both checks looked at the same
// commit (gt-iqe0v7).
func TestOverrunResetOriginLinesNameBothTips(t *testing.T) {
	t.Parallel()
	t.Run("reset, origin holds another commit", func(t *testing.T) {
		t.Parallel()
		w := newResetWorld(t)
		other := w.f.Commit(t, w.origin, stopSeat.Branch, "someone else's", map[string]string{"x.txt": "x\n"})

		if err := w.d.overrunResetWorktree(stopSeat); err != nil {
			t.Fatalf("reset: %v, want nil", err)
		}
		want := "origin does not hold " + stopSeat.Branch + " at " + w.tip + " (origin has " + other + ")"
		if !strings.Contains(w.log.String(), want) {
			t.Errorf("log does not name both tips, want a line containing %q:\n%s", want, w.log.String())
		}
	})
	t.Run("reset, origin lacks the branch", func(t *testing.T) {
		t.Parallel()
		w := newResetWorld(t)

		if err := w.d.overrunResetWorktree(stopSeat); err != nil {
			t.Fatalf("reset: %v, want nil", err)
		}
		want := "origin does not hold " + stopSeat.Branch + " at " + w.tip + " (origin has none)"
		if !strings.Contains(w.log.String(), want) {
			t.Errorf("log does not name the tip and origin's absence, want a line containing %q:\n%s", want, w.log.String())
		}
	})
	t.Run("push, origin holds a descendant of the tip", func(t *testing.T) {
		t.Parallel()
		w := newResetWorld(t)
		if err := w.git().Push("origin", w.tip+":refs/heads/"+stopSeat.Branch, false); err != nil {
			t.Fatal(err)
		}
		later := w.f.Commit(t, w.origin, stopSeat.Branch, "someone's later work", map[string]string{"later.txt": "later\n"})
		// The tip is only known to be in origin's history once the seat's clone
		// holds origin's commit, so the clone fetches it first.
		if err := w.git().FetchRefspecWithTimeout("origin", "refs/heads/"+stopSeat.Branch, time.Minute); err != nil {
			t.Fatal(err)
		}

		if err := w.d.overrunPushBranch(stopSeat); err != nil {
			t.Fatalf("push = %v, want the refused push treated as done", err)
		}
		want := "origin refused the push of " + stopSeat.Branch + " at " + w.tip + " as non-fast-forward (origin has " + later + ")"
		if !strings.Contains(w.log.String(), want) {
			t.Errorf("log does not name both tips, want a line containing %q:\n%s", want, w.log.String())
		}
	})
}

// An ancestry test that cannot answer is not a confirmation the branch can be
// dropped on: the patch test that confirms origin may still be answered, and git
// cherry speaks to patch identity, which a forced delete drops. The worktree is
// detached and the branch kept, its tip still resolving (gt-8wk2l7).
func TestOverrunResetWorktree_AnAncestryErrorKeepsTheBranch(t *testing.T) {
	t.Parallel()
	w := newResetWorld(t)
	w.f.SetRef(t, w.origin, "refs/heads/"+stopSeat.Branch, w.baseSHA)
	w.f.Commit(t, w.origin, stopSeat.Branch, "the same work, rebased", map[string]string{"work.txt": "work\n"})
	w.recordGit(errors.New("merge-base cannot read the objects"))

	if err := w.d.overrunResetWorktree(stopSeat); err != nil {
		t.Fatalf("reset: %v, want nil", err)
	}

	if strings.Contains(w.log.String(), "origin does not hold") {
		t.Errorf("log says origin does not hold the branch:\n%s", w.log.String())
	}
	if !strings.Contains(w.log.String(), "branch "+stopSeat.Branch+" kept") {
		t.Errorf("log does not say the branch was kept:\n%s", w.log.String())
	}
	g := w.git()
	if branch, err := g.CurrentBranch(); err != nil || (branch != "" && branch != "HEAD") {
		t.Errorf("worktree is on branch %q, want detached", branch)
	}
	if head, err := g.Rev("HEAD"); err != nil || head != w.baseSHA {
		t.Errorf("HEAD = %q (%v), want origin/main %s", head, err, w.baseSHA)
	}
	if head, err := g.Rev("refs/heads/" + stopSeat.Branch); err != nil || head != w.tip {
		t.Errorf("branch %s = %q (%v), want the seat's tip %s kept", stopSeat.Branch, head, err, w.tip)
	}
}

// A seat with no worktree has nothing to reset.
func TestOverrunResetWorktree_NoWorktreeIsNothingToReset(t *testing.T) {
	t.Parallel()
	d, _ := newOverrunDaemon(t, false)
	if err := d.overrunResetWorktree(stopSeat); err != nil {
		t.Errorf("reset of a seat with no worktree: %v, want nil", err)
	}
}

// A failed reset does not hold the release back: the seat is still retired,
// the branch is on origin, and the log says the reset failed.
func TestStop_FailedWorktreeResetStillReleasesTheSeat(t *testing.T) {
	t.Parallel()
	d, buf := newOverrunDaemon(t, false)
	f := newOverrunFake(20*time.Minute, stopSeat)
	f.resetWorktree = func(overrunSeat) error { return errors.New("checkout refused") }

	d.runOverrunGuard(f.seams())

	want := []string{"pause gastown/capable", "stop gastown/capable", "checkpoint gastown/capable", "push gastown/capable",
		"hand-back gastown/capable",
		"reset-worktree gastown/capable", "record-cleanup gastown/capable", "retire gastown/capable"}
	calls := slices.DeleteFunc(slices.Clone(f.calls), func(c string) bool { return strings.HasPrefix(c, "recheck") })
	if !slices.Equal(calls, want) {
		t.Errorf("calls = %q, want %q", f.calls, want)
	}
	if !strings.Contains(buf.String(), "worktree not reset after the push of "+stopSeat.Branch+": checkout refused") {
		t.Errorf("log lacks the reset failure:\n%s", buf.String())
	}
	if st, _ := readOverrunState(d.config.TownRoot, "gt-aaa11"); st.StoppedAt.IsZero() {
		t.Errorf("state %+v, want the stop finished", st)
	}
}
