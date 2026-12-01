package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/session"
)

// The save step (overrunSaveWork) runs on newResetWorld: the seat's worktree
// is on its kept branch, one commit ahead of origin's main and, unless a test
// pushes it, not yet on origin. origin has no such branch until one is pushed.

// saveCommits lists the commit subjects the worktree holds above base.
func (w *resetWorld) saveCommits(t *testing.T, base string) []string {
	t.Helper()
	msgs, err := w.f.Open(w.work).CommitMessages(base, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range msgs {
		got = append(got, m.Message)
	}
	return got
}

// pushKeptBranch puts the seat's tip on origin, as a stop's push would.
func (w *resetWorld) pushKeptBranch(t *testing.T) {
	t.Helper()
	if err := w.git().Push("origin", w.tip+":refs/heads/"+stopSeat.Branch, false); err != nil {
		t.Fatal(err)
	}
}

// divergeOriginBranch gives origin a different history for the kept branch: a
// commit on main's base that the seat's tip does not contain, so the seat's
// unforced push is refused and the tip adds work origin lacks.
func (w *resetWorld) divergeOriginBranch(t *testing.T) {
	t.Helper()
	w.f.SetRef(t, w.origin, "refs/heads/"+stopSeat.Branch, w.baseSHA)
	w.f.Commit(t, w.origin, stopSeat.Branch, "origin's own history", map[string]string{"origin.txt": "origin\n"})
}

func TestOverrunSaveWork_DirtyWorktreeIsOneWIPCommitPushed(t *testing.T) {
	t.Parallel()
	w := newResetWorld(t)
	writeWorkFiles(t, w.work, map[string]string{"more.txt": "more\n"})

	got, err := w.d.overrunSaveWork(stopSeat)
	if err != nil {
		t.Fatalf("save = %v, want nil", err)
	}
	head, err := w.git().Rev("HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if !got.Committed || got.Head != head {
		t.Errorf("save = %+v, want the WIP commit %s", got, head)
	}
	if msgs := w.saveCommits(t, w.tip); len(msgs) != 1 || msgs[0] != "WIP overrun stop: gt-aaa11" {
		t.Errorf("commits above the seat's tip = %q, want one WIP commit naming the bead", msgs)
	}
	if origin := w.f.Ref(w.origin, "refs/heads/"+stopSeat.Branch); origin != head {
		t.Errorf("origin holds %q for the branch, want the WIP commit %s", origin, head)
	}
}

func TestOverrunSaveWork_CleanPushedWorktreeChangesNothing(t *testing.T) {
	t.Parallel()
	w := newResetWorld(t)
	w.pushKeptBranch(t)

	got, err := w.d.overrunSaveWork(stopSeat)
	if err != nil || got != (overrunSave{}) {
		t.Errorf("save = %+v, %v; want nothing saved", got, err)
	}
	head, err := w.git().Rev("HEAD")
	if err != nil || head != w.tip {
		t.Errorf("HEAD = %s (%v), want the seat's tip %s unchanged", head, err, w.tip)
	}
	if msgs := w.saveCommits(t, w.tip); len(msgs) != 0 {
		t.Errorf("commits above the tip = %q, want none", msgs)
	}
}

// A clean worktree with a commit origin lacks is pushed as it is: no commit is
// made, and the head is the seat's own.
func TestOverrunSaveWork_UnpushedCommitIsPushedWithoutACommit(t *testing.T) {
	t.Parallel()
	w := newResetWorld(t)

	got, err := w.d.overrunSaveWork(stopSeat)
	if err != nil {
		t.Fatalf("save = %v, want nil", err)
	}
	if got.Committed || got.Head != w.tip {
		t.Errorf("save = %+v, want the seat's tip %s pushed with no WIP commit", got, w.tip)
	}
	if origin := w.f.Ref(w.origin, "refs/heads/"+stopSeat.Branch); origin != w.tip {
		t.Errorf("origin holds %q for the branch, want the tip %s", origin, w.tip)
	}
	if msgs := w.saveCommits(t, w.tip); len(msgs) != 0 {
		t.Errorf("commits above the tip = %q, want none", msgs)
	}
}

// A tip origin refused as diverged is saved to a rescue branch named for the
// kept branch and the tip's first seven characters, the name nuke's preserve
// uses: a sha-suffixed ref is new for every tip, so a second rescue of the
// seat is never a non-fast-forward. The kept branch is left as origin has it,
// and the diverged refusal is not retried.
func TestOverrunSaveRescue_DivergedTipIsSavedToARescueBranch(t *testing.T) {
	t.Parallel()
	w := newResetWorld(t)
	w.divergeOriginBranch(t)
	keptBefore := w.f.Ref(w.origin, "refs/heads/"+stopSeat.Branch)
	var pushes []recordedPush
	open := w.d.openGitFn
	w.d.openGitFn = func(dir string) daemonGit {
		return pushForceRecordingGit{daemonGit: open(dir), pushes: &pushes}
	}

	got, err := w.d.overrunSaveWork(stopSeat)

	if err != nil {
		t.Fatalf("save = %v, want the diverged tip saved to a rescue branch", err)
	}
	rescue := stopSeat.Branch + "-" + w.tip[:7]
	if got.Head != w.tip || got.Rescue != rescue {
		t.Errorf("save = %+v, want the head %s with rescue branch %s", got, w.tip, rescue)
	}
	rescueSaw := false
	for _, p := range pushes {
		if strings.HasSuffix(p.refspec, ":refs/heads/"+rescue) {
			rescueSaw = true
		}
		if p.force {
			t.Errorf("push %q was forced; want every save push unforced", p.refspec)
		}
	}
	if !rescueSaw {
		t.Errorf("pushes = %+v, want the rescue push to refs/heads/%s", pushes, rescue)
	}
	if origin := w.f.Ref(w.origin, "refs/heads/"+rescue); origin != w.tip {
		t.Errorf("origin holds %q for the rescue branch %s, want the saved head %s", origin, rescue, w.tip)
	}
	if kept := w.f.Ref(w.origin, "refs/heads/"+stopSeat.Branch); kept != keptBefore {
		t.Errorf("origin's kept branch moved from %s to %q; want it left as it was", keptBefore, kept)
	}
}

// A rescue push origin refuses too (a ref of that name already holding other
// history) is an ordinary save error: nothing is reported saved, and the stop
// retries it as it retries any refusal.
func TestOverrunSaveWork_RefusedRescuePushIsAnError(t *testing.T) {
	t.Parallel()
	w := newResetWorld(t)
	w.divergeOriginBranch(t)
	rescue := stopSeat.Branch + "-" + w.tip[:7]
	open := w.d.openGitFn
	w.d.openGitFn = func(dir string) daemonGit {
		return pushRefusingRefGit{daemonGit: open(dir), suffix: ":refs/heads/" + rescue, err: errors.New("refusing the rescue ref")}
	}

	got, err := w.d.overrunSaveWork(stopSeat)

	if err == nil {
		t.Fatalf("save = %+v, nil; want the refused rescue push named", got)
	}
	var diverged *overrunPushDivergedError
	if errors.As(err, &diverged) {
		t.Errorf("save error = %v; want an ordinary refusal, not the divergence error the rescue answers", err)
	}
	if got != (overrunSave{}) {
		t.Errorf("save result = %+v on a refused rescue push, want nothing reported as saved", got)
	}
	if origin := w.f.Ref(w.origin, "refs/heads/"+rescue); origin != "" {
		t.Errorf("origin holds %q for the rescue branch, want none: its push was refused", origin)
	}
}

// pushRefusingGit is the seat's git with its push answering the given error
// while refuse is nil or points at true, so a test can hold the stop on a push
// failure and then let it through.
type pushRefusingGit struct {
	daemonGit
	refuse *bool
	err    error
}

func (g pushRefusingGit) Push(remote, refspec string, force bool) error {
	if g.refuse == nil || *g.refuse {
		return g.err
	}
	return g.daemonGit.Push(remote, refspec, force)
}

// pushRefusingRefGit refuses the push whose refspec ends with the given suffix
// and delegates every other, so a test can refuse the rescue push alone.
type pushRefusingRefGit struct {
	daemonGit
	suffix string
	err    error
}

func (g pushRefusingRefGit) Push(remote, refspec string, force bool) error {
	if strings.HasSuffix(refspec, g.suffix) {
		return g.err
	}
	return g.daemonGit.Push(remote, refspec, force)
}

// Each refusal of the save is an error that names nothing as pushed, so the
// stop keeps the sandbox. The push refused here is a plain failure, the remote
// unreachable, not a divergent origin: that one is saved to a rescue branch.
func TestOverrunSaveWork_RefusedPushIsAnError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		dirty bool
	}{
		{name: "clean worktree with an unpushed commit", dirty: false},
		{name: "dirty worktree committed first", dirty: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newResetWorld(t)
			open := w.d.openGitFn
			w.d.openGitFn = func(dir string) daemonGit {
				return pushRefusingGit{daemonGit: open(dir), err: errors.New("remote unreachable")}
			}
			if tc.dirty {
				writeWorkFiles(t, w.work, map[string]string{"more.txt": "more\n"})
			}

			got, err := w.d.overrunSaveWork(stopSeat)
			if err == nil {
				t.Fatalf("save = %+v, nil; want the refused push named", got)
			}
			if got != (overrunSave{}) {
				t.Errorf("save result = %+v on a refused push, want nothing reported as pushed", got)
			}
			if origin := w.f.Ref(w.origin, "refs/heads/"+stopSeat.Branch); origin == w.tip {
				t.Errorf("origin moved to the seat's tip: the refused push must not land")
			}
		})
	}
}

// A worktree mid-merge is refused before anything is committed, so the
// conflict is not recorded as work and the worktree is left as it is.
func TestOverrunSaveWork_MidMergeRefusesWithoutCommitting(t *testing.T) {
	t.Parallel()
	w := newResetWorld(t)
	writeWorkFiles(t, w.work, map[string]string{"more.txt": "more\n"})
	if err := os.WriteFile(filepath.Join(w.work, ".git", "MERGE_HEAD"), []byte(strings.Repeat("0", 40)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := w.d.overrunSaveWork(stopSeat); err == nil {
		t.Fatal("save = nil, want a refusal for a worktree mid-merge")
	}
	if msgs := w.saveCommits(t, w.tip); len(msgs) != 0 {
		t.Errorf("commits above the tip = %q, want none", msgs)
	}
	if origin := w.f.Ref(w.origin, "refs/heads/"+stopSeat.Branch); origin == w.tip {
		t.Error("origin holds the branch: a refused save must not push")
	}
}

// A dirty worktree whose WIP commit cannot reach the kept branch is refused:
// a commit on a detached HEAD, or on another branch than the seat's, is not
// the branch's work.
func TestOverrunSaveWork_WIPCommitOffTheKeptBranchIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		branch string
	}{
		{name: "detached HEAD with the seat's branch named", branch: stopSeat.Branch},
		{name: "detached HEAD with no branch named", branch: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newResetWorld(t)
			if err := w.git().CheckoutDetach(w.tip); err != nil {
				t.Fatal(err)
			}
			writeWorkFiles(t, w.work, map[string]string{"more.txt": "more\n"})
			seat := stopSeat
			seat.Branch = tc.branch

			if _, err := w.d.overrunSaveWork(seat); err == nil {
				t.Fatal("save = nil, want a refusal: the WIP commit is not on the kept branch")
			}
			if origin := w.f.Ref(w.origin, "refs/heads/"+stopSeat.Branch); origin != "" {
				t.Errorf("origin holds %q for the branch, want none: nothing may be pushed", origin)
			}
		})
	}
}

// A CLEAN worktree whose HEAD is off the kept branch is saved only when the
// branch already holds HEAD's commits. With the branch equal to origin, comparing
// the branch ref alone would call the seat saved while commits reachable only
// from HEAD are lost with the sandbox.
func TestOverrunSaveWork_CleanDetachedHeadIsSavedOnlyIfTheBranchHoldsIt(t *testing.T) {
	t.Parallel()
	t.Run("commits only HEAD holds are refused", func(t *testing.T) {
		t.Parallel()
		w := newResetWorld(t)
		w.pushKeptBranch(t)
		if err := w.git().CheckoutDetach(w.tip); err != nil {
			t.Fatal(err)
		}
		writeWorkFiles(t, w.work, map[string]string{"only-head.txt": "only head\n"})
		if w.d.checkpointWorktreeAs(w.work, stopSeat.Rig, stopSeat.Polecat, "work on a detached head") != checkpointCreated {
			t.Fatal("setup: the commit on the detached HEAD was not created")
		}

		got, err := w.d.overrunSaveWork(stopSeat)
		if err == nil {
			t.Fatalf("save = %+v, nil; want a refusal: HEAD holds a commit the kept branch lacks", got)
		}
		if got != (overrunSave{}) {
			t.Errorf("save result = %+v on a refusal, want nothing reported as saved", got)
		}
	})
	t.Run("a HEAD the branch already holds is saved", func(t *testing.T) {
		t.Parallel()
		w := newResetWorld(t)
		w.pushKeptBranch(t)
		if err := w.git().CheckoutDetach(w.baseSHA); err != nil {
			t.Fatal(err)
		}

		got, err := w.d.overrunSaveWork(stopSeat)
		if err != nil || got != (overrunSave{}) {
			t.Errorf("save = %+v, %v; want nothing to save: the branch holds HEAD", got, err)
		}
	})
}

// unreadableRefGit is the seat's git with one read failing: the current branch,
// or the head of the ref failRev names. Every other call goes to the fake.
type unreadableRefGit struct {
	daemonGit
	failCurrentBranch bool
	failRev           string
}

func (g unreadableRefGit) CurrentBranch() (string, error) {
	if g.failCurrentBranch {
		return "", errors.New("current branch unreadable")
	}
	return g.daemonGit.CurrentBranch()
}

func (g unreadableRefGit) Rev(ref string) (string, error) {
	if g.failRev != "" && ref == g.failRev {
		return "", errors.New("ref unreadable")
	}
	return g.daemonGit.Rev(ref)
}

// A branch the save cannot read is an error, never a clean worktree: the save
// would otherwise report nothing saved and the sandbox would go.
func TestOverrunSaveWork_UnreadableBranchIsAnError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		seat string
		read unreadableRefGit
	}{
		{name: "current branch unreadable", seat: "", read: unreadableRefGit{failCurrentBranch: true}},
		{name: "kept branch head unreadable", seat: stopSeat.Branch, read: unreadableRefGit{failRev: "refs/heads/" + stopSeat.Branch}},
		{name: "HEAD unreadable on a clean worktree", seat: stopSeat.Branch, read: unreadableRefGit{failRev: "HEAD"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newResetWorld(t)
			open := w.d.openGitFn
			w.d.openGitFn = func(dir string) daemonGit {
				read := tc.read
				read.daemonGit = open(dir)
				return read
			}
			seat := stopSeat
			seat.Branch = tc.seat

			if _, err := w.d.overrunSaveWork(seat); err == nil {
				t.Fatal("save = nil, want the unreadable branch to be refused")
			}
		})
	}
}

// The stop saves the seat's work before it stops the session and before it
// removes the sandbox, so the pushed WIP commit is on origin when the seat
// stops, and the hand-back's comment names the pushed head.
func TestOverrunStop_SaveRunsBeforeTheSessionStopAndTheSandbox(t *testing.T) {
	t.Parallel()
	w := newResetWorld(t)
	writeWorkFiles(t, w.work, map[string]string{"more.txt": "more\n"})

	f := newOverrunFake(20*time.Minute, stopSeat)
	f.removeSandbox = func(overrunSeat) error { return nil }
	s := f.seams()
	s.saveWork = func(seat overrunSeat) (overrunSave, error) {
		f.calls = append(f.calls, "save "+seat.Rig+"/"+seat.Polecat)
		return w.d.overrunSaveWork(seat)
	}
	stopSession := s.stopSession
	var onOriginAtStop string
	s.stopSession = func(seat overrunSeat) error {
		onOriginAtStop = w.f.Ref(w.origin, "refs/heads/"+stopSeat.Branch)
		return stopSession(seat)
	}

	w.d.runOverrunGuard(s)

	save := slices.Index(f.calls, "save gastown/capable")
	stop := slices.Index(f.calls, "stop gastown/capable")
	sandbox := slices.Index(f.calls, "sandbox gastown/capable")
	if save < 0 || stop < save || sandbox < stop {
		t.Fatalf("calls = %q, want save, then stop, then the sandbox removal", f.calls)
	}
	head, err := w.git().Rev("HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if onOriginAtStop != head {
		t.Errorf("origin held %q when the seat stopped, want the WIP commit %s pushed before the stop", onOriginAtStop, head)
	}
	if len(f.handBackNotes) != 1 || !strings.Contains(f.handBackNotes[0], "WIP commit") || !strings.Contains(f.handBackNotes[0], head) {
		t.Errorf("hand-back note = %q, want it to name the pushed WIP commit %s", f.handBackNotes, head)
	}
}

// tickUntilSaveCap runs the guard for the ticks a refusing save holds the stop
// before its cap, asserting the bead is not handed back meanwhile, then runs the
// cap tick. A refusal that never clears parks the seat on that tick.
func tickUntilSaveCap(t *testing.T, w *resetWorld, f *overrunFake, s overrunSeams) {
	t.Helper()
	for tick := 1; tick < overrunSaveMaxAttempts; tick++ {
		w.d.runOverrunGuard(s)
		if len(f.handedBack) != 0 {
			t.Fatalf("tick %d of %d: hand-backs %q; want the stop held until the cap",
				tick, overrunSaveMaxAttempts, f.handedBack)
		}
	}
	w.d.runOverrunGuard(s)
}

// A refused save holds the stop: nothing is stopped and the bead is not handed
// back, and the next tick saves again. When the refusal clears the save lands,
// the stop finishes, and the refusal is no longer recorded.
func TestOverrunStop_RefusedSaveIsRetriedOnTheNextTick(t *testing.T) {
	t.Parallel()
	w := newResetWorld(t)
	writeWorkFiles(t, w.work, map[string]string{"more.txt": "more\n"})
	refuse := true
	open := w.d.openGitFn
	w.d.openGitFn = func(dir string) daemonGit {
		return pushRefusingGit{daemonGit: open(dir), refuse: &refuse, err: errors.New("remote unreachable")}
	}

	f := newOverrunFake(20*time.Minute, stopSeat)
	f.removeSandbox = func(overrunSeat) error { return nil }
	s := f.seams()
	s.saveWork = w.d.overrunSaveWork

	w.d.runOverrunGuard(s)

	if len(f.stops) != 0 || len(f.handedBack) != 0 || slices.Contains(f.calls, "sandbox gastown/capable") {
		t.Fatalf("first tick: stops %q, hand-backs %q, calls %q; want the refused stop held",
			f.stops, f.handedBack, f.calls)
	}
	st, err := readOverrunState(w.d.config.TownRoot, "gt-aaa11")
	if err != nil {
		t.Fatal(err)
	}
	if !st.SavedAt.IsZero() || st.SaveFailure == "" || st.SaveFailures != 1 {
		t.Errorf("state after the refusal = SavedAt %v, SaveFailure %q, SaveFailures %d; want unset, the reason, and 1",
			st.SavedAt, st.SaveFailure, st.SaveFailures)
	}

	// The refusal clears: the next tick's push reaches origin.
	refuse = false
	w.d.runOverrunGuard(s)

	head, err := w.git().Rev("HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if got := w.f.Ref(w.origin, "refs/heads/"+stopSeat.Branch); got != head {
		t.Errorf("origin holds %q for the branch, want the saved head %s", got, head)
	}
	if !slices.Contains(f.calls, "sandbox gastown/capable") {
		t.Errorf("calls = %q, want the sandbox removed once the save landed", f.calls)
	}
	if len(f.handedBack) != 1 {
		t.Errorf("hand-backs = %q, want the stop to finish on the retry", f.handedBack)
	}
	if len(f.handBackNotes) != 1 || !strings.Contains(f.handBackNotes[0], head) {
		t.Errorf("hand-back note = %q, want it to name the saved head %s", f.handBackNotes, head)
	}
	st, err = readOverrunState(w.d.config.TownRoot, "gt-aaa11")
	if err != nil {
		t.Fatal(err)
	}
	if st.SaveFailure != "" || st.SaveFailures != 0 || st.SaveGaveUp {
		t.Errorf("state after the save landed = SaveFailure %q, SaveFailures %d, SaveGaveUp %v; want all cleared",
			st.SaveFailure, st.SaveFailures, st.SaveGaveUp)
	}
}

// A refused save, a plain push error or a refused rescue push, is retried on
// the next tick and, when it never clears, parks the seat once on the cap tick:
// stopped, sandbox kept, the reason in the hand-back note, no hand-back on later
// ticks. Each attempt counts as a refused save (gt-xfza4j).
func TestOverrunSave_RefusedSaveParksAfterTheCap(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		diverged bool
		dirty    bool
		reason   string
	}{
		{name: "a non-diverged push error", dirty: true, reason: "remote unreachable"},
		{name: "a rescue push refused too", diverged: true, reason: "rescue push"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newResetWorld(t)
			open := w.d.openGitFn
			if tc.diverged {
				w.divergeOriginBranch(t)
				rescue := ":refs/heads/" + stopSeat.Branch + "-" + w.tip[:7]
				w.d.openGitFn = func(dir string) daemonGit {
					return pushRefusingRefGit{daemonGit: open(dir), suffix: rescue, err: errors.New("refusing the rescue ref")}
				}
			} else {
				w.d.openGitFn = func(dir string) daemonGit {
					return pushRefusingGit{daemonGit: open(dir), err: errors.New("remote unreachable")}
				}
			}
			if tc.dirty {
				writeWorkFiles(t, w.work, map[string]string{"more.txt": "more\n"})
			}

			f := newOverrunFake(20*time.Minute, stopSeat)
			f.removeSandbox = func(overrunSeat) error { return nil }
			s := f.seams()
			s.saveWork = w.d.overrunSaveWork

			tickUntilSaveCap(t, w, f, s)

			if !slices.Contains(f.stops, "gastown/capable") || slices.Contains(f.calls, "sandbox gastown/capable") {
				t.Errorf("stops %q, calls %q; want the seat stopped on the cap tick and the sandbox kept", f.stops, f.calls)
			}
			if len(f.handBackNotes) != 1 || !strings.Contains(f.handBackNotes[0], "could not be saved before the stop") {
				t.Fatalf("hand-back note = %q, want the refused save named", f.handBackNotes)
			}
			st, err := readOverrunState(w.d.config.TownRoot, "gt-aaa11")
			if err != nil {
				t.Fatal(err)
			}
			if !st.SaveGaveUp || st.SaveFailures != overrunSaveMaxAttempts || !strings.Contains(st.SaveFailure, tc.reason) {
				t.Errorf("state = SaveGaveUp %v, SaveFailures %d, SaveFailure %q; want the park after %d counted refusals naming %q",
					st.SaveGaveUp, st.SaveFailures, st.SaveFailure, overrunSaveMaxAttempts, tc.reason)
			}
			if !strings.Contains(f.handBackNotes[0], st.SaveFailure) {
				t.Errorf("hand-back note = %q, want it to name the saved reason %q", f.handBackNotes[0], st.SaveFailure)
			}

			w.d.runOverrunGuard(s)
			if len(f.handedBack) != 1 {
				t.Errorf("hand-backs = %q after a later tick, want the seat parked once", f.handedBack)
			}
		})
	}
}

// countPushes makes every push of w's worktree fail with err and counts them.
func countPushes(w *resetWorld, err error) *int {
	pushes := new(int)
	open := w.d.openGitFn
	w.d.openGitFn = func(dir string) daemonGit {
		return pushCountingGit{daemonGit: open(dir), pushes: pushes, err: err}
	}
	return pushes
}

type pushCountingGit struct {
	daemonGit
	pushes *int
	err    error
}

func (g pushCountingGit) Push(remote, refspec string, force bool) error {
	*g.pushes++
	return g.err
}

// A server hook's refusal is the answer every retry gets: the save gives up on
// its first push, the seat is parked with the sandbox kept, and the refusal is
// named in the hand-back note (gt-jbk9dy).
func TestOverrunSave_HookRefusedPushParksOnTheFirstAttempt(t *testing.T) {
	t.Parallel()
	w := newResetWorld(t)
	writeWorkFiles(t, w.work, map[string]string{"more.txt": "more\n"})
	pushes := countPushes(w, errors.New("remote: REFUSED\n! [remote rejected] main -> main (pre-receive hook declined)"))

	f := newOverrunFake(20*time.Minute, stopSeat)
	f.removeSandbox = func(overrunSeat) error { return nil }
	s := f.seams()
	s.saveWork = w.d.overrunSaveWork

	w.d.runOverrunGuard(s)

	if *pushes != 1 || !slices.Contains(f.stops, "gastown/capable") || slices.Contains(f.calls, "sandbox gastown/capable") {
		t.Errorf("pushes %d, stops %q, calls %q; want one push, the seat stopped and the sandbox kept", *pushes, f.stops, f.calls)
	}
	if len(f.handBackNotes) != 1 || !strings.Contains(f.handBackNotes[0], overrunHookDeclined) {
		t.Fatalf("hand-back note = %q, want the hook's refusal named", f.handBackNotes)
	}
	st, err := readOverrunState(w.d.config.TownRoot, "gt-aaa11")
	if err != nil {
		t.Fatal(err)
	}
	if !st.SaveGaveUp || st.SaveFailures != 1 {
		t.Errorf("state = SaveGaveUp %v, SaveFailures %d; want the save given up after one attempt", st.SaveGaveUp, st.SaveFailures)
	}
}

// Any other push error keeps the retry count: the refused save holds the stop,
// and the next tick pushes again.
func TestOverrunSave_OtherPushErrorIsStillRetried(t *testing.T) {
	t.Parallel()
	w := newResetWorld(t)
	writeWorkFiles(t, w.work, map[string]string{"more.txt": "more\n"})
	pushes := countPushes(w, errors.New("remote unreachable"))

	f := newOverrunFake(20*time.Minute, stopSeat)
	f.removeSandbox = func(overrunSeat) error { return nil }
	s := f.seams()
	s.saveWork = w.d.overrunSaveWork

	w.d.runOverrunGuard(s)
	if *pushes != 1 || len(f.stops) != 0 || len(f.handedBack) != 0 {
		t.Fatalf("first tick: pushes %d, stops %q, hand-backs %q; want the refused stop held after one push", *pushes, f.stops, f.handedBack)
	}
	w.d.runOverrunGuard(s)
	if *pushes != 2 {
		t.Errorf("pushes = %d after the second tick, want the plain push error retried", *pushes)
	}
}

// A clean, pushed seat leaves the stop's comment without a note about a save.
func TestOverrunStop_CleanPushedSeatAddsNoSaveNote(t *testing.T) {
	t.Parallel()
	w := newResetWorld(t)
	w.pushKeptBranch(t)

	f := newOverrunFake(20*time.Minute, stopSeat)
	s := f.seams()
	s.saveWork = w.d.overrunSaveWork

	w.d.runOverrunGuard(s)

	if len(f.handBackNotes) != 1 || f.handBackNotes[0] != "" {
		t.Errorf("hand-back note = %q, want none", f.handBackNotes)
	}
}

// pushRecordingGit records every refspec the seat's git pushed, then delegates:
// a test reads which refs the save sent, and how many times. When refuseSuffix
// is set, a refspec ending with it answers err instead of delegating, so a test
// can fail one push alone.
type pushRecordingGit struct {
	daemonGit
	refspecs     *[]string
	refuseSuffix string
	err          error
}

func (g pushRecordingGit) Push(remote, refspec string, force bool) error {
	*g.refspecs = append(*g.refspecs, refspec)
	if g.refuseSuffix != "" && strings.HasSuffix(refspec, g.refuseSuffix) {
		return g.err
	}
	return g.daemonGit.Push(remote, refspec, force)
}

// A push that fails for any reason but a divergence is not rescued: only a
// non-fast-forward refusal sends the saved head to a rescue branch, so a plain
// failure is an error the stop retries (gt-louinm).
func TestOverrunSaveWork_PlainPushFailureIsNotRescued(t *testing.T) {
	t.Parallel()
	w := newResetWorld(t)
	var refspecs []string
	open := w.d.openGitFn
	w.d.openGitFn = func(dir string) daemonGit {
		return pushRecordingGit{daemonGit: open(dir), refspecs: &refspecs,
			refuseSuffix: ":refs/heads/" + stopSeat.Branch, err: errors.New("remote unreachable")}
	}

	if _, err := w.d.overrunSaveWork(stopSeat); err == nil {
		t.Fatal("save = nil; want the plain push failure named")
	}
	rescue := ":refs/heads/" + overrunRescueBranch(stopSeat.Branch, w.tip)
	for _, refspec := range refspecs {
		if strings.HasSuffix(refspec, rescue) {
			t.Errorf("refspecs pushed = %q, want no push of %s: a plain push error is not a divergence", refspecs, rescue)
		}
	}
}

// pushForceRecordingGit records every push's refspec and force flag, then
// delegates, so a test reads whether the save forced a push.
type pushForceRecordingGit struct {
	daemonGit
	pushes *[]recordedPush
}

type recordedPush struct {
	refspec string
	force   bool
}

func (g pushForceRecordingGit) Push(remote, refspec string, force bool) error {
	*g.pushes = append(*g.pushes, recordedPush{refspec: refspec, force: force})
	return g.daemonGit.Push(remote, refspec, force)
}

// A save that rescued a diverged tip counts as done on the first attempt, not
// after five: the stop removes the sandbox and hands the bead back in one tick,
// the note names the rescue branch and its sha, and the kept branch is pushed
// once (the save's refused attempt) and never again.
func TestOverrunStop_RescuedSaveCountsDoneOnTheFirstAttempt(t *testing.T) {
	t.Parallel()
	w := newResetWorld(t)
	w.divergeOriginBranch(t)
	writeWorkFiles(t, w.work, map[string]string{"more.txt": "more\n"})
	var refspecs []string
	open := w.d.openGitFn
	w.d.openGitFn = func(dir string) daemonGit {
		return pushRecordingGit{daemonGit: open(dir), refspecs: &refspecs}
	}

	f := newOverrunFake(20*time.Minute, stopSeat)
	f.removeSandbox = func(overrunSeat) error { return nil }
	s := f.seams()
	s.saveWork = w.d.overrunSaveWork

	w.d.runOverrunGuard(s)

	head, err := w.git().Rev("HEAD")
	if err != nil {
		t.Fatal(err)
	}
	rescue := stopSeat.Branch + "-" + head[:7]
	if len(f.handedBack) != 1 {
		t.Fatalf("hand-backs = %q after one tick, want the save counted as done and the bead handed back once", f.handedBack)
	}
	if !slices.Contains(f.calls, "sandbox gastown/capable") {
		t.Errorf("calls = %q, want the sandbox removed: the save counts as done", f.calls)
	}
	if note := f.handBackNotes[0]; !strings.Contains(note, rescue) || !strings.Contains(note, head) {
		t.Errorf("hand-back note = %q, want it to name the rescue branch %s and its sha %s", note, rescue, head)
	}
	if got := w.f.Ref(w.origin, "refs/heads/"+rescue); got != head {
		t.Errorf("origin holds %q for the rescue branch %s, want the saved head %s", got, rescue, head)
	}
	if kept := w.f.Ref(w.origin, "refs/heads/"+stopSeat.Branch); kept == head {
		t.Error("origin's kept branch holds the saved head: it must be left as origin had it")
	}
	keptPushes := 0
	for _, refspec := range refspecs {
		if strings.HasSuffix(refspec, ":refs/heads/"+stopSeat.Branch) {
			keptPushes++
		}
	}
	if keptPushes != 1 {
		t.Errorf("the kept branch was pushed %d times (%q), want the save's one refused attempt and no retry", keptPushes, refspecs)
	}
	if len(f.pushed) != 0 {
		t.Errorf("the stop's push step pushed %q, want none: the work is already on origin at the rescue branch", f.pushed)
	}
	st, err := readOverrunState(w.d.config.TownRoot, "gt-aaa11")
	if err != nil {
		t.Fatal(err)
	}
	if st.SavedAt.IsZero() || st.SaveFailures != 0 || st.SaveGaveUp || st.SavedHead != head || st.SaveRescue != rescue {
		t.Errorf("state = SavedAt %v, SaveFailures %d, SaveGaveUp %v, SavedHead %q, SaveRescue %q; want the rescue recorded with the save done",
			st.SavedAt, st.SaveFailures, st.SaveGaveUp, st.SavedHead, st.SaveRescue)
	}
}

// A clean worktree whose tip origin refused as diverged gets the rescue note
// without the WIP-commit sentence: this save made no commit.
func TestOverrunStop_RescuedCleanTipNoteNamesNoWIPCommit(t *testing.T) {
	t.Parallel()
	w := newResetWorld(t)
	w.divergeOriginBranch(t)

	f := newOverrunFake(20*time.Minute, stopSeat)
	f.removeSandbox = func(overrunSeat) error { return nil }
	s := f.seams()
	s.saveWork = w.d.overrunSaveWork

	w.d.runOverrunGuard(s)

	rescue := stopSeat.Branch + "-" + w.tip[:7]
	if len(f.handBackNotes) != 1 {
		t.Fatalf("hand-backs = %q, want the bead handed back once", f.handedBack)
	}
	note := f.handBackNotes[0]
	if !strings.Contains(note, rescue) || !strings.Contains(note, w.tip) {
		t.Errorf("hand-back note = %q, want it to name the rescue branch %s and its sha %s", note, rescue, w.tip)
	}
	if strings.Contains(note, "WIP commit") {
		t.Errorf("hand-back note = %q, want no WIP-commit sentence: the worktree was clean", note)
	}
}

// The save runs once per stop: a stop whose session stop failed is retried on
// a later tick, and the work is not saved again.
func TestOverrunStop_SaveRunsOnceAcrossAFailedSessionStop(t *testing.T) {
	t.Parallel()
	w := newResetWorld(t)
	writeWorkFiles(t, w.work, map[string]string{"more.txt": "more\n"})

	f := newOverrunFake(20*time.Minute, stopSeat)
	f.failOn = map[string]error{"stop": errors.New("supervisor unavailable")}
	s := f.seams()
	saves := 0
	s.saveWork = func(seat overrunSeat) (overrunSave, error) {
		saves++
		return w.d.overrunSaveWork(seat)
	}

	w.d.runOverrunGuard(s)
	if len(f.handedBack) != 0 {
		t.Fatalf("setup: first tick handed back %q, want the stop to fail", f.handedBack)
	}
	f.failOn = nil
	w.d.runOverrunGuard(s)

	if saves != 1 {
		t.Errorf("save ran %d times across the stop's ticks, want once", saves)
	}
	if len(f.handedBack) != 1 {
		t.Errorf("hand-backs = %q, want the stop to finish on the retry", f.handedBack)
	}
}

// A worktree the save cannot resolve is a refused save, never a clean one: the
// save would otherwise report nothing to save and the sandbox would go.
func TestOverrunSaveWork_UnresolvableWorktreeIsAnError(t *testing.T) {
	t.Parallel()
	w := newResetWorld(t)
	if err := os.RemoveAll(w.work); err != nil {
		t.Fatal(err)
	}

	if _, err := w.d.overrunSaveWork(stopSeat); err == nil {
		t.Fatal("save = nil, want the unresolvable worktree refused")
	}
}

// A refused save of an unresolvable worktree keeps the sandbox, as any refused
// save does: the stop is held until the cap, then hands the bead back with the
// refusal named.
func TestOverrunStop_UnresolvableWorktreeKeepsTheSandbox(t *testing.T) {
	t.Parallel()
	w := newResetWorld(t)
	if err := os.RemoveAll(w.work); err != nil {
		t.Fatal(err)
	}

	f := newOverrunFake(20*time.Minute, stopSeat)
	f.removeSandbox = func(overrunSeat) error { return nil }
	s := f.seams()
	s.saveWork = w.d.overrunSaveWork

	tickUntilSaveCap(t, w, f, s)

	if slices.Contains(f.calls, "sandbox gastown/capable") {
		t.Errorf("calls = %q: the sandbox was removed though the worktree could not be saved", f.calls)
	}
	if len(f.handedBack) != 1 {
		t.Errorf("hand-backs = %q, want the bead handed back", f.handedBack)
	}
	if len(f.handBackNotes) != 1 || !strings.Contains(f.handBackNotes[0], "could not be saved before the stop") {
		t.Errorf("hand-back note = %q, want the refused save named", f.handBackNotes)
	}
}

// The save runs before the session stops, so an edit made while the session is
// still stopping is not in it. The sandbox must not go with that edit only in
// the worktree: a worktree dirty again is saved before the sandbox is removed.
func TestOverrunStop_LateEditIsSavedBeforeTheSandboxGoes(t *testing.T) {
	t.Parallel()
	w := newResetWorld(t)

	f := newOverrunFake(20*time.Minute, stopSeat)
	var headAtSandbox, originAtSandbox string
	var cleanAtSandbox bool
	f.removeSandbox = func(overrunSeat) error {
		headAtSandbox, _ = w.git().Rev("HEAD")
		originAtSandbox = w.f.Ref(w.origin, "refs/heads/"+stopSeat.Branch)
		status, err := w.git().Status()
		if err != nil {
			t.Fatal(err)
		}
		cleanAtSandbox = status.Clean
		return nil
	}
	s := f.seams()
	s.saveWork = w.d.overrunSaveWork
	stopSession := s.stopSession
	s.stopSession = func(seat overrunSeat) error {
		writeWorkFiles(t, w.work, map[string]string{"late.txt": "late\n"})
		return stopSession(seat)
	}

	w.d.runOverrunGuard(s)

	if !slices.Contains(f.calls, "sandbox gastown/capable") {
		t.Fatalf("calls = %q, want the sandbox removed", f.calls)
	}
	if !cleanAtSandbox {
		t.Errorf("worktree was dirty when the sandbox went: the late edit would be lost")
	}
	if headAtSandbox == w.tip {
		t.Errorf("head at the sandbox removal is still the seat's tip, want the late edit saved as a commit")
	}
	if originAtSandbox != headAtSandbox {
		t.Errorf("origin held %q when the sandbox went, want the head %s pushed first", originAtSandbox, headAtSandbox)
	}
}

// A late edit the save cannot push holds the stop: the sandbox, the only copy
// of that edit, is kept and the bead is not handed back.
func TestOverrunStop_LateEditThatCannotBeSavedKeepsTheSandbox(t *testing.T) {
	t.Parallel()
	w := newResetWorld(t)
	refuse := false
	open := w.d.openGitFn
	w.d.openGitFn = func(dir string) daemonGit {
		return pushRefusingGit{daemonGit: open(dir), refuse: &refuse, err: errors.New("remote unreachable")}
	}

	f := newOverrunFake(20*time.Minute, stopSeat)
	f.removeSandbox = func(overrunSeat) error { return nil }
	s := f.seams()
	s.saveWork = w.d.overrunSaveWork
	stopSession := s.stopSession
	s.stopSession = func(seat overrunSeat) error {
		writeWorkFiles(t, w.work, map[string]string{"late.txt": "late\n"})
		refuse = true
		return stopSession(seat)
	}

	w.d.runOverrunGuard(s)

	if slices.Contains(f.calls, "sandbox gastown/capable") {
		t.Errorf("calls = %q: the sandbox was removed though the late edit was not saved", f.calls)
	}
	if len(f.handedBack) != 0 {
		t.Errorf("hand-backs = %q, want the stop held with the sandbox kept", f.handedBack)
	}
}

// A late edit the re-save keeps refusing holds the stop until the cap, then parks
// the seat with the sandbox kept. The refused WIP commit stays in the worktree
// with its push undone, and the worktree then reads clean: the re-save is still
// tried on each tick, so the sandbox never goes on that unpushed commit.
func TestOverrunStop_LateEditRefusedForeverParksAfterTheCap(t *testing.T) {
	t.Parallel()
	w := newResetWorld(t)
	refuse := false
	open := w.d.openGitFn
	w.d.openGitFn = func(dir string) daemonGit {
		return pushRefusingGit{daemonGit: open(dir), refuse: &refuse, err: errors.New("remote unreachable")}
	}

	f := newOverrunFake(20*time.Minute, stopSeat)
	f.removeSandbox = func(overrunSeat) error { return nil }
	s := f.seams()
	s.saveWork = w.d.overrunSaveWork
	stopSession := s.stopSession
	s.stopSession = func(seat overrunSeat) error {
		writeWorkFiles(t, w.work, map[string]string{"late.txt": "late\n"})
		refuse = true
		return stopSession(seat)
	}

	tickUntilSaveCap(t, w, f, s)

	if slices.Contains(f.calls, "sandbox gastown/capable") {
		t.Errorf("calls = %q: the sandbox was removed with the late edit's commit unpushed", f.calls)
	}
	if len(f.handBackNotes) != 1 || !strings.Contains(f.handBackNotes[0], "could not be saved before the stop") {
		t.Errorf("hand-back note = %q, want the refused late save named", f.handBackNotes)
	}
}

// The seat's worktree in production is a linked worktree of the rig's clone: its
// .git is a file naming the clone's worktrees directory, not a .git directory of
// its own. The save commits and pushes that shape the same way.
func TestOverrunSaveWork_LinkedWorktreeIsSavedAndPushed(t *testing.T) {
	t.Parallel()
	d, _ := newOverrunDaemon(t, false)
	f := useGitfake(t, d)
	origin := filepath.Join(t.TempDir(), "origin.git")
	f.InitBare(t, origin)
	base := f.Commit(t, origin, "main", "initial", map[string]string{"a.txt": "a\n"})
	clone := filepath.Join(t.TempDir(), "clone")
	f.Clone(t, origin, clone)
	work := filepath.Join(d.config.TownRoot, stopSeat.Rig, "polecats", stopSeat.Polecat, stopSeat.Rig)
	if err := f.OpenBranchRepo(clone).WorktreeAddFromRef(work, stopSeat.Branch, base); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(work, ".git")); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("setup: .git in the linked worktree is not a file (%v, %v)", info, err)
	}
	writeWorkFiles(t, work, map[string]string{"work.txt": "work\n"})
	w := &resetWorld{d: d, f: f, origin: origin, work: work, baseSHA: base}

	if _, err := d.overrunSaveWork(stopSeat); err != nil {
		t.Fatalf("save = %v, want the linked worktree saved", err)
	}

	head, err := w.git().Rev("HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if got := w.f.Ref(origin, "refs/heads/"+stopSeat.Branch); got != head {
		t.Errorf("origin holds %q for the branch, want the WIP commit %s", got, head)
	}
	msgs := w.saveCommits(t, base)
	if len(msgs) != 1 || msgs[0] != overrunSaveMessage(stopSeat.Bead) {
		t.Errorf("commits above main = %q, want one WIP commit named for the bead", msgs)
	}
}

// statusUnreadableAfterStop is the seat's git with its status unreadable once
// the session has stopped: the late re-check (step 2a) reads the worktree then,
// and must not read an unreadable status as clean.
type statusUnreadableAfterStop struct {
	daemonGit
	stopped *bool
}

func (g statusUnreadableAfterStop) Status() (*git.GitStatus, error) {
	if *g.stopped {
		return nil, errors.New("status unreadable")
	}
	return g.daemonGit.Status()
}

// A late re-check that cannot read the worktree's status holds the stop with the
// sandbox kept: a worktree that cannot be read is not known to be clean.
func TestOverrunStop_UnreadableLateStatusKeepsTheSandbox(t *testing.T) {
	t.Parallel()
	w := newResetWorld(t)

	f := newOverrunFake(20*time.Minute, stopSeat)
	f.removeSandbox = func(overrunSeat) error { return nil }
	s := f.seams()
	s.saveWork = w.d.overrunSaveWork
	stopped := false
	open := w.d.openGitFn
	w.d.openGitFn = func(dir string) daemonGit {
		return statusUnreadableAfterStop{daemonGit: open(dir), stopped: &stopped}
	}
	stopSession := s.stopSession
	s.stopSession = func(seat overrunSeat) error {
		if err := stopSession(seat); err != nil {
			return err
		}
		stopped = true
		return nil
	}

	w.d.runOverrunGuard(s)

	if slices.Contains(f.calls, "sandbox gastown/capable") {
		t.Errorf("calls = %q: the sandbox was removed though the worktree's status was unread", f.calls)
	}
	if len(f.handedBack) != 0 {
		t.Errorf("hand-backs = %q, want the stop held with the sandbox kept", f.handedBack)
	}
}

// A late check that keeps failing counts toward the save cap: the stop holds
// with the sandbox kept on each tick before the cap, then parks the seat once.
// The note names the reason and says the check was a late one, not one before
// the stop.
func TestOverrunStop_LateDirtyCheckThatKeepsFailingParksAfterTheCap(t *testing.T) {
	t.Parallel()
	w := newResetWorld(t)

	f := newOverrunFake(20*time.Minute, stopSeat)
	f.removeSandbox = func(overrunSeat) error { return nil }
	s := f.seams()
	s.saveWork = w.d.overrunSaveWork
	stopped := false
	open := w.d.openGitFn
	w.d.openGitFn = func(dir string) daemonGit {
		return statusUnreadableAfterStop{daemonGit: open(dir), stopped: &stopped}
	}
	stopSession := s.stopSession
	s.stopSession = func(seat overrunSeat) error {
		if err := stopSession(seat); err != nil {
			return err
		}
		stopped = true
		return nil
	}

	tickUntilSaveCap(t, w, f, s)

	if slices.Contains(f.calls, "sandbox gastown/capable") {
		t.Errorf("calls = %q: the sandbox was removed though the worktree was never read", f.calls)
	}
	if len(f.handBackNotes) != 1 {
		t.Fatalf("hand-back notes = %q, want the seat parked with one note", f.handBackNotes)
	}
	note := f.handBackNotes[0]
	if !strings.Contains(note, "late check") || !strings.Contains(note, "status unreadable") {
		t.Errorf("hand-back note = %q, want the late check and its reason named", note)
	}
	if strings.Contains(note, "could not be saved before the stop") {
		t.Errorf("hand-back note = %q, want the late check named, not a refused save before the stop", note)
	}

	w.d.runOverrunGuard(s)
	if len(f.handedBack) != 1 {
		t.Errorf("hand-backs = %q after a later tick, want the seat parked once", f.handedBack)
	}
}

// A seat whose worktree cannot be resolved at the late check is refused, not
// read as clean. It counts toward the same cap, and at the cap is parked with
// the reason in the hand-back note. This is the decision for such a seat: its
// work cannot be seen, so the sandbox that may hold it is kept.
func TestOverrunStop_LateUnresolvableWorktreeParksWithItsReasonNoted(t *testing.T) {
	t.Parallel()
	w := newResetWorld(t)

	f := newOverrunFake(20*time.Minute, stopSeat)
	f.removeSandbox = func(overrunSeat) error { return nil }
	// The session stop fails on the first tick, so the save (1b) runs while the
	// worktree is still there and the late check (2a) does not run yet.
	f.failOn = map[string]error{"stop": errors.New("supervisor unavailable")}
	s := f.seams()
	s.saveWork = w.d.overrunSaveWork

	w.d.runOverrunGuard(s)
	if len(f.handedBack) != 0 || slices.Contains(f.calls, "sandbox gastown/capable") {
		t.Fatalf("setup: first tick handed back %q, calls %q; want the stop held before the late check", f.handedBack, f.calls)
	}
	if err := os.RemoveAll(w.work); err != nil {
		t.Fatal(err)
	}
	f.failOn = nil

	tickUntilSaveCap(t, w, f, s)

	if slices.Contains(f.calls, "sandbox gastown/capable") {
		t.Errorf("calls = %q: the sandbox was removed though its worktree could not be seen", f.calls)
	}
	if len(f.handBackNotes) != 1 {
		t.Fatalf("hand-back notes = %q, want the seat parked with one note", f.handBackNotes)
	}
	note := f.handBackNotes[0]
	if !strings.Contains(note, "late check") || !strings.Contains(note, "cannot be resolved") {
		t.Errorf("hand-back note = %q, want the late check and the unresolvable worktree named", note)
	}
	if strings.Contains(note, "could not be saved before the stop") {
		t.Errorf("hand-back note = %q, want the late check named, not a refused save before the stop", note)
	}

	w.d.runOverrunGuard(s)
	if len(f.handedBack) != 1 {
		t.Errorf("hand-backs = %q after a later tick, want the seat parked once", f.handedBack)
	}
}

// The late re-check of a worktree it cannot resolve is an error, never a clean
// answer that would let the sandbox go.
func TestOverrunWorktreeDirty_UnresolvableWorktreeIsAnError(t *testing.T) {
	t.Parallel()
	w := newResetWorld(t)
	if err := os.RemoveAll(w.work); err != nil {
		t.Fatal(err)
	}

	if _, err := w.d.overrunWorktreeDirty(stopSeat); err == nil {
		t.Fatal("dirty = nil error, want the unresolvable worktree refused")
	}
}

// TestOverrunSaveStage_ClassifiesEachReturn: the save names the step that failed
// through an overrunSaveStageError: "commit" for a refused WIP commit, "push" for
// a WIP commit that cannot reach the kept branch and for a refused push or rescue
// push, and no stage for a failure that is neither (gt-98tbow).
func TestOverrunSaveStage_ClassifiesEachReturn(t *testing.T) {
	t.Parallel()
	refuse := func(w *resetWorld, git func(daemonGit) daemonGit) {
		open := w.d.openGitFn
		w.d.openGitFn = func(dir string) daemonGit { return git(open(dir)) }
	}
	detach := func(t *testing.T, w *resetWorld) {
		t.Helper()
		if err := w.git().CheckoutDetach(w.tip); err != nil {
			t.Fatal(err)
		}
		writeWorkFiles(t, w.work, map[string]string{"more.txt": "more\n"})
	}
	for _, tc := range []struct {
		name  string
		want  string
		setup func(t *testing.T, w *resetWorld, seat *overrunSeat)
	}{
		{name: "a worktree mid-merge", want: "commit", setup: func(t *testing.T, w *resetWorld, _ *overrunSeat) {
			writeWorkFiles(t, w.work, map[string]string{"more.txt": "more\n"})
			if err := os.WriteFile(filepath.Join(w.work, ".git", "MERGE_HEAD"), []byte(strings.Repeat("0", 40)+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a WIP commit off the kept branch", want: "push", setup: func(t *testing.T, w *resetWorld, _ *overrunSeat) { detach(t, w) }},
		{name: "a WIP commit on no branch", want: "push", setup: func(t *testing.T, w *resetWorld, seat *overrunSeat) { detach(t, w); seat.Branch = "" }},
		{name: "a refused push", want: "push", setup: func(t *testing.T, w *resetWorld, _ *overrunSeat) {
			refuse(w, func(g daemonGit) daemonGit {
				return pushRefusingGit{daemonGit: g, err: errors.New("remote unreachable")}
			})
		}},
		{name: "a refused rescue push", want: "push", setup: func(t *testing.T, w *resetWorld, _ *overrunSeat) {
			w.divergeOriginBranch(t)
			suffix := ":refs/heads/" + stopSeat.Branch + "-" + w.tip[:7]
			refuse(w, func(g daemonGit) daemonGit {
				return pushRefusingRefGit{daemonGit: g, suffix: suffix, err: errors.New("refused")}
			})
		}},
		{name: "an unreadable current branch", setup: func(t *testing.T, w *resetWorld, seat *overrunSeat) {
			refuse(w, func(g daemonGit) daemonGit { return unreadableRefGit{daemonGit: g, failCurrentBranch: true} })
			seat.Branch = ""
		}},
		{name: "an unreadable kept branch head", setup: func(t *testing.T, w *resetWorld, _ *overrunSeat) {
			refuse(w, func(g daemonGit) daemonGit {
				return unreadableRefGit{daemonGit: g, failRev: "refs/heads/" + stopSeat.Branch}
			})
		}},
		{name: "commits only HEAD holds", setup: func(t *testing.T, w *resetWorld, _ *overrunSeat) {
			w.pushKeptBranch(t)
			detach(t, w)
			w.d.checkpointWorktreeAs(w.work, stopSeat.Rig, stopSeat.Polecat, "work on a detached head")
		}},
		{name: "an unresolvable worktree", setup: func(t *testing.T, w *resetWorld, _ *overrunSeat) {
			if err := os.RemoveAll(w.work); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newResetWorld(t)
			seat := stopSeat
			tc.setup(t, w, &seat)

			_, err := w.d.overrunSaveWork(seat)

			if err == nil {
				t.Fatal("save = nil, want the failure")
			}
			if got := overrunFailedStage(err); got != tc.want {
				t.Errorf("stage = %q, want %q (error %v)", got, tc.want, err)
			}
			if tc.want != "" && errors.Unwrap(err) == nil {
				t.Errorf("the stage error does not unwrap to the failure it names: %v", err)
			}
		})
	}
	t.Run("a vanished sandbox keeps errSandboxGone and no stage", func(t *testing.T) {
		t.Parallel()
		d, _ := overrunSandboxGoneFixture(t)
		_, err := d.overrunSaveWork(stopSeat)
		if !errors.Is(err, errSandboxGone) || overrunFailedStage(err) != "" {
			t.Errorf("save error = %v with stage %q, want errSandboxGone and no stage", err, overrunFailedStage(err))
		}
	})
}

// TestOverrunSaveStageError_ErrorIsTheWrappedText: the stage error's text is the
// failure it wraps, unchanged. The stop logs Error(), and the hand-back note
// quotes it for the same failure, so a stage prefixed onto the text would report
// one failure two ways (gt-5cpjpt).
func TestOverrunSaveStageError_ErrorIsTheWrappedText(t *testing.T) {
	t.Parallel()
	err := &overrunSaveStageError{Stage: "push", Err: errors.New("origin refused")}
	if got := err.Error(); got != "origin refused" {
		t.Errorf("Error() = %q, want the wrapped text %q", got, "origin refused")
	}
}

// TestOverrunSaveStageError_StageSurvivesASecondWrap: a caller may wrap a save
// failure again with %w before it reaches the note, and the stage is still read
// through both wraps; a plain error names no stage (gt-5cpjpt).
func TestOverrunSaveStageError_StageSurvivesASecondWrap(t *testing.T) {
	t.Parallel()
	se := &overrunSaveStageError{Stage: "push", Err: errors.New("origin refused")}
	wrapped := fmt.Errorf("saving %s: %w", "nux", se)
	wrapped = fmt.Errorf("stopping %s: %w", "nux", wrapped)
	if got := overrunFailedStage(wrapped); got != "push" {
		t.Errorf("overrunFailedStage(twice wrapped) = %q, want %q", got, "push")
	}
	if got := overrunFailedStage(errors.New("plain")); got != "" {
		t.Errorf("overrunFailedStage(plain) = %q, want no stage", got)
	}
}

// TestOverrunSaveStage_StateFollowsTheLastFailure: the stop's state holds the
// stage of the latest refusal and no stale one: a push refusal reads "push", a
// later success clears it, and so does a late check that cannot read the worktree.
func TestOverrunSaveStage_StateFollowsTheLastFailure(t *testing.T) {
	t.Parallel()
	stage := func(t *testing.T, w *resetWorld) string {
		t.Helper()
		st, err := readOverrunState(w.d.config.TownRoot, "gt-aaa11")
		if err != nil {
			t.Fatal(err)
		}
		return st.SaveStage
	}
	t.Run("a later success clears a push stage", func(t *testing.T) {
		t.Parallel()
		w := newResetWorld(t)
		writeWorkFiles(t, w.work, map[string]string{"more.txt": "more\n"})
		refuse := true
		open := w.d.openGitFn
		w.d.openGitFn = func(dir string) daemonGit {
			return pushRefusingGit{daemonGit: open(dir), refuse: &refuse, err: errors.New("remote unreachable")}
		}
		f := newOverrunFake(20*time.Minute, stopSeat)
		f.removeSandbox = func(overrunSeat) error { return nil }
		s := f.seams()
		s.saveWork = w.d.overrunSaveWork

		w.d.runOverrunGuard(s)
		if got := stage(t, w); got != "push" {
			t.Fatalf("stage after the refused push = %q, want push", got)
		}
		refuse = false
		w.d.runOverrunGuard(s)
		if got := stage(t, w); got != "" {
			t.Errorf("stage after the save landed = %q, want it cleared", got)
		}
	})
	t.Run("a late check that cannot read the worktree clears a push stage", func(t *testing.T) {
		t.Parallel()
		w := newResetWorld(t)
		refuse, unreadable := false, false
		open := w.d.openGitFn
		w.d.openGitFn = func(dir string) daemonGit {
			return pushRefusingGit{daemonGit: statusUnreadableAfterStop{daemonGit: open(dir), stopped: &unreadable}, refuse: &refuse, err: errors.New("remote unreachable")}
		}
		f := newOverrunFake(20*time.Minute, stopSeat)
		f.removeSandbox = func(overrunSeat) error { return nil }
		s := f.seams()
		s.saveWork = w.d.overrunSaveWork
		stopSession := s.stopSession
		s.stopSession = func(seat overrunSeat) error {
			writeWorkFiles(t, w.work, map[string]string{"late.txt": "late\n"})
			refuse = true
			return stopSession(seat)
		}

		w.d.runOverrunGuard(s)
		if got := stage(t, w); got != "push" {
			t.Fatalf("stage after the refused late save = %q, want push", got)
		}
		refuse, unreadable = false, true
		w.d.runOverrunGuard(s)
		if got := stage(t, w); got != "" {
			t.Errorf("stage after the unreadable late check = %q, want it cleared", got)
		}
	})
}

// TestOverrunSaveStage_LateResaveSuccessClearsAPushStage: a late re-save refused
// on one tick reads stage "push", and the re-save that lands on a later tick
// clears it.
func TestOverrunSaveStage_LateResaveSuccessClearsAPushStage(t *testing.T) {
	t.Parallel()
	w := newResetWorld(t)
	refuse := false
	open := w.d.openGitFn
	w.d.openGitFn = func(dir string) daemonGit {
		return pushRefusingGit{daemonGit: open(dir), refuse: &refuse, err: errors.New("remote unreachable")}
	}
	f := newOverrunFake(20*time.Minute, stopSeat)
	f.removeSandbox = func(overrunSeat) error { return nil }
	s := f.seams()
	s.saveWork = w.d.overrunSaveWork
	stopSession := s.stopSession
	s.stopSession = func(seat overrunSeat) error {
		writeWorkFiles(t, w.work, map[string]string{"late.txt": "late\n"})
		refuse = true
		return stopSession(seat)
	}
	stage := func() string {
		t.Helper()
		st, err := readOverrunState(w.d.config.TownRoot, "gt-aaa11")
		if err != nil {
			t.Fatal(err)
		}
		return st.SaveStage
	}

	w.d.runOverrunGuard(s)
	if got := stage(); got != "push" {
		t.Fatalf("stage after the refused late save = %q, want push", got)
	}
	refuse = false
	w.d.runOverrunGuard(s)
	if got := stage(); got != "" {
		t.Errorf("stage after the late save landed = %q, want it cleared", got)
	}
}

// gaveUpNote drives a stop whose push was refused to its hand-back note, with where as the sandbox lookup.
func gaveUpNote(t *testing.T, where func(overrunSeat) (string, string, error)) string {
	t.Helper()
	w := newResetWorld(t)
	open := w.d.openGitFn
	w.d.openGitFn = func(dir string) daemonGit {
		return pushRefusingGit{daemonGit: open(dir), err: errors.New("remote unreachable")}
	}
	writeWorkFiles(t, w.work, map[string]string{"more.txt": "more\n"})
	f := newOverrunFake(20*time.Minute, stopSeat)
	f.removeSandbox = func(overrunSeat) error { return nil }
	s := f.seams()
	s.saveWork = w.d.overrunSaveWork
	s.unsavedWork = where
	tickUntilSaveCap(t, w, f, s)
	if len(f.handBackNotes) != 1 {
		t.Fatalf("hand-back notes = %q, want the seat parked with one note", f.handBackNotes)
	}
	return f.handBackNotes[0]
}

// checkUnsavedText checks the added sentence, from UNSAVED WORK on, holds each want and names no
// lowercase "saved" or "safe" (the stop's own sentence may).
func checkUnsavedText(t *testing.T, note string, wants ...string) {
	t.Helper()
	i := strings.Index(note, "UNSAVED WORK")
	if i < 0 {
		t.Fatalf("hand-back note = %q, want UNSAVED WORK", note)
	}
	text := note[i:]
	for _, want := range append(wants, "do not remove") {
		if !strings.Contains(text, want) {
			t.Errorf("added text = %q, want it to contain %q", text, want)
		}
	}
	if strings.Contains(text, "saved") || strings.Contains(text, "safe") {
		t.Errorf("added text = %q, want no \"saved\" or \"safe\"", text)
	}
}

// TestOverrunSaveGaveUpText_NoteNamesThePushStage: a push that gave up says the work may be only in
// the sandbox, not to remove it, where the clone is and the rescue push.
func TestOverrunSaveGaveUpText_NoteNamesThePushStage(t *testing.T) {
	t.Parallel()
	checkUnsavedText(t, gaveUpNote(t, func(overrunSeat) (string, string, error) { return "gt-sbx", "/sandbox/clone", nil }),
		"sandbox gt-sbx", "/sandbox/clone", stopSeat.Branch, "The push failed", "remote unreachable",
		"openshell sandbox exec -n 'gt-sbx' --no-tty --no-login-shell -- git -C '/sandbox/clone' push origin HEAD:refs/heads/polecat/'capable'/'gt-aaa11'+rescue")
}

// TestOverrunSaveGaveUpText_RescueCommandQuotesEachValue: each value in the rescue command is one shell
// word, so a clone path with a space, a semicolon, a command substitution or a single quote pastes as
// one argument. The identity helper fails the semicolon row.
func TestOverrunSaveGaveUpText_RescueCommandQuotesEachValue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, workDir, quotedDir string
	}{
		{"clean path", "/sandbox/clone", `'/sandbox/clone'`},
		{"space", "/sandbox/my clone", `'/sandbox/my clone'`},
		{"semicolon", "/sandbox/x;touch /tmp/pwn", `'/sandbox/x;touch /tmp/pwn'`},
		{"command substitution", "/sandbox/$(touch /tmp/pwn)", `'/sandbox/$(touch /tmp/pwn)'`},
		{"embedded single quote", "/sandbox/it's", `'/sandbox/it'\''s'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			note := overrunUnsavedWorkText(overrunState{SaveStage: "push", SaveFailure: "remote unreachable"},
				"gt-sbx", tc.workDir, "polecat/capable/gt-aaa11", "capable", "gt-aaa11")
			want := "openshell sandbox exec -n 'gt-sbx' --no-tty --no-login-shell -- git -C " + tc.quotedDir +
				" push origin HEAD:refs/heads/polecat/'capable'/'gt-aaa11'+rescue"
			if !strings.Contains(note, want) {
				t.Errorf("note = %q, want the rescue command %q", note, want)
			}
		})
	}
}

// TestOverrunSaveGaveUpText_NoteAddsTheCommitStageCommands: a stop whose
// mid-merge worktree gave up at the commit says the commit failed and puts the
// add and commit commands before the push, because a push alone leaves that
// work behind.
func TestOverrunSaveGaveUpText_NoteAddsTheCommitStageCommands(t *testing.T) {
	t.Parallel()
	w := newResetWorld(t)
	if err := os.WriteFile(filepath.Join(w.work, ".git", "MERGE_HEAD"), []byte(strings.Repeat("0", 40)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := newOverrunFake(20*time.Minute, stopSeat)
	s := f.seams()
	s.saveWork, s.unsavedWork = w.d.overrunSaveWork, func(overrunSeat) (string, string, error) { return "gt-sbx", "/sandbox/clone", nil }
	tickUntilSaveCap(t, w, f, s)
	if len(f.handBackNotes) != 1 {
		t.Fatalf("hand-back notes = %q, want one note", f.handBackNotes)
	}
	note := f.handBackNotes[0]
	add, commit, push := "git -C '/sandbox/clone' add -A", "git -C '/sandbox/clone' commit -m ", "git -C '/sandbox/clone' push"
	checkUnsavedText(t, note, "The commit failed", add, commit, push)
	if i, j, k := strings.Index(note, add), strings.Index(note, commit), strings.Index(note, push); i < 0 || j < i || k < j {
		t.Errorf("note = %q, want the add, then the commit, then the push command", note)
	}
}

// TestOverrunSaveGaveUpText_NoteOfASavedSeatNamesNoCommitFailure: a stop whose
// save landed names neither the commit failure nor the commands that rescue it,
// and carries no UNSAVED WORK text at all.
func TestOverrunSaveGaveUpText_NoteOfASavedSeatNamesNoCommitFailure(t *testing.T) {
	t.Parallel()
	w := newResetWorld(t)
	f := newOverrunFake(20*time.Minute, stopSeat)
	s := f.seams()
	s.saveWork = w.d.overrunSaveWork
	w.d.runOverrunGuard(s)
	if len(f.handBackNotes) != 1 {
		t.Fatalf("hand-back notes = %q, want one note", f.handBackNotes)
	}
	for _, phrase := range []string{"UNSAVED WORK", "The commit failed", "add -A", "commit -m"} {
		if strings.Contains(f.handBackNotes[0], phrase) {
			t.Errorf("hand-back note = %q, want no %q", f.handBackNotes[0], phrase)
		}
	}
}

// TestOverrunSaveGaveUpText_NoteSaysTheStepIsUnknown: a failed late check leaves SaveStage empty;
// the note says the step is unknown and keeps the command.
func TestOverrunSaveGaveUpText_NoteSaysTheStepIsUnknown(t *testing.T) {
	t.Parallel()
	w := newResetWorld(t)
	f := newOverrunFake(20*time.Minute, stopSeat)
	f.removeSandbox = func(overrunSeat) error { return nil }
	s := f.seams()
	s.saveWork = w.d.overrunSaveWork
	s.unsavedWork = func(overrunSeat) (string, string, error) { return "gt-sbx", "/sandbox/clone", nil }
	stopped := false
	open := w.d.openGitFn
	w.d.openGitFn = func(dir string) daemonGit { return statusUnreadableAfterStop{daemonGit: open(dir), stopped: &stopped} }
	stopSession := s.stopSession
	s.stopSession = func(seat overrunSeat) error {
		stopped = true
		return stopSession(seat)
	}
	tickUntilSaveCap(t, w, f, s)
	if len(f.handBackNotes) != 1 {
		t.Fatalf("hand-back notes = %q, want the seat parked with one note", f.handBackNotes)
	}
	checkUnsavedText(t, f.handBackNotes[0], "the step is unknown", "push origin HEAD:refs/heads/polecat/'capable'/'gt-aaa11'+rescue")
}

// TestOverrunSaveGaveUpText_NoteSaysTheLocationIsUnknown: with no clone found the note keeps today's
// sentence, says where the work may be, and names no command built from an untrusted record.
func TestOverrunSaveGaveUpText_NoteSaysTheLocationIsUnknown(t *testing.T) {
	t.Parallel()
	reg := session.NewPrefixRegistry()
	reg.Register(overrunStopPrefix, stopSeat.Rig)
	for _, tc := range []struct {
		name     string
		listed   bool
		blocked  bool
		readErr  error
		workDir  string
		wantPart string
	}{
		{"the sandbox lookup errors", true, false, errors.New("record unreadable"), overrunGoneClone, "record unreadable"},
		{"a host seat has no sandbox record", false, false, nil, overrunGoneClone, "host seat"},
		{"the sandbox records cannot be listed", false, true, nil, overrunGoneClone, "cannot list the sandbox records"},
		{"a clone directory the runner would refuse", true, false, nil, "/sandbox/../escape", "no usable clone directory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _ := newOverrunDaemon(t, false)
			d.prefixRegistryFn = func() *session.PrefixRegistry { return session.NewPrefixRegistry() }
			if tc.listed {
				d.prefixRegistryFn = func() *session.PrefixRegistry { return reg }
			}
			if tc.blocked {
				dir := session.SandboxRegistryDir(d.config.TownRoot)
				if err := errors.Join(os.MkdirAll(filepath.Dir(dir), 0o755), os.WriteFile(dir, nil, 0o600)); err != nil {
					t.Fatal(err)
				}
			}
			d.readSandboxRecord = func(string, string) (session.SandboxRecord, bool, error) {
				return *overrunStopSandboxRecord(tc.workDir), true, tc.readErr
			}
			note := gaveUpNote(t, d.overrunUnsavedWorkLocation)
			for _, want := range []string{"could not be read", "do not remove either", "could not be saved before the stop", tc.wantPart} {
				if !strings.Contains(note, want) {
					t.Errorf("note = %q, want it to contain %q", note, want)
				}
			}
			if strings.Contains(note, "openshell") {
				t.Errorf("note = %q, want no openshell command", note)
			}
		})
	}
}

// TestOverrunFailureReason_ScrubsBeforeCut pins the one-line reason a failed
// save writes into the hand-back note (pushFailureReason): a token in the
// error is redacted before the 300-byte cut, so none of it reaches the note.
// The token is built from parts, so no literal credential sits in the source.
func TestOverrunFailureReason_ScrubsBeforeCut(t *testing.T) {
	t.Parallel()
	tok := "gh" + "p_" + strings.Repeat("Q7", 18)
	// The token starts at byte 296, so the 300-byte cut keeps only its first four
	// bytes ("ghp_"). A cut taken before the scrub leaves that prefix, too short
	// for the rule to call a token, so it reaches the note.
	straddleHead := "fatal: " + strings.Repeat("x", 288) + " "
	cases := []struct {
		name string
		err  string
		want string
	}{
		{
			name: "token in URL userinfo",
			err:  "fatal: could not read Username for https://x-access-token:" + tok + "@forge/org/repo.git",
			want: "fatal: could not read Username for https://forge/org/repo.git",
		},
		{
			name: "token in a URL query",
			err:  "fatal: unable to access https://forge/org/repo.git?token=" + tok,
			want: "fatal: unable to access https://forge/org/repo.git?token=<redacted>",
		},
		{
			name: "token straddling the cut",
			err:  straddleHead + tok,
			want: straddleHead + "<red...",
		},
		{
			name: "plain error passes unchanged",
			err:  "permission denied (publickey)",
			want: "permission denied (publickey)",
		},
		{
			name: "error with no secret keeps 300 bytes and the ellipsis",
			err:  strings.Repeat("abc ", 100),
			want: strings.Repeat("abc ", 75) + "...",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := pushFailureReason(errors.New(tc.err)); got != tc.want {
				t.Errorf("pushFailureReason() = %q, want %q", got, tc.want)
			}
		})
	}
}

// parkedItemSummary is the Summary of the overrun-parked item for a seat that
// has been parked two hours, whose bead's stop state is st and whose sandbox
// record names the clone; tweak, when set, changes the daemon last.
func parkedItemSummary(t *testing.T, st overrunState, tweak func(d *Daemon)) string {
	t.Helper()
	d, _ := newOverrunDaemon(t, false)
	reg := session.NewPrefixRegistry()
	reg.Register(overrunStopPrefix, stopSeat.Rig)
	d.prefixRegistryFn = func() *session.PrefixRegistry { return reg }
	d.readSandboxRecord = func(string, string) (session.SandboxRecord, bool, error) {
		return *overrunStopSandboxRecord(overrunGoneClone), true, nil
	}
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	parkSeatAs(t, d.config.TownRoot, stopSeat.Rig, stopSeat.Polecat, st.Bead, overrunActor, now.Add(-2*time.Hour))
	if st.Bead != "" {
		if err := writeOverrunState(d.config.TownRoot, st); err != nil {
			t.Fatal(err)
		}
	}
	if tweak != nil {
		tweak(d)
	}
	items, err := (&attentionSources{d: d, now: now}).collectOverrunParkedSeats(context.Background())
	if err != nil || len(items) != 1 {
		t.Fatalf("items = %+v, %v; want the one parked item", items, err)
	}
	return items[0].Summary
}

// TestOverrunSaveGaveUpText_ParkedItemNamesThePushStage: the parked-seat item of
// a seat whose save gave up at the push carries the same UNSAVED WORK sentence
// as the hand-back note, after today's.
func TestOverrunSaveGaveUpText_ParkedItemNamesThePushStage(t *testing.T) {
	t.Parallel()
	st := overrunState{Bead: "gt-aaa11", Branch: stopSeat.Branch, SaveGaveUp: true, SaveFailure: "remote unreachable", SaveStage: "push"}
	summary := parkedItemSummary(t, st, nil)
	checkUnsavedText(t, summary, "The push failed", "remote unreachable", "/sandbox/gt/gastown/polecats/capable/gastown",
		"push origin HEAD:refs/heads/polecat/'capable'/'gt-aaa11'+rescue")
	if !strings.Contains(summary, "gt polecat check-recovery gastown/capable") {
		t.Errorf("summary = %q, want today's recovery commands kept", summary)
	}
}

// TestOverrunSaveGaveUpText_ParkedItemSaysTheStepIsUnknown: a give-up with no
// recorded stage still says UNSAVED WORK and that the step is unknown.
func TestOverrunSaveGaveUpText_ParkedItemSaysTheStepIsUnknown(t *testing.T) {
	t.Parallel()
	st := overrunState{Bead: "gt-aaa11", Branch: stopSeat.Branch, SaveGaveUp: true, SaveFailure: "late check failed"}
	checkUnsavedText(t, parkedItemSummary(t, st, nil), "the step is unknown")
}

// TestOverrunSaveGaveUpText_ParkedItemIsUnchangedWhenTheSaveDidNotGiveUp: a
// parked seat whose state records a failure but no give-up keeps today's item,
// the one a parked seat in the zero state gets.
func TestOverrunSaveGaveUpText_ParkedItemIsUnchangedWhenTheSaveDidNotGiveUp(t *testing.T) {
	t.Parallel()
	want := parkedItemSummary(t, overrunState{Bead: "gt-aaa11"}, nil)
	summary := parkedItemSummary(t, overrunState{Bead: "gt-aaa11", SaveFailure: "remote unreachable", SaveStage: "push"}, nil)
	if summary != want {
		t.Errorf("summary = %q, want the zero-state parked seat's item %q", summary, want)
	}
}

// TestOverrunSaveGaveUpText_ParkedItemWithUnreadableStateSaysSo: a parked seat
// whose stop state or sandbox record cannot be read says so after today's text,
// which never stands in for an unreadable state; a host seat has no sandbox
// record but its work is known to be in its worktree, so it names that worktree
// and not an unknown status; a seat with no bead has no state to read and keeps
// today's item.
func TestOverrunSaveGaveUpText_ParkedItemWithUnreadableStateSaysSo(t *testing.T) {
	t.Parallel()
	gaveUp := overrunState{Bead: "gt-aaa11", Branch: stopSeat.Branch, SaveGaveUp: true, SaveFailure: "remote unreachable", SaveStage: "push"}
	today := parkedItemSummary(t, overrunState{Bead: "gt-aaa11"}, nil)
	for _, tc := range []struct {
		name  string
		st    overrunState
		tweak func(d *Daemon)
		want  string
		not   string
	}{
		{"a state file that does not parse", overrunState{Bead: "gt-aaa11"}, func(d *Daemon) {
			path, _ := overrunStatePath(d.config.TownRoot, "gt-aaa11")
			if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "UNSAVED WORK status unknown: parse overrun state", ""},
		{"a sandbox record that cannot be read", gaveUp, func(d *Daemon) {
			d.readSandboxRecord = func(string, string) (session.SandboxRecord, bool, error) {
				return session.SandboxRecord{}, false, errors.New("record unreadable")
			}
		}, "UNSAVED WORK status unknown: record unreadable", ""},
		{"a host seat has no sandbox record but a known worktree", gaveUp, func(d *Daemon) {
			d.prefixRegistryFn = func() *session.PrefixRegistry { return session.NewPrefixRegistry() }
		}, "may exist only in its worktree", "status unknown"},
		{"a seat with no bead", overrunState{}, nil, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := parkedItemSummary(t, tc.st, tc.tweak)
			if tc.want == "" {
				if strings.Contains(got, "UNSAVED WORK") {
					t.Errorf("summary = %q, want today's item for a seat with no bead", got)
				}
				return
			}
			if !strings.Contains(got, tc.want) || !strings.Contains(got, "gt polecat check-recovery") || got == today {
				t.Errorf("summary = %q, want today's text and %q, and not today's text alone", got, tc.want)
			}
			if tc.not != "" && strings.Contains(got, tc.not) {
				t.Errorf("summary = %q, want no %q", got, tc.not)
			}
		})
	}
}
