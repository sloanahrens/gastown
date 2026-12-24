package landworker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/testutil"
)

func TestMain(m *testing.M) {
	os.Exit(testutil.HermeticMain(m))
}

const (
	noteHead = "1111111111111111111111111111111111111111"
	tipHead  = "2222222222222222222222222222222222222222"
	// seededRowAt is the updated_at a seeded bead's list row carries, the key
	// the worker's outcome memo holds it by (gt-r9pj9).
	seededRowAt = "2026-09-30T11:30:00Z"
	// crewSeat is the crew address a landing's bead and its submission
	// comment are seeded under, one constant so the pair cannot drift.
	crewSeat = "gastown/crew/operator"
)

type fakeRemote struct {
	tips        map[string]string
	contains    map[string]bool // commit -> on target
	tipErr      error
	containsErr error
	tipCalls    int
	containsN   int

	// The remote branch model the landing cleanup drives: full ref name to
	// tip. beforeDelete, when set, runs before a delete's lease check so a
	// test can move a branch after the listing that saw it.
	remoteRefs   map[string]string
	listErr      error
	deleteErr    map[string]error
	beforeDelete func(branch string)
	deleted      []string
	// listCalls counts ListRemoteRefs calls, which the sweep's interval is
	// read from.
	listCalls int

	// The leftover sweep's questions: which branches are provably on the
	// target, when their tips were committed, and the target fetch it shares
	// across a slice (gt-mcs1uj). events records the fetch and merge-test
	// calls in order, so a test can prove the fetch precedes the first test.
	landed         map[string]bool
	landedErr      error
	times          map[string]time.Time
	timeErr        error
	fetchTargetErr error
	fetchTargetN   int
	events         []string

	// The rig repository's own branches, which the landing's local reap
	// drives (gt-kne58): the branches it holds and the tip of each, the ones
	// a worktree has checked out, and what it deleted.
	localBranches map[string]string
	checkedOut    map[string]bool
	localErr      map[string]error
	localTipErr   map[string]error
	// localBeforeDelete, when set, runs before a local delete's pin check so
	// a test can move a branch after the reap read it.
	localBeforeDelete func(branch string)
	localDeleted      []string
	// localMerged names the local branches the fetched target contains.
	localMerged    map[string]bool
	localMergedErr error

	// ancestors names the commits IsAncestor answers true for, and ancestryErr
	// fails every such read (gt-jczy2c).
	ancestors   map[string]bool
	ancestryErr error
}

// IsAncestor answers from ancestors, the commits a test names as behind the
// landed head; the descendant is the head the test lands and is not read.
func (r *fakeRemote) IsAncestor(ancestor, _ string) (bool, error) {
	if r.ancestryErr != nil {
		return false, r.ancestryErr
	}
	return r.ancestors[ancestor], nil
}

func (r *fakeRemote) BranchTip(branch string) (string, error) {
	r.tipCalls++
	return r.tips[branch], r.tipErr
}

func (r *fakeRemote) Contains(_, commit string) (bool, error) {
	r.containsN++
	if r.containsErr != nil {
		return false, r.containsErr
	}
	return r.contains[commit], nil
}

func (r *fakeRemote) FetchTarget(string) error {
	r.fetchTargetN++
	r.events = append(r.events, "fetch")
	return r.fetchTargetErr
}

func (r *fakeRemote) ListRemoteRefs(prefix string) ([]RemoteRef, error) {
	r.listCalls++
	if r.listErr != nil {
		return nil, r.listErr
	}
	var out []RemoteRef
	for name, hash := range r.remoteRefs {
		if strings.HasPrefix(name, prefix) {
			out = append(out, RemoteRef{Name: name, Hash: hash})
		}
	}
	slices.SortFunc(out, func(a, b RemoteRef) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

func (r *fakeRemote) BranchLandedOn(_, branch, _ string) (bool, error) {
	r.events = append(r.events, "merge")
	if r.landedErr != nil {
		return false, r.landedErr
	}
	return r.landed[branch], nil
}

func (r *fakeRemote) CommitTime(commit string) (time.Time, error) {
	if r.timeErr != nil {
		return time.Time{}, r.timeErr
	}
	at, ok := r.times[commit]
	if !ok {
		return time.Time{}, fmt.Errorf("no commit %s", commit)
	}
	return at, nil
}

func (r *fakeRemote) DeleteRemoteBranchIfAt(branch, expectedHash string) error {
	if err := r.deleteErr[branch]; err != nil {
		return err
	}
	if r.beforeDelete != nil {
		r.beforeDelete(branch)
	}
	name := "refs/heads/" + branch
	if r.remoteRefs[name] != expectedHash {
		return fmt.Errorf("%s moved since it was listed", branch)
	}
	delete(r.remoteRefs, name)
	r.deleted = append(r.deleted, branch)
	return nil
}

// DeleteLocalBranch deletes a branch of the rig's own repository, refusing
// what the worker must: an absent branch is a no-op, and a checked out one an
// error. The delete is pinned at expectedHash as git update-ref -d is, so a
// branch that is not at the commit the reap proved it to be stays (gt-xpmr7).
func (r *fakeRemote) DeleteLocalBranch(branch, expectedHash string) (bool, error) {
	if err := r.localErr[branch]; err != nil {
		return false, err
	}
	if _, ok := r.localBranches[branch]; !ok {
		return false, nil
	}
	if r.checkedOut[branch] {
		return false, fmt.Errorf("%s is checked out in a worktree", branch)
	}
	if r.localBeforeDelete != nil {
		r.localBeforeDelete(branch)
	}
	tip, ok := r.localBranches[branch]
	if !ok {
		return false, nil
	}
	if tip != expectedHash {
		return false, fmt.Errorf("%s is at %s, not at the proven %s", branch, short(tip), short(expectedHash))
	}
	delete(r.localBranches, branch)
	r.localDeleted = append(r.localDeleted, branch)
	return true, nil
}

// LocalBranchTip is the branch the rig's own repository holds under that
// name, empty when it holds none.
func (r *fakeRemote) LocalBranchTip(branch string) (string, error) {
	if err := r.localTipErr[branch]; err != nil {
		return "", err
	}
	return r.localBranches[branch], nil
}

// MergedPolecatBranches answers the local branches the target contains and no
// worktree has checked out.
func (r *fakeRemote) MergedPolecatBranches(string) ([]git.LocalBranchTip, error) {
	if r.localMergedErr != nil {
		return nil, r.localMergedErr
	}
	var out []git.LocalBranchTip
	for name, tip := range r.localBranches {
		if r.localMerged[name] && !r.checkedOut[name] {
			out = append(out, git.LocalBranchTip{Name: name, Tip: tip})
		}
	}
	slices.SortFunc(out, func(a, b git.LocalBranchTip) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

type fakeLander struct {
	calls []land.Work
	fn    func(n int, w land.Work) (land.Result, error)
}

func (l *fakeLander) Land(_ context.Context, w land.Work) (land.Result, error) {
	l.calls = append(l.calls, w)
	if l.fn == nil {
		return land.Result{LandedCommit: "cccccccccc", PatchID: "pppppppppp"}, nil
	}
	return l.fn(len(l.calls), w)
}

// fakeCancel is the gate cancel the harness hands the worker: it records each
// run id it is asked to cancel and answers err.
type fakeCancel struct {
	runs []int64
	err  error
}

func (c *fakeCancel) Cancel(_ context.Context, runID int64) error {
	c.runs = append(c.runs, runID)
	return c.err
}

type fakeLandings struct {
	recs []land.LandingRecord
	err  error
}

func (f *fakeLandings) LatestForBead(id string) (land.LandingRecord, bool, error) {
	var out land.LandingRecord
	ok := false
	for _, r := range f.recs {
		if r.BeadID == id {
			out, ok = r, true
		}
	}
	return out, ok, f.err
}

func (f *fakeLandings) Recent(n int) ([]land.LandingRecord, error) {
	if len(f.recs) > n {
		return f.recs[len(f.recs)-n:], f.err
	}
	return f.recs, f.err
}

// failingCommentStore is the fake whose comment write fails: reads and
// updates reach the bead, the comment never does.
type failingCommentStore struct {
	*beadsfake.Fake
	err error
}

func (s failingCommentStore) AddComment(string, string) error { return s.err }

// readyListLimit is the number of ready-board lists one test may make before
// the harness reports that a pass's loop does not end. A correct pass lists
// once, and once more per landing attempt; a loop that never ends lists
// without bound. The limit sits far above any real pass and far below the
// package's test timeout (gt-ek7hmt).
const readyListLimit = 200

// guardedBeads is the harness's beads fake with the pass's list guard: a pass
// whose loop does not end lists the ready board forever, so past
// readyListLimit calls the guard fails the test once and returns an error,
// which the pass's own relist branch turns into a failure and a return
// instead of a spin to the package timeout (gt-ek7hmt).
type guardedBeads struct {
	*beadsfake.Fake
	t      testing.TB
	lists  int
	failed bool
}

func (b *guardedBeads) List(opts beads.ListOptions) ([]*beads.Issue, error) {
	if opts.Label == land.LabelReadyToLand {
		b.lists++
		if b.lists > readyListLimit {
			msg := fmt.Sprintf("the pass listed the ready board %d times: its loop does not end", readyListLimit)
			if !b.failed {
				b.failed = true
				b.t.Errorf("%s", msg)
			}
			return nil, errors.New(msg)
		}
	}
	return b.Fake.List(opts)
}

// passIterationLimit is the number of times one pass may read the drain flag
// before the harness reports that its loop does not end. The pass reads the
// flag at the top of every iteration of that loop, so a loop that never ends
// reads it without bound. The limit is twice readyListLimit, so a loop that
// re-lists the ready board is named by the List guard's line first; this one
// is the backstop for a loop that only skips a bead its store keeps refusing
// and so never lists again (gt-ek7hmt).
const passIterationLimit = 2 * readyListLimit

// drainGuard is the harness's Draining hook with the pass's iteration guard. A
// pass test that leaves the hook alone inherits it, including the ones that
// swap the worker's store for their own: a loop that does not end reads the
// flag forever, so past passIterationLimit reads the guard fails the test once
// and answers true, which ends the pass at its next iteration (gt-ek7hmt).
func (h *harness) drainGuard() bool {
	h.loopReads++
	if h.loopReads <= passIterationLimit {
		return false
	}
	if !h.loopFailed {
		h.loopFailed = true
		h.t.Errorf("the pass read its drain flag %d times: its loop does not end", passIterationLimit)
	}
	return true
}

type harness struct {
	w         *Worker
	bd        *beadsfake.Fake
	guard     *guardedBeads
	t         testing.TB
	remote    *fakeRemote
	lander    *fakeLander
	cancel    *fakeCancel
	files     *fakeLandings
	cleared   []string
	afterLand []string
	now       time.Time

	// The drain guard's count of one test's reads and whether it reported.
	loopReads  int
	loopFailed bool
}

const branch = "polecat/opal/gt-abc+x1"

// humanActor is the town's overseer identity the harness hands the worker:
// the name a submission this worker refuses carries.
const humanActor = "Test Operator"

func newHarness(t testing.TB) *harness {
	t.Helper()
	h := &harness{
		bd:     beadsfake.New(beadsfake.WithPrefix("gt")),
		t:      t,
		remote: &fakeRemote{tips: map[string]string{branch: tipHead}, contains: map[string]bool{}},
		lander: &fakeLander{},
		cancel: &fakeCancel{},
		files:  &fakeLandings{},
		now:    time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC),
	}
	h.guard = &guardedBeads{Fake: h.bd, t: t}
	h.w = &Worker{
		Rig: "gastown", HumanActor: humanActor, Beads: h.guard, Remote: h.remote, Lander: h.lander, Landings: h.files,
		ClearIntent: func(w land.Work) error { h.cleared = append(h.cleared, w.BeadID+"@"+w.Worker); return nil },
		AfterLanded: func(w land.Work) { h.afterLand = append(h.afterLand, w.BeadID+"@"+w.Worker) },
		Now:         func() time.Time { return h.now },
		Logf:        t.Logf,
	}
	h.w.Draining = h.drainGuard
	return h
}

func (h *harness) seedReady(t *testing.T, id string) {
	t.Helper()
	w := land.Work{Branch: branch, Head: noteHead, Target: "main", Worker: "opal"}
	h.bd.Seed(beads.Issue{ID: id, Title: "work", Status: "hooked", Type: "task", Assignee: "gastown/polecats/opal",
		Labels: []string{land.LabelReadyToLand}, Notes: land.FormatReadyNote(w), UpdatedAt: seededRowAt})
}

// seedReadyAt seeds a ready bead carrying priority and the submission time
// the landing worker orders by, so a test can build a queue with a known
// order.
func (h *harness) seedReadyAt(t *testing.T, id string, priority int, submitted string) {
	t.Helper()
	is := readyIssue(id, priority, submitted, submitted)
	is.Title, is.Status, is.Type, is.Assignee = "work", "hooked", "task", "gastown/polecats/opal"
	h.bd.Seed(*is)
}

func (h *harness) comments(t *testing.T, id string) []string {
	t.Helper()
	cs, err := h.bd.Comments(id)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, c := range cs {
		out = append(out, c.Text)
	}
	return out
}

func TestPassLandsTheBranchTipNotThePinnedHead(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	rep := h.w.Pass(context.Background())
	if rep.Landed != 1 || len(h.lander.calls) != 1 {
		t.Fatalf("report %v, calls %d; want one landing", rep, len(h.lander.calls))
	}
	got := h.lander.calls[0]
	if got.Head != tipHead || got.Branch != branch || got.Target != "main" || got.BeadID != "gt-abc" || got.Rig != "gastown" {
		t.Fatalf("landed %+v; want the tip %s of %s", got, tipHead, branch)
	}
	if len(h.cleared) != 1 || h.cleared[0] != "gt-abc@opal" {
		t.Fatalf("intent cleared for %v; want gt-abc@opal", h.cleared)
	}
	if len(h.afterLand) != 1 || h.afterLand[0] != "gt-abc@opal" {
		t.Fatalf("after-landing hooks %v; want gt-abc@opal once", h.afterLand)
	}
}

// A rejection leaves the seat's work unlanded, so the after-landing hook — the
// daemon's sandbox-seat cleanup — must not run for it (gt-sefzt).
func TestPassRejectionSkipsTheAfterLandedHook(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.lander.fn = func(int, land.Work) (land.Result, error) {
		return land.Result{}, &land.Rejection{Kind: land.RejectGate, Reason: "gate failed on the merged tree", Rework: true}
	}
	if rep := h.w.Pass(context.Background()); rep.Rejected != 1 {
		t.Fatalf("report %v; want one rejection", rep)
	}
	if len(h.afterLand) != 0 {
		t.Fatalf("after-landing hooks %v; a rejection did not land anything", h.afterLand)
	}
}

// TestPassRejectionRunsTheAfterRejectedHook: a refusal the worker records on
// the bead calls the hook once with the refused work, so a caller can end the
// author seat the refusal leaves behind (gt-x98zm9); a nil hook is skipped.
func TestPassRejectionRunsTheAfterRejectedHook(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		rej    *land.Rejection
		revert bool
	}{
		{"rework", &land.Rejection{Kind: land.RejectGate, Reason: "gate failed", Rework: true}, false},
		{"rework revert", &land.Rejection{Kind: land.RejectConflict, Reason: "conflict", Rework: true}, true},
		{"human", &land.Rejection{Kind: land.RejectReview, Reason: "no verdict"}, false},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.seedReady(t, "gt-abc")
			if tc.revert {
				h.w.Reverts = &fakeRevertHooks{isRevert: true}
			}
			var got []land.Work
			h.w.AfterRejected = func(w land.Work) { got = append(got, w) }
			h.lander.fn = func(int, land.Work) (land.Result, error) { return land.Result{}, tc.rej }
			if rep := h.w.Pass(context.Background()); rep.Rejected != 1 {
				t.Fatalf("report %v; want one rejection", rep)
			}
			if len(got) != 1 {
				t.Fatalf("after-rejected hooks %d; want one call", len(got))
			}
			if got[0] != h.lander.calls[0] {
				t.Fatalf("after-rejected hook got %+v; want the refused work %+v", got[0], h.lander.calls[0])
			}
		})
	}
	t.Run("nil hook", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.seedReady(t, "gt-abc")
		h.lander.fn = func(int, land.Work) (land.Result, error) {
			return land.Result{}, &land.Rejection{Kind: land.RejectGate, Reason: "gate failed", Rework: true}
		}
		if rep := h.w.Pass(context.Background()); rep.Rejected != 1 {
			t.Fatalf("report %v; want one rejection with no after-rejected hook", rep)
		}
	})
}

// TestPassSkipsTheAfterRejectedHook: a refusal the worker did not record on
// the bead leaves the author seat alone, so a superseded refusal, a refusal
// whose record failed to write, and a landing never call the hook (gt-x98zm9).
func TestPassSkipsTheAfterRejectedHook(t *testing.T) {
	t.Parallel()
	recordErr := errors.New("bd down")
	for _, tc := range []struct {
		name string
		rej  *land.Rejection // nil lands
		land bool
	}{
		{"superseded rework", &land.Rejection{Kind: land.RejectGate, Reason: "gate failed", Rework: true, Superseded: true, RecordErr: recordErr}, false},
		{"superseded human", &land.Rejection{Kind: land.RejectReview, Reason: "no verdict", Superseded: true, RecordErr: recordErr}, false},
		{"rework record failed", &land.Rejection{Kind: land.RejectConflict, Reason: "conflict", Rework: true, RecordErr: recordErr}, false},
		{"human record failed", &land.Rejection{Kind: land.RejectReview, Reason: "no verdict", RecordErr: recordErr}, false},
		{"landing", nil, true},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.seedReady(t, "gt-abc")
			var calls int
			h.w.AfterRejected = func(land.Work) { calls++ }
			if tc.rej != nil {
				h.lander.fn = func(int, land.Work) (land.Result, error) { return land.Result{}, tc.rej }
			}
			rep := h.w.Pass(context.Background())
			if tc.land && rep.Landed != 1 || !tc.land && rep.Rejected != 1 {
				t.Fatalf("report %v; want the landing or rejection the row names", rep)
			}
			if calls != 0 {
				t.Fatalf("after-rejected hook ran %d times; want none", calls)
			}
		})
	}
}

// A landing whose record is left unfinished has not yet proved itself, so the
// after-landing hook waits. The repair pass that finishes the record runs it,
// once (gt-sefzt).
func TestPassRecordIncompleteRunsTheAfterLandedHookOnRepair(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.lander.fn = func(n int, w land.Work) (land.Result, error) {
		if n == 1 {
			res := land.Result{LandedCommit: "cccccccc"}
			return res, &land.RecordError{Result: res, Err: errors.New("close failed")}
		}
		return land.Result{LandedCommit: "cccccccc"}, nil
	}
	if rep := h.w.Pass(context.Background()); rep.Landed != 1 {
		t.Fatalf("first pass %v; want the landing counted", rep)
	}
	if len(h.afterLand) != 0 {
		t.Fatalf("after-landing hook ran before the record was complete: %v", h.afterLand)
	}
	if err := h.bd.Update("gt-abc", beads.UpdateOptions{RemoveLabels: []string{land.LabelReadyToLand}}); err != nil {
		t.Fatal(err)
	}
	h.remote.tips[branch] = "3333333333333333333333333333333333333333"
	if rep := h.w.Pass(context.Background()); rep.Repaired != 1 {
		t.Fatalf("second pass %v; want one repair", rep)
	}
	if len(h.afterLand) != 1 || h.afterLand[0] != "gt-abc@opal" {
		t.Fatalf("after-landing hooks %v; want gt-abc@opal once, after the repair", h.afterLand)
	}
	h.w.Pass(context.Background())
	if len(h.afterLand) != 1 {
		t.Fatalf("after-landing hooks %v; a finished repair ran the hook again", h.afterLand)
	}
}

func TestPassMissingBranchAnnotatesOnceAndKeepsLabel(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.remote.tips = map[string]string{}
	rep := h.w.Pass(context.Background())
	if len(h.lander.calls) != 0 || rep.Skipped != 1 {
		t.Fatalf("report %v, calls %d; want a skip and no landing", rep, len(h.lander.calls))
	}
	cs := h.comments(t, "gt-abc")
	if len(cs) != 1 || !strings.Contains(cs[0], "not on origin") {
		t.Fatalf("comments %q; want one saying the branch is missing", cs)
	}
	is, _ := h.bd.Show("gt-abc")
	if !beads.HasLabel(is, land.LabelReadyToLand) {
		t.Fatal("the ready label was removed; it must stay for a human")
	}
	// Inside the backoff: not even re-checked.
	h.w.Pass(context.Background())
	if h.remote.tipCalls != 1 {
		t.Fatalf("branch tip read %d times inside the backoff; want 1", h.remote.tipCalls)
	}
	// After it: re-checked, but not re-announced.
	h.now = h.now.Add(humanWaitBackoff + time.Second)
	h.w.Pass(context.Background())
	if h.remote.tipCalls != 2 || len(h.comments(t, "gt-abc")) != 1 {
		t.Fatalf("tip reads %d, comments %d; want a re-check with no second comment", h.remote.tipCalls, len(h.comments(t, "gt-abc")))
	}
}

// TestPassMissingBranchOnTheTargetGoesToTheLander: a branch the town merged
// and deleted is gone from origin, but its head is on the target, so the
// lander finishes the landing instead of a human being asked. It is handed the
// submitted head and the seat, priority and estimate fields any landing
// carries (gt-mz3uxj).
func TestPassMissingBranchOnTheTargetGoesToTheLander(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReadyAt(t, "gt-abc", 1, "2026-09-30T11:00:00Z")
	if err := h.bd.Update("gt-abc", beads.UpdateOptions{AddLabels: []string{"sp:2"}}); err != nil {
		t.Fatal(err)
	}
	h.remote.tips = map[string]string{}
	h.remote.contains[noteHead] = true
	h.bd.Seed(beads.Issue{ID: "gt-gastown-polecat-opal", Title: "opal", Status: "done", Type: "agent",
		Description: "role_type: polecat\nrig: gastown\nagent_state: done\nhook_bead: null\nagent: claude-haiku"})
	h.w.SeatAgentRecord = func(string) (string, error) { return "claude-haiku", nil }

	rep := h.w.Pass(context.Background())
	if rep.Landed != 1 || len(h.lander.calls) != 1 {
		t.Fatalf("report %v, calls %d; want the submitted head handed to the lander", rep, len(h.lander.calls))
	}
	got := h.lander.calls[0]
	if got.Head != noteHead || got.Branch != branch || got.Target != "main" || got.BeadID != "gt-abc" {
		t.Fatalf("landed %+v; want the submitted head %s of %s", got, noteHead, branch)
	}
	if got.Agent != "claude-haiku" || got.Priority == nil || *got.Priority != 1 || got.SPEstimate == nil || *got.SPEstimate != 2 {
		t.Errorf("landed %+v; want the seat's agent and the bead's priority 1 and sp 2", got)
	}
	if cs := h.comments(t, "gt-abc"); len(cs) != 0 {
		t.Errorf("comments %q; a handed-over landing is not parked for a human", cs)
	}
}

// TestPassMissingBranchHeadOffTargetWaitsForHumanOrFailsInfra: with no branch
// and a head the target does not carry, the bead waits for a human as before,
// same key and message. A failed target read is an infrastructure failure
// instead, never a human wait (gt-mz3uxj).
func TestPassMissingBranchHeadOffTargetWaitsForHumanOrFailsInfra(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		setup   func(h *harness)
		skipped int
		failed  int
		comment string
	}{
		{"head not on the target", func(h *harness) { h.remote.contains[noteHead] = false }, 1, 0, "not on origin"},
		{"the target read fails", func(h *harness) { h.remote.containsErr = errors.New("git fetch origin main: timeout") }, 0, 1, "FAILED on infrastructure"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.seedReady(t, "gt-abc")
			h.remote.tips = map[string]string{}
			tc.setup(h)
			rep := h.w.Pass(context.Background())
			if len(h.lander.calls) != 0 || rep.Skipped != tc.skipped || rep.Failed != tc.failed {
				t.Fatalf("report %v, calls %d; want %d skipped and %d failed", rep, len(h.lander.calls), tc.skipped, tc.failed)
			}
			cs := h.comments(t, "gt-abc")
			if len(cs) != 1 || !strings.Contains(cs[0], tc.comment) {
				t.Fatalf("comments %q; want one saying %q", cs, tc.comment)
			}
			is, _ := h.bd.Show("gt-abc")
			if !beads.HasLabel(is, land.LabelReadyToLand) {
				t.Error("the ready label was removed; it must stay")
			}
		})
	}
}

func TestPassReworkRejectionCommentsAndClearsIntent(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.lander.fn = func(int, land.Work) (land.Result, error) {
		return land.Result{}, &land.Rejection{Kind: land.RejectGate, Reason: "gate failed on the merged tree", Rework: true}
	}
	rep := h.w.Pass(context.Background())
	if rep.Rejected != 1 {
		t.Fatalf("report %v; want one rejection", rep)
	}
	cs := h.comments(t, "gt-abc")
	// The rework comment is pinned whole: its wording is what the returning
	// polecat acts on, so a change to it is a deliberate one.
	want := "Landing rejected (gate): gate failed on the merged tree. Back to the polecat as rework: " + ReworkComment + "."
	if len(cs) != 1 || cs[0] != want {
		t.Fatalf("comments %q; want the rework instruction %q", cs, want)
	}
	if len(h.cleared) != 1 {
		t.Fatalf("intent cleared %v; want once", h.cleared)
	}
}

// TestPassHumanRejectionCommentsTheVerdict: a rejection left for a human
// leaves the same verdict, score, summary and findings a rework rejection
// does, and its first sentence says the loop is escalated instead of
// reworked (gt-7nidu).
func TestPassHumanRejectionCommentsTheVerdict(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.lander.fn = func(int, land.Work) (land.Result, error) {
		return land.Result{}, &land.Rejection{Kind: land.RejectReview, Rework: false, Reason: "om requested changes (score 0.41, 2 finding(s))",
			ReviewScore: 0.41, ReviewVerdict: land.VerdictRequestChanges, ReviewSummary: "Retry loop drops the last error.",
			Findings: []land.Finding{{Severity: "major", Path: "a.go", Line: 9, Title: "error dropped"}, {Severity: "minor", Path: "b.go", Title: "naming"}}}
	}
	h.w.Pass(context.Background())
	cs := h.comments(t, "gt-abc")
	if len(cs) != 1 {
		t.Fatalf("comments %q; want exactly one on the work bead", cs)
	}
	first := strings.SplitN(cs[0], "\n", 2)[0]
	if !strings.Contains(first, "escalated to a human") || !strings.Contains(first, "not reworked again") {
		t.Errorf("the first sentence does not say the loop is escalated:\n%s", cs[0])
	}
	for _, want := range []string{"om verdict: request_changes, score 0.41", "Retry loop drops the last error.", "[major] a.go:9 error dropped", "[minor] b.go naming"} {
		if !strings.Contains(cs[0], want) {
			t.Errorf("comment lacks %q:\n%s", want, cs[0])
		}
	}
	if strings.Contains(cs[0], ReworkComment) {
		t.Errorf("a human rejection tells the polecat to rework:\n%s", cs[0])
	}
}

// TestPassHumanRejectionCommentFailureIsLogged: a comment that does not reach
// the store is logged, and the escalation happens anyway (gt-7nidu).
func TestPassHumanRejectionCommentFailureIsLogged(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t)
		h.seedReady(t, "gt-abc")
		h.w.Beads = failingCommentStore{Fake: h.bd, err: errors.New("bd down")}
		var mu sync.Mutex
		var logs []string
		h.w.Logf = func(format string, args ...any) {
			mu.Lock()
			defer mu.Unlock()
			logs = append(logs, fmt.Sprintf(format, args...))
		}
		var escalations atomic.Int32
		h.w.Escalate = func(string, string, string) { escalations.Add(1) }
		h.lander.fn = func(int, land.Work) (land.Result, error) {
			return land.Result{}, &land.Rejection{Kind: land.RejectPolicy, Reason: "no_merge work never lands", Rework: false}
		}
		h.w.Pass(context.Background())
		synctest.Wait()
		if n := escalations.Load(); n != 1 {
			t.Fatalf("escalated %d times; want 1", n)
		}
		mu.Lock()
		joined := strings.Join(logs, "\n")
		mu.Unlock()
		if !strings.Contains(joined, "adding the human-rejection comment (key human-rejection:") || !strings.Contains(joined, "bd down") {
			t.Fatalf("logs %q; want the comment failure logged", joined)
		}
		if cs := h.comments(t, "gt-abc"); len(cs) != 0 {
			t.Fatalf("comments %q; the fake store refused the write", cs)
		}
	})
}

// TestPassHumanRejectionEscalates: a rejection left for a human is raised to
// the operator once, naming the bead and the reason (gt-is0ep).
func TestPassHumanRejectionEscalates(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	got := make(chan string, 2)
	h.w.Escalate = func(beadID, _, message string) { got <- beadID + ": " + message }
	h.lander.fn = func(int, land.Work) (land.Result, error) {
		return land.Result{}, &land.Rejection{Kind: land.RejectReview, Reason: "om review returned no verdict", Rework: false}
	}
	h.w.Pass(context.Background())
	// Bounded by the test binary's timeout: a missing escalation hangs here.
	msg := <-got
	if !strings.HasPrefix(msg, "gt-abc: ") || !strings.Contains(msg, "no verdict") || !strings.Contains(msg, "review") {
		t.Fatalf("escalation %q; want the bead, the kind and the reason", msg)
	}
	if !strings.Contains(msg, "left for the overseer") {
		t.Fatalf("escalation %q; want it to say the landing is left for the overseer, as the log line does", msg)
	}
}

// TestEscalationTextFromHumanRejection: the human-rejection alarm names the lane (gt-yo36hx).
func TestEscalationTextFromHumanRejection(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.remote.tips["crew/overseer/gt-x"] = tipHead
	w := land.Work{Branch: "crew/overseer/gt-x", Head: noteHead, Target: "main", Worker: "opal"}
	h.bd.Seed(beads.Issue{ID: "gt-abc", Title: "work", Status: "hooked", Type: "task", Assignee: "gastown/polecats/opal", Labels: []string{land.LabelReadyToLand}, UpdatedAt: seededRowAt, Notes: land.FormatReadyNote(w)})
	got := make(chan string, 1)
	h.w.Escalate = func(_, _, m string) { got <- m }
	h.lander.fn = func(int, land.Work) (land.Result, error) {
		return land.Result{}, &land.Rejection{Kind: land.RejectReview, Reason: "om requested changes", Findings: []land.Finding{{Severity: "major", Path: "a.go", Line: 9, Title: "error dropped"}, {Severity: "minor", Path: "b.go", Title: "naming"}}}
	}
	h.w.Pass(context.Background())
	select {
	case msg := <-got:
		if want := "lane crew/overseer; major a.go:9 error dropped; minor b.go naming"; !strings.Contains(msg, want) {
			t.Fatalf("escalation %q lacks %q", msg, want)
		}
	case <-time.After(5 * time.Second): //testpolicy:allow no-sleep — a hang guard: only a broken run reaches it, and a correct run passes by the alarm, not by this bound
		t.Fatal("no escalation within 5s")
	}
}

// TestEscalationText: the alarm names the lane, at most six findings and the rest (gt-yo36hx).
func TestEscalationText(t *testing.T) {
	t.Parallel()
	const pre = "Landing of gt-abc (crew/overseer/gt-x @ abc123) left for the overseer (review): "
	work := land.Work{BeadID: "gt-abc", Branch: "crew/overseer/gt-x", Head: "abc123"}
	eight := make([]land.Finding, 8)
	for i := range eight {
		eight[i] = land.Finding{Severity: "minor", Path: "a.go", Line: i + 1, Title: fmt.Sprintf("title %d", i+1)}
	}
	for _, tc := range []struct {
		name string
		rej  *land.Rejection
		want string
	}{
		{"lane and findings", &land.Rejection{Kind: land.RejectReview, Reason: "om requested changes", Findings: []land.Finding{{Severity: "major", Path: "a.go", Line: 9, Title: "error dropped"}, {Severity: "minor", Path: "b.go", Title: "naming"}}}, pre + "om requested changes; lane crew/overseer; major a.go:9 error dropped; minor b.go naming"},
		{"eight findings", &land.Rejection{Kind: land.RejectReview, Reason: "om requested changes", Findings: eight}, pre + "om requested changes; lane crew/overseer; minor a.go:1 title 1; minor a.go:2 title 2; minor a.go:3 title 3; minor a.go:4 title 4; minor a.go:5 title 5; minor a.go:6 title 6; 2 finding(s) left out"},
		{"no findings", &land.Rejection{Kind: land.RejectReview, Reason: "no verdict"}, pre + "no verdict; lane crew/overseer"},
	} {
		if got := escalationText(work, tc.rej); got != tc.want {
			t.Errorf("%s: escalation\n%q\nwant\n%q", tc.name, got, tc.want)
		}
	}
}

// TestPassHumanRejectionEscalatesOncePerLane: a refusal whose lane already
// escalated (NoEscalate) raises no escalation (gt-dtx3ht).
func TestPassHumanRejectionEscalatesOncePerLane(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t)
		h.seedReady(t, "gt-abc")
		var escalations atomic.Int32
		h.w.Escalate = func(string, string, string) { escalations.Add(1) }
		h.lander.fn = func(int, land.Work) (land.Result, error) {
			return land.Result{}, &land.Rejection{Kind: land.RejectReview, Reason: "no verdict", NoEscalate: true}
		}
		h.w.Pass(context.Background())
		synctest.Wait()
		if n := escalations.Load(); n != 0 {
			t.Fatalf("escalated %d times; want 0", n)
		}
	})
}

// TestPassReworkRejectionDoesNotEscalate: rework goes back to the polecat,
// so the operator is not alerted (gt-j8ade).
func TestPassReworkRejectionDoesNotEscalate(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t)
		h.seedReady(t, "gt-abc")
		var escalations atomic.Int32
		h.w.Escalate = func(string, string, string) { escalations.Add(1) }
		h.lander.fn = func(int, land.Work) (land.Result, error) {
			return land.Result{}, &land.Rejection{Kind: land.RejectGate, Reason: "gate failed", Rework: true}
		}
		if rep := h.w.Pass(context.Background()); rep.Rejected != 1 {
			t.Fatalf("report %v; want one rejection", rep)
		}
		synctest.Wait()
		if n := escalations.Load(); n != 0 {
			t.Fatalf("escalated %d times for a rework rejection", n)
		}
	})
}

// TestPassSupersededRejection: a refusal whose bead was closed or taken while
// the landing ran raises no escalation and writes no comment, for a human
// refusal and for a rework refusal of a revert; the intent is still cleared
// and the bead waits the human wait. The revert hook closes the bead it is
// given, so a superseded revert must not reach it: the bead is another
// holder's now. A refusal of an open bead still escalates (gt-favqpo).
func TestPassSupersededRejection(t *testing.T) {
	t.Parallel()
	superseded := func(rework bool) *land.Rejection {
		return &land.Rejection{Kind: land.RejectGate, Reason: "gate failed", Rework: rework,
			Superseded: true, RecordErr: errors.New("gt-abc changed during the landing (status closed)")}
	}
	for _, tc := range []struct {
		name            string
		rej             *land.Rejection
		wantEscalations int32
		wantComment     bool
	}{
		{"superseded human", superseded(false), 0, false},
		{"superseded revert", superseded(true), 0, false},
		{"open human", &land.Rejection{Kind: land.RejectReview, Reason: "no verdict"}, 1, true},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t)
				h.seedReady(t, "gt-abc")
				var escalations atomic.Int32
				h.w.Escalate = func(string, string, string) { escalations.Add(1) }
				hooks := &fakeRevertHooks{isRevert: true}
				h.w.Reverts = hooks
				h.lander.fn = func(int, land.Work) (land.Result, error) { return land.Result{}, tc.rej }
				if rep := h.w.Pass(context.Background()); rep.Rejected != 1 {
					t.Fatalf("report %v; want one rejection", rep)
				}
				synctest.Wait()
				if n, cs := escalations.Load(), h.comments(t, "gt-abc"); n != tc.wantEscalations || (len(cs) > 0) != tc.wantComment {
					t.Errorf("escalations %d, comments %q; want escalations %d, comment=%v", n, cs, tc.wantEscalations, tc.wantComment)
				}
				if len(h.cleared) != 1 || len(hooks.rejected) != 0 {
					t.Errorf("intent cleared %v, revert hook calls %v; want once and none", h.cleared, hooks.rejected)
				}
				if got, want := h.w.bead("gt-abc").until, h.now.Add(humanWaitBackoff); !got.Equal(want) {
					t.Errorf("next pass at %v; want the human wait %v", got, want)
				}
			})
		})
	}
}

// TestPassHumanRejectionWithRecordErrorEscalates: a rejection left for a
// human is escalated even when writing it to the bead failed; the operator
// hears at once, and the retry after rejectRecordBackoff re-raises it under
// the daemon's per-bead alert key (gt-j8ade).
func TestPassHumanRejectionWithRecordErrorEscalates(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t)
		h.seedReady(t, "gt-abc")
		var escalations atomic.Int32
		h.w.Escalate = func(string, string, string) { escalations.Add(1) }
		h.lander.fn = func(int, land.Work) (land.Result, error) {
			return land.Result{}, &land.Rejection{Kind: land.RejectReview, Reason: "no verdict", Rework: false, RecordErr: errors.New("bd down")}
		}
		h.w.Pass(context.Background())
		synctest.Wait()
		if n := escalations.Load(); n != 1 {
			t.Fatalf("escalated %d times; want 1", n)
		}
		if len(h.cleared) != 0 {
			t.Fatalf("intent cleared %v while the rejection is unrecorded", h.cleared)
		}
	})
}

// TestPassEscalatePanicIsRecoveredAndLogged: a broken alert path must not
// take the daemon down (gt-j8ade).
func TestPassEscalatePanicIsRecoveredAndLogged(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t)
		h.seedReady(t, "gt-abc")
		var mu sync.Mutex
		var logs []string
		h.w.Logf = func(format string, args ...any) {
			mu.Lock()
			defer mu.Unlock()
			logs = append(logs, fmt.Sprintf(format, args...))
		}
		h.w.Escalate = func(string, string, string) { panic("alert path broke") }
		h.lander.fn = func(int, land.Work) (land.Result, error) {
			return land.Result{}, &land.Rejection{Kind: land.RejectPolicy, Reason: "no_merge work never lands", Rework: false}
		}
		h.w.Pass(context.Background())
		synctest.Wait()
		mu.Lock()
		defer mu.Unlock()
		if !slices.ContainsFunc(logs, func(l string) bool { return strings.Contains(l, "panicked") && strings.Contains(l, "alert path broke") }) {
			t.Fatalf("logs %q; want the recovered panic", logs)
		}
	})
}

func TestPassRejectionWithRecordErrorBacksOff(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.lander.fn = func(int, land.Work) (land.Result, error) {
		return land.Result{}, &land.Rejection{Kind: land.RejectConflict, Reason: "conflict", Rework: true, RecordErr: errors.New("bd down")}
	}
	h.w.Pass(context.Background())
	h.w.Pass(context.Background())
	if len(h.lander.calls) != 1 {
		t.Fatalf("landed %d times; a half-written rejection must back off", len(h.lander.calls))
	}
	if len(h.cleared) != 0 {
		t.Fatalf("intent cleared %v while the bead may still be ready", h.cleared)
	}
}

func TestPassRecordErrorIsRepairedNextPassWithTheSameWork(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.lander.fn = func(n int, w land.Work) (land.Result, error) {
		if n == 1 {
			res := land.Result{LandedCommit: "cccccccc"}
			return res, &land.RecordError{Result: res, Err: errors.New("close failed")}
		}
		return land.Result{LandedCommit: "cccccccc"}, nil
	}
	rep := h.w.Pass(context.Background())
	if rep.Landed != 1 {
		t.Fatalf("first pass %v; want the landing counted", rep)
	}
	// The label is gone now (Land took it off before the close failed), so
	// only the pending repair can bring the bead back.
	if err := h.bd.Update("gt-abc", beads.UpdateOptions{RemoveLabels: []string{land.LabelReadyToLand}}); err != nil {
		t.Fatal(err)
	}
	h.remote.tips[branch] = "3333333333333333333333333333333333333333"
	rep = h.w.Pass(context.Background())
	if rep.Repaired != 1 || len(h.lander.calls) != 2 {
		t.Fatalf("second pass %v, calls %d; want one repair", rep, len(h.lander.calls))
	}
	if h.lander.calls[1].Head != tipHead {
		t.Fatalf("repair landed head %s; want the head that landed, %s", h.lander.calls[1].Head, tipHead)
	}
	h.w.Pass(context.Background())
	if len(h.lander.calls) != 2 {
		t.Fatal("a finished repair was attempted again")
	}
}

func TestPassRecordedLandingOnTargetIsRepairedNotRelanded(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.files.recs = []land.LandingRecord{{BeadID: "gt-abc", Rig: "gastown", Branch: branch, Head: "a932cb5a", Target: "main", LandedCommit: "6db29a35"}}
	h.remote.contains["6db29a35"] = true
	h.w.startupDone = true // exercise the per-bead check, not the startup sweep
	rep := h.w.Pass(context.Background())
	if len(h.lander.calls) != 1 || rep.Repaired != 1 {
		t.Fatalf("report %v, calls %d; want one repair", rep, len(h.lander.calls))
	}
	if got := h.lander.calls[0]; got.Head != "a932cb5a" {
		t.Fatalf("repair passed head %s; want the recorded head so Land finds its record", got.Head)
	}
	if h.remote.tipCalls != 0 {
		t.Fatal("the branch tip was read for a bead that already landed")
	}
}

func TestPassStaleRecordOffTargetLandsNormally(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.files.recs = []land.LandingRecord{{BeadID: "gt-abc", Branch: branch, Head: "old", Target: "main", LandedCommit: "rewound"}}
	h.w.Pass(context.Background())
	if len(h.lander.calls) != 1 || h.lander.calls[0].Head != tipHead {
		t.Fatalf("calls %+v; want a normal landing of the tip", h.lander.calls)
	}
}

func TestPassStartupRepairsOpenBeadsFromTheLandingsFile(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.bd.Seed(beads.Issue{ID: "gt-old", Title: "done", Status: "in_progress", Type: "task", Assignee: "gastown/polecats/ruby"})
	h.bd.Seed(beads.Issue{ID: "gt-closed", Title: "done", Status: "closed", Type: "task"})
	h.files.recs = []land.LandingRecord{
		{BeadID: "gt-closed", Branch: "b1", Head: "h1", Target: "main", LandedCommit: "l1"},
		{BeadID: "gt-old", Rig: "gastown", Branch: "b2", Head: "h2", Target: "main", LandedCommit: "l2"},
	}
	h.remote.contains["l1"], h.remote.contains["l2"] = true, true
	rep := h.w.Pass(context.Background())
	if rep.Repaired != 1 || len(h.lander.calls) != 1 || h.lander.calls[0].BeadID != "gt-old" || h.lander.calls[0].Worker != "ruby" {
		t.Fatalf("report %v calls %+v; want gt-old repaired for ruby", rep, h.lander.calls)
	}
}

func TestPassInfraFailureParksAndAnnouncesEachAttempt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	cs := newCountingStore()
	h.bd = cs.Fake
	h.w.Beads = cs
	h.seedReady(t, "gt-abc")
	h.lander.fn = func(int, land.Work) (land.Result, error) {
		return land.Result{}, &land.InfraError{Stage: "gate", Err: errors.New("make: not found")}
	}
	for i := 0; i < infraAnnounceAfter+2; i++ {
		h.w.Pass(context.Background())
		cs.reset()
		h.w.Pass(context.Background()) // inside the backoff: not even read
		if n := cs.countOf("Show", "Children", "Comments", "AddComment"); n != 0 {
			t.Fatalf("the pass inside the backoff made %d reads of the bead; want it held on the row it left", n)
		}
		h.now = h.now.Add(infraParkWait)
	}
	if len(h.lander.calls) != infraAnnounceAfter+2 {
		t.Fatalf("landed %d times; want one attempt per backoff window", len(h.lander.calls))
	}
	comments := h.comments(t, "gt-abc")
	if len(comments) != infraAnnounceAfter+2 || !strings.Contains(comments[0], "infrastructure") {
		t.Fatalf("comments %q; want one infrastructure notice per failed attempt", comments)
	}
	if len(h.cleared) != 0 {
		t.Fatal("intent cleared on an infrastructure failure")
	}
}

// TestPanicFailureParksWithThePanic: a panicked landing parks its bead at the
// landing stage, names the panic and counts one failure (gt-a04j16).
func TestPanicFailureParksWithThePanic(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	var rep Report
	h.w.panicFailure(land.Work{BeadID: "gt-abc"}, "index out of range", &rep)
	st := h.w.bead("gt-abc")
	if !st.parked || st.stage != "landing" || st.lastErr != "landing panicked: index out of range" || rep.Failed != 1 {
		t.Fatalf("parked %v stage %q lastErr %q report %v; want parked at landing, naming the panic, one failure", st.parked, st.stage, st.lastErr, rep)
	}
}

// TestPanicFailureCountsEachPanic: a second panic on the same bead is a second
// failure in the run (gt-a04j16).
func TestPanicFailureCountsEachPanic(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	var rep Report
	h.w.panicFailure(land.Work{BeadID: "gt-abc"}, "first", &rep)
	h.w.panicFailure(land.Work{BeadID: "gt-abc"}, "second", &rep)
	if st := h.w.bead("gt-abc"); rep.Failed != 2 || st.failures != 2 {
		t.Fatalf("report %v failures %d; want the second panic counted as a second failure", rep, st.failures)
	}
}

// panicBead seeds the bead a panicked landing is for and returns its work.
func panicBead(h *harness) land.Work {
	h.bd.Seed(beads.Issue{ID: "gt-abc", Title: "work", Status: "hooked", Type: "task"})
	return land.Work{BeadID: "gt-abc", Branch: branch, Head: noteHead}
}

// TestPanicFailureLabelsTheBeadNeedsOverseer: the merge may be on the target (gt-c8y6us).
func TestPanicFailureLabelsTheBeadNeedsOverseer(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.w.panicFailure(panicBead(h), "index out of range", &Report{})
	if is, err := h.bd.Show("gt-abc"); err != nil || !beads.HasLabel(is, land.LabelNeedsOverseer) {
		t.Fatalf("show %v; want %s on a panicked landing's bead", err, land.LabelNeedsOverseer)
	}
}

// TestPanicFailureAnnouncesThePanicOnce: one comment, unchecked target, no infra text, and each panic escalates (gt-c8y6us).
func TestPanicFailureAnnouncesThePanicOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t)
		got := make(chan string, 2)
		h.w.Escalate = func(_, _, message string) { got <- message }
		work := panicBead(h)
		h.w.panicFailure(work, "index out of range", &Report{})
		h.w.panicFailure(work, "index out of range", &Report{})
		synctest.Wait()
		if n := len(got); n != 2 {
			t.Fatalf("%d escalations for two panics; want one per panic", n)
		}
		if cs := h.comments(t, "gt-abc"); len(cs) != 1 || !strings.Contains(cs[0], "panicked at an unknown stage") || !strings.Contains(cs[0], "unchecked") || strings.Contains(cs[0], "no rework needed") {
			t.Fatalf("comments %q; want one panic announcement with the target unchecked, not the infrastructure text", cs)
		}
	})
}

// TestPanicFailureEscalatesWithTheAnnouncement: one escalation, same text (gt-c8y6us).
func TestPanicFailureEscalatesWithTheAnnouncement(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t)
		got := make(chan string, 2)
		h.w.Escalate = func(id, lane, message string) { got <- id + "|" + lane + "|" + message }
		h.w.panicFailure(panicBead(h), "index out of range", &Report{})
		synctest.Wait()
		if n := len(got); n != 1 {
			t.Fatalf("%d escalations for one panic; want one", n)
		}
		var msg string
		select {
		case msg = <-got:
		default:
		}
		cs := h.comments(t, "gt-abc")
		if len(cs) != 1 || msg != "gt-abc|"+land.LaneOf(branch)+"|"+cs[0] {
			t.Fatalf("escalation %q, comments %q; want one escalation for the bead's lane with the comment's text", msg, cs)
		}
	})
}

// TestPanicFailureLabelFailureIsLoggedAndStillAnnounces: a failed label write is logged, not fatal (gt-c8y6us).
func TestPanicFailureLabelFailureIsLoggedAndStillAnnounces(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t)
		h.w.Beads = failingUpdateStore{Fake: h.bd, err: errors.New("bd: write refused")}
		var logs []string
		h.w.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
		got := make(chan string, 2)
		h.w.Escalate = func(_, _, message string) { got <- message }
		h.w.panicFailure(panicBead(h), "index out of range", &Report{})
		synctest.Wait()
		if !strings.Contains(strings.Join(logs, "\n"), "bd: write refused") {
			t.Errorf("logs %q; want the failed label write logged", logs)
		}
		if n := len(h.comments(t, "gt-abc")); n != 1 || len(got) != 1 {
			t.Fatalf("comments %d, escalations %d; want the announcement and one escalation still made", n, len(got))
		}
	})
}

func TestPassRaceRetriesNextPassWithoutBackoff(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.lander.fn = func(n int, _ land.Work) (land.Result, error) {
		if n == 1 {
			return land.Result{}, &land.RaceError{Target: "main", Expected: "a", Actual: "b"}
		}
		return land.Result{LandedCommit: "c"}, nil
	}
	h.w.Pass(context.Background())
	rep := h.w.Pass(context.Background())
	if rep.Landed != 1 || len(h.lander.calls) != 2 {
		t.Fatalf("report %v, calls %d; want the second pass to land", rep, len(h.lander.calls))
	}
}

// TestPassRebuildRaceIsNotAFailure: on a cut-over rig the outdated-branch
// guard refusing the merge is the normal rebuild, so it is retried without
// being counted as a failed landing.
func TestPassRebuildRaceIsNotAFailure(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.lander.fn = func(n int, _ land.Work) (land.Result, error) {
		if n == 1 {
			return land.Result{}, &land.RaceError{Target: "main", Rebuild: true}
		}
		return land.Result{LandedCommit: "c"}, nil
	}
	first := h.w.Pass(context.Background())
	if first.Failed != 0 {
		t.Fatalf("report %v; want the rebuild not counted as a failure", first)
	}
	rep := h.w.Pass(context.Background())
	if rep.Landed != 1 || len(h.lander.calls) != 2 {
		t.Fatalf("report %v, calls %d; want the next pass to land", rep, len(h.lander.calls))
	}
}

func TestPassReadBackBacksOffAndAnnounces(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.lander.fn = func(int, land.Work) (land.Result, error) {
		return land.Result{}, &land.InfraError{Stage: "read-back", Err: fmt.Errorf("%w: tip is x", land.ErrReadBack)}
	}
	h.w.Pass(context.Background())
	h.now = h.now.Add(readBackBackoff - time.Minute)
	h.w.Pass(context.Background())
	if len(h.lander.calls) != 1 {
		t.Fatalf("landed %d times inside the read-back backoff", len(h.lander.calls))
	}
	if cs := h.comments(t, "gt-abc"); len(cs) != 1 || !strings.Contains(cs[0], "read-back") {
		t.Fatalf("comments %q; want one read-back notice", cs)
	}
}

func TestPassFallsBackToTheSubmissionComment(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.bd.Seed(beads.Issue{ID: "gt-abc", Title: "work", Status: "hooked", Type: "task", Assignee: "gastown/polecats/opal", Labels: []string{land.LabelReadyToLand}})
	if err := h.bd.AddComment("gt-abc", "Submitted for landing: polecat/opal/old @ 0123abcd onto main (attempt 1)"); err != nil {
		t.Fatal(err)
	}
	if err := h.bd.AddComment("gt-abc", "Submitted for landing: "+branch+" @ 1111aaaa onto main (attempt 2)"); err != nil {
		t.Fatal(err)
	}
	h.w.Pass(context.Background())
	if len(h.lander.calls) != 1 || h.lander.calls[0].Branch != branch || h.lander.calls[0].Worker != "opal" {
		t.Fatalf("calls %+v; want the latest comment's branch", h.lander.calls)
	}
}

func TestPassWithNoLandingRequestWaitsForHuman(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.bd.Seed(beads.Issue{ID: "gt-abc", Title: "work", Status: "hooked", Type: "task", Labels: []string{land.LabelReadyToLand}})
	rep := h.w.Pass(context.Background())
	if rep.Skipped != 1 || len(h.lander.calls) != 0 || len(h.comments(t, "gt-abc")) != 1 {
		t.Fatalf("report %v, calls %d; want a skip with one annotation", rep, len(h.lander.calls))
	}
}

func TestPassSkipsClosedAndUnlabeled(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.bd.Seed(beads.Issue{ID: "gt-x", Title: "x", Status: "open", Type: "task"})
	h.seedReady(t, "gt-abc")
	if err := h.bd.ForceCloseWithReason("done", "gt-abc"); err != nil {
		t.Fatal(err)
	}
	h.w.Pass(context.Background())
	if len(h.lander.calls) != 0 {
		t.Fatalf("landed %+v; nothing is ready", h.lander.calls)
	}
}

// TestPassLeavesAParkedReadyBead covers the operator's hold on a submission:
// deferring a ready bead parks it, and the worker must not land work the
// health count already reports as 0 pending (gt-y7n1u).
func TestPassLeavesAParkedReadyBead(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	deferred := string(beads.StatusDeferred)
	if err := h.bd.Update("gt-abc", beads.UpdateOptions{Status: &deferred}); err != nil {
		t.Fatal(err)
	}
	rep := h.w.Pass(context.Background())
	if len(h.lander.calls) != 0 {
		t.Fatalf("landed a parked bead: %+v", h.lander.calls)
	}
	if len(h.comments(t, "gt-abc")) != 0 {
		t.Errorf("comments %q; a parked bead is left alone, not annotated", h.comments(t, "gt-abc"))
	}
	if rep.Skipped != 0 {
		t.Errorf("report %v; a parked bead is out of the queue, not skipped", rep)
	}
}

func TestPassStopsWhenContextIsDone(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	h.w.Pass(ctx)
	if len(h.lander.calls) != 0 {
		t.Fatal("landed after the context was cancelled")
	}
}

func TestClassify(t *testing.T) {
	t.Parallel()
	bg := context.Background()
	cancelled, cancel := context.WithCancel(bg)
	cancel()
	for _, tc := range []struct {
		name string
		ctx  context.Context
		err  error
		want outcome
	}{
		{"nil", bg, nil, outLanded},
		{"record", bg, &land.RecordError{Err: errors.New("x")}, outRecordIncomplete},
		{"rework", bg, &land.Rejection{Rework: true}, outRejectedRework},
		{"human", bg, &land.Rejection{Rework: false}, outRejectedHuman},
		{"race", bg, &land.RaceError{}, outRace},
		{"not ready", bg, fmt.Errorf("%w: gone", land.ErrNotReady), outNotReady},
		{"read-back", bg, &land.InfraError{Stage: "read-back", Err: fmt.Errorf("%w: x", land.ErrReadBack)}, outReadBack},
		{"cancelled", cancelled, &land.InfraError{Stage: "gate", Err: context.Canceled}, outCanceled},
		{"infra", bg, &land.InfraError{Stage: "gate", Err: errors.New("boom")}, outInfra},
		{"timeout is infra", bg, &land.InfraError{Stage: "gate", Err: context.DeadlineExceeded}, outInfra},
	} {
		if got := classify(tc.ctx, tc.err); got != tc.want {
			t.Errorf("%s: classify = %d, want %d", tc.name, got, tc.want)
		}
	}
}

// readyIssue is a ready-to-land bead submitted at submitted (RFC 3339; "" for
// a bead submitted before the note carried a time) and last updated at
// updated. A comment moves updated, never submitted.
func readyIssue(id string, priority int, submitted, updated string) *beads.Issue {
	var at time.Time
	if submitted != "" {
		var err error
		if at, err = time.Parse(time.RFC3339, submitted); err != nil {
			panic(err)
		}
	}
	w := land.Work{Branch: branch, Head: noteHead, Target: "main", Worker: "opal", Submitted: at}
	return &beads.Issue{ID: id, Priority: priority, UpdatedAt: updated, Labels: []string{land.LabelReadyToLand}, Notes: land.FormatReadyNote(w)}
}

func order(is []*beads.Issue) string {
	var got []string
	for _, i := range is {
		got = append(got, i.ID)
	}
	return strings.Join(got, ",")
}

// Two beads submitted at the same time: the P1 lands before the P2, so a
// throughput fix does not wait behind queued P2 work at the same submission
// time (gt-t2jhf).
func TestSortByLandingOrderBreaksSameTimeByPriority(t *testing.T) {
	t.Parallel()
	is := []*beads.Issue{
		readyIssue("gt-p2", 2, "2026-09-30T10:00:00Z", "2026-09-30T10:00:00Z"),
		readyIssue("gt-p1", 1, "2026-09-30T10:00:00Z", "2026-09-30T10:00:00Z"),
	}
	sortByLandingOrder(is)
	if got := order(is); got != "gt-p1,gt-p2" {
		t.Fatalf("order %s; want the P1 first", got)
	}
}

// A comment on a submitted bead moves its last update, never its place in the
// queue: ordering by last update pushed reviewed work behind work submitted
// after it (gt-t2jhf).
func TestSortByLandingOrderIgnoresComments(t *testing.T) {
	t.Parallel()
	is := []*beads.Issue{
		readyIssue("gt-reviewed", 2, "2026-09-30T10:00:00Z", "2026-09-30T13:00:00Z"),
		readyIssue("gt-unreviewed", 2, "2026-09-30T11:00:00Z", "2026-09-30T11:00:00Z"),
	}
	sortByLandingOrder(is)
	if got := order(is); got != "gt-reviewed,gt-unreviewed" {
		t.Fatalf("order %s; want the comment not to have reordered the queue", got)
	}
}

// A bead submitted before the note carried a time is ordered by its last
// update, the only order it ever had.
func TestSortByLandingOrderFallsBackToTheLastUpdate(t *testing.T) {
	t.Parallel()
	is := []*beads.Issue{
		readyIssue("gt-newer", 2, "", "2026-09-30T12:00:00Z"),
		readyIssue("gt-older", 2, "", "2026-09-30T10:00:00Z"),
	}
	sortByLandingOrder(is)
	if got := order(is); got != "gt-older,gt-newer" {
		t.Fatalf("order %s; want the older bead first", got)
	}
}

func TestSortByLandingOrderBreaksTiesByID(t *testing.T) {
	t.Parallel()
	is := []*beads.Issue{
		readyIssue("gt-c", 2, "2026-09-30T10:00:00Z", "2026-09-30T10:00:00Z"),
		readyIssue("gt-b", 2, "2026-09-30T10:00:00Z", "2026-09-30T10:00:00Z"),
		readyIssue("gt-a", 2, "2026-09-30T10:00:00Z", "2026-09-30T10:00:00Z"),
	}
	sortByLandingOrder(is)
	if got := order(is); got != "gt-a,gt-b,gt-c" {
		t.Fatalf("order %s; want ID order", got)
	}
}

// A P3 submitted an hour before a P1 lands first: the queue ahead of a
// submission is all that may delay it, so a low priority cannot wait behind
// later higher-priority work (gt-rrwwet).
func TestSortByLandingOrderTakesOldestFirst(t *testing.T) {
	t.Parallel()
	is := []*beads.Issue{
		readyIssue("gt-p1", 1, "2026-09-30T11:00:00Z", "2026-09-30T11:00:00Z"),
		readyIssue("gt-p3", 3, "2026-09-30T10:00:00Z", "2026-09-30T10:00:00Z"),
	}
	sortByLandingOrder(is)
	if got := order(is); got != "gt-p3,gt-p1" {
		t.Fatalf("order %s; want the older P3 first", got)
	}
}

// A P0 lands ahead of every non-P0 however late it was submitted (gt-rrwwet).
func TestSortByLandingOrderLandsP0First(t *testing.T) {
	t.Parallel()
	is := []*beads.Issue{
		readyIssue("gt-p3", 3, "2026-09-30T10:00:00Z", "2026-09-30T10:00:00Z"),
		readyIssue("gt-p0", 0, "2026-09-30T12:00:00Z", "2026-09-30T12:00:00Z"),
	}
	sortByLandingOrder(is)
	if got := order(is); got != "gt-p0,gt-p3" {
		t.Fatalf("order %s; want the P0 first", got)
	}
}

// A P0 submitted after an older P2 still sorts first: the P0 rule outranks
// submission time (gt-vltd6l).
func TestSortByLandingOrderP0First(t *testing.T) {
	t.Parallel()
	is := []*beads.Issue{
		readyIssue("gt-p2", 2, "2026-09-30T10:00:00Z", "2026-09-30T10:00:00Z"),
		readyIssue("gt-p0", 0, "2026-09-30T11:00:00Z", "2026-09-30T11:00:00Z"),
	}
	sortByLandingOrder(is)
	if got := order(is); got != "gt-p0,gt-p2" {
		t.Fatalf("order %s; want the P0 first", got)
	}
}

func TestPolecatFromAssignee(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"gastown/polecats/opal": "opal", crewSeat: "", "": "", "opal": ""} {
		if got := polecatFromAssignee(in); got != want {
			t.Errorf("polecatFromAssignee(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPassResubmissionAfterALandingLandsNormally(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	rec := land.LandingRecord{BeadID: "gt-abc", Rig: "gastown", Branch: branch, Head: "oldhead", Target: "main", LandedCommit: "l1", Route: "daemon"}
	notes := rec.NoteBlock() + "\n" + land.FormatReadyNote(land.Work{Branch: branch, Head: noteHead, Target: "main", Worker: "opal"})
	h.bd.Seed(beads.Issue{ID: "gt-abc", Title: "work", Status: "hooked", Type: "task", Assignee: "gastown/polecats/opal",
		Labels: []string{land.LabelReadyToLand}, Notes: notes})
	h.files.recs = []land.LandingRecord{rec}
	h.remote.contains["l1"] = true
	rep := h.w.Pass(context.Background())
	if rep.Landed != 1 || len(h.lander.calls) != 1 || h.lander.calls[0].Head != tipHead {
		t.Fatalf("report %v calls %+v; the new submission must land from its tip, not repair the old landing", rep, h.lander.calls)
	}
}

func TestPassStartupLeavesAReopenedLandedBead(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	rec := land.LandingRecord{BeadID: "gt-old", Rig: "gastown", Branch: "b", Head: "h", Target: "main", LandedCommit: "l1", Route: "daemon"}
	// Recorded and label removed, then a human reopened it.
	h.bd.Seed(beads.Issue{ID: "gt-old", Title: "done", Status: "open", Type: "task", Notes: rec.NoteBlock()})
	h.files.recs = []land.LandingRecord{rec, {BeadID: "gt-manual", Branch: "b", Head: "h", Target: "main", LandedCommit: "l2", Route: "overseer-manual"}}
	h.bd.Seed(beads.Issue{ID: "gt-manual", Title: "m", Status: "open", Type: "task"})
	h.remote.contains["l1"], h.remote.contains["l2"] = true, true
	h.w.Pass(context.Background())
	if len(h.lander.calls) != 0 {
		t.Fatalf("startup repair touched %+v; a reopened bead and another route's record are not the worker's", h.lander.calls)
	}
}

func TestPassOMRejectionCommentCarriesTheVerdict(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.lander.fn = func(int, land.Work) (land.Result, error) {
		return land.Result{}, &land.Rejection{Kind: land.RejectReview, Rework: true, Reason: "om requested changes (score 0.41, 2 finding(s))",
			ReviewScore: 0.41, ReviewVerdict: land.VerdictRequestChanges, ReviewSummary: "Retry loop drops the last error.",
			Findings: []land.Finding{{Severity: "major", Path: "a.go", Line: 9, Title: "error dropped"}, {Severity: "minor", Path: "b.go", Title: "naming"}}}
	}
	h.w.Pass(context.Background())
	cs := h.comments(t, "gt-abc")
	if len(cs) != 1 {
		t.Fatalf("comments %q; want exactly one on the work bead", cs)
	}
	for _, want := range []string{ReworkComment, "om verdict: request_changes, score 0.41", "Retry loop drops the last error.", "[major] a.go:9 error dropped", "[minor] b.go naming"} {
		if !strings.Contains(cs[0], want) {
			t.Errorf("comment lacks %q:\n%s", want, cs[0])
		}
	}
}

// TestPassFindingRefusalCommentsTheApproveItRefused: a landing om approved and
// the finding rules refused names the approve, so the author is not told om
// asked for changes it never asked for (gt-oi4je).
func TestPassFindingRefusalCommentsTheApproveItRefused(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.lander.fn = func(int, land.Work) (land.Result, error) {
		return land.Result{}, &land.Rejection{Kind: land.RejectReview, Rework: true,
			Reason:        "a major finding blocks the landing at any score",
			ReviewScore:   0.90,
			ReviewVerdict: land.VerdictApprove,
			ReviewSummary: "Clear change with one real problem.",
			Findings:      []land.Finding{{Severity: "major", Path: "a.go", Line: 9, Title: "error dropped"}}}
	}
	h.w.Pass(context.Background())
	cs := h.comments(t, "gt-abc")
	if len(cs) != 1 {
		t.Fatalf("comments %q; want exactly one on the work bead", cs)
	}
	for _, want := range []string{"a major finding blocks the landing at any score", "om verdict: approve, score 0.90", "Clear change with one real problem.", "[major] a.go:9 error dropped"} {
		if !strings.Contains(cs[0], want) {
			t.Errorf("comment lacks %q:\n%s", want, cs[0])
		}
	}
	if strings.Contains(cs[0], "request_changes") {
		t.Errorf("the comment claims om asked for changes on an approve:\n%s", cs[0])
	}
}

// gt-nxvpe: while the daemon drains for an upgrade restart, a pass claims
// nothing new.
func TestPassDrainingStartsNoLanding(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-a")
	h.w.Draining = func() bool { return true }
	h.w.Pass(context.Background())
	if len(h.lander.calls) != 0 {
		t.Fatalf("landed while draining: %v", h.lander.calls)
	}
	if h.remote.tipCalls != 0 {
		t.Fatalf("watched the target while draining: %d tip reads", h.remote.tipCalls)
	}
}

// The landing in flight finishes; the next ready bead is not claimed.
func TestPassDrainFinishesCurrentLandingOnly(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-a")
	h.seedReady(t, "gt-b")
	draining := false
	h.w.Draining = func() bool { return draining }
	h.lander.fn = func(int, land.Work) (land.Result, error) {
		draining = true // the restart marker appears mid-landing
		return land.Result{LandedCommit: "cccccccccc", PatchID: "pppppppppp"}, nil
	}
	rep := h.w.Pass(context.Background())
	if len(h.lander.calls) != 1 || rep.Landed != 1 {
		t.Fatalf("calls=%d landed=%d, want exactly the in-flight landing", len(h.lander.calls), rep.Landed)
	}
	// After the restart the next pass resumes.
	draining = false
	h.w.Pass(context.Background())
	if len(h.lander.calls) != 2 {
		t.Fatalf("calls=%d, want the second bead landed once draining ends", len(h.lander.calls))
	}
}

const panicBoom = "landing seam boom"

// panickingPass runs one pass: gt-a's landing panics, gt-b's lands (gt-32xqe6).
func panickingPass(t *testing.T, onPanic func(any)) (*harness, Report) {
	t.Helper()
	h := newHarness(t)
	h.seedReadyAt(t, "gt-a", 1, "2026-09-30T10:00:00Z")
	h.seedReadyAt(t, "gt-b", 2, "2026-09-30T10:00:00Z")
	h.lander.fn = func(_ int, w land.Work) (land.Result, error) {
		if w.BeadID == "gt-a" {
			panic(panicBoom)
		}
		return land.Result{LandedCommit: "cccccccccc", PatchID: "pppppppppp"}, nil
	}
	h.w.OnPanic = onPanic
	return h, h.w.Pass(context.Background())
}

// A panic in one bead's landing parks that bead through panicFailure, runs
// OnPanic once with the value and lands the next bead (gt-32xqe6).
func TestPatrolGuardLandOnePanic(t *testing.T) {
	t.Parallel()
	var panics []any
	h, rep := panickingPass(t, func(r any) { panics = append(panics, r) })
	if rep.Failed != 1 || rep.Landed != 1 {
		t.Fatalf("report %v; want gt-a failed and gt-b landed", rep)
	}
	if st := h.w.bead("gt-a"); !st.parked || st.stage == "" || !strings.Contains(st.lastErr, panicBoom) {
		t.Fatalf("gt-a parked=%v stage=%q lastErr=%q; want it parked with a stage naming the panic", st.parked, st.stage, st.lastErr)
	}
	// panicFailure's announcement, not infraFailure's "no rework needed".
	if cs := h.comments(t, "gt-a"); len(cs) != 1 || !strings.Contains(cs[0], "panicked at an unknown stage") || strings.Contains(cs[0], "no rework needed") {
		t.Fatalf("gt-a comments %q; want one panic announcement", cs)
	}
	if len(panics) != 1 || panics[0] != panicBoom {
		t.Fatalf("OnPanic got %v; want the panic value once", panics)
	}
}

// With OnPanic nil the guard still parks the bead and the next one still lands (gt-32xqe6).
func TestPatrolGuardLandOnePanicWithoutOnPanic(t *testing.T) {
	t.Parallel()
	h, rep := panickingPass(t, nil)
	if rep.Failed != 1 || rep.Landed != 1 || !h.w.bead("gt-a").parked {
		t.Fatalf("report %v; want gt-a parked and gt-b landed", rep)
	}
}

const pollBoom = "poll boom"

// pollPanic is a post-land trigger whose first verdict poll panics (gt-7pfcie).
type pollPanic struct{ polls int }

func (p *pollPanic) Trigger(context.Context, PostLand) {}
func (p *pollPanic) PollPending(context.Context) {
	if p.polls++; p.polls == 1 {
		panic(pollBoom)
	}
}

// A panic in the poll before a landing parks no bead: the bead lands, OnPanic runs
// once and one line is logged (gt-7pfcie).
func TestPatrolGuardLandOnePollPanic(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-a")
	h.w.PostLand = &pollPanic{}
	var panics, logs []string
	h.w.OnPanic = func(r any) { panics = append(panics, fmt.Sprint(r)) }
	h.w.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	rep := h.w.Pass(context.Background())
	if is, err := h.bd.Show("gt-a"); rep.Landed != 1 || h.w.bead("gt-a").parked || len(h.comments(t, "gt-a")) != 0 || err != nil || beads.HasLabel(is, land.LabelNeedsOverseer) {
		t.Fatalf("report %v; want gt-a landed, not parked, no comment, no %s", rep, land.LabelNeedsOverseer)
	}
	if len(panics) != 1 || panics[0] != pollBoom || !h.w.lastPollEnd.Equal(h.now) || strings.Count(strings.Join(logs, "\n"), "pending-verdict poll panicked: "+pollBoom) != 1 {
		t.Fatalf("OnPanic %q, lastPollEnd %v, logs %q; want the panic once, lastPollEnd set and one log line", panics, h.w.lastPollEnd, logs)
	}
}

// A panic in the poll at the end of a pass, with no ready bead, runs OnPanic once,
// and the sweep and the backoff snapshot after it still run (gt-s2y46j).
func TestPatrolGuardPassEndPollPanic(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.w.PostLand, h.w.WatchTarget = &pollPanic{}, "main"
	backoff := &fakeBackoff{}
	h.w.Backoff = backoff
	h.w.state = map[string]*beadState{"gt-abc": {failures: 1, until: h.now.Add(time.Hour), stage: "push", lastErr: "refused"}}
	var panics, logs []string
	h.w.OnPanic = func(r any) { panics = append(panics, fmt.Sprint(r)) }
	h.w.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	h.w.Pass(context.Background())
	if len(panics) != 1 || panics[0] != pollBoom || strings.Count(strings.Join(logs, "\n"), "pending-verdict poll panicked: "+pollBoom) != 1 {
		t.Fatalf("OnPanic %q, logs %q; want the poll's panic once and one log line", panics, logs)
	}
	if h.remote.listCalls != 1 {
		t.Fatalf("leftover listings = %d; want the sweep after the poll to run once", h.remote.listCalls)
	}
	if snap := backoff.last(t); len(snap.Beads) != 1 || snap.Beads[0].BeadID != "gt-abc" || !snap.Beads[0].NextTry.Equal(h.now.Add(time.Hour)) {
		t.Fatalf("snapshot %+v; want gt-abc's backoff written after the poll", snap)
	}
}

// No restart pending: passes land back to back.
func TestPassWithoutDrainLandsEverything(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-a")
	h.seedReady(t, "gt-b")
	h.w.Draining = func() bool { return false }
	h.w.Pass(context.Background())
	if len(h.lander.calls) != 2 {
		t.Fatalf("calls=%d, want 2", len(h.lander.calls))
	}
}

// Beads submitted at the same time: the pass lands the P1 before the P2, so the
// drain that follows pays for the fix that matters first (gt-t2jhf).
func TestPassLandsSameTimeByPriority(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReadyAt(t, "gt-p2", 2, "2026-09-30T10:00:00Z")
	h.seedReadyAt(t, "gt-p1", 1, "2026-09-30T10:00:00Z")
	rep := h.w.Pass(context.Background())
	if rep.Landed != 2 {
		t.Fatalf("report %v; want both landed", rep)
	}
	var landed []string
	for _, c := range h.lander.calls {
		landed = append(landed, c.BeadID)
	}
	if got := strings.Join(landed, ","); got != "gt-p1,gt-p2" {
		t.Fatalf("landed %s; want the P1 first", got)
	}
}

// passLandingOrder runs one pass over the seeded queue and returns the bead ids
// the lander was called with, in call order. A pass that does not land every
// seeded bead fails the test.
func passLandingOrder(t *testing.T, h *harness, seeded int) string {
	t.Helper()
	rep := h.w.Pass(context.Background())
	if rep.Landed != seeded {
		t.Fatalf("report %v; want all %d landed", rep, seeded)
	}
	var landed []string
	for _, c := range h.lander.calls {
		landed = append(landed, c.BeadID)
	}
	return strings.Join(landed, ",")
}

// A P0 submitted after an older P2 lands first at the pass, not only in the
// sort: the pass lands the P0 ahead of the P2 it was queued behind (gt-vltd6l).
func TestPassLandsP0AheadOfAnOlderP2(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReadyAt(t, "gt-p2", 2, "2026-09-30T10:00:00Z")
	h.seedReadyAt(t, "gt-p0", 0, "2026-09-30T10:30:00Z")
	if got := passLandingOrder(t, h, 2); got != "gt-p0,gt-p2" {
		t.Fatalf("landed %s; want the P0 first", got)
	}
}

// Equal submission times land by priority, then by id, at the pass: the P1
// lands before the P2 at the same time, and two beads at the same priority and
// time land in id order (gt-vltd6l).
func TestPassLandsEqualTimesByPriorityThenID(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReadyAt(t, "gt-b", 2, "2026-09-30T10:00:00Z")
	h.seedReadyAt(t, "gt-a", 1, "2026-09-30T10:00:00Z")
	if got := passLandingOrder(t, h, 2); got != "gt-a,gt-b" {
		t.Fatalf("landed %s; want the P1 first", got)
	}

	h = newHarness(t)
	h.seedReadyAt(t, "gt-b", 2, "2026-09-30T10:00:00Z")
	h.seedReadyAt(t, "gt-a", 2, "2026-09-30T10:00:00Z")
	if got := passLandingOrder(t, h, 2); got != "gt-a,gt-b" {
		t.Fatalf("landed %s; want the id order", got)
	}

	// The id order above agrees with the priority order, so it cannot show the
	// priority rule is applied: here the id order and the priority disagree.
	h = newHarness(t)
	h.seedReadyAt(t, "gt-a", 2, "2026-09-30T10:00:00Z")
	h.seedReadyAt(t, "gt-b", 1, "2026-09-30T10:00:00Z")
	if got := passLandingOrder(t, h, 2); got != "gt-b,gt-a" {
		t.Fatalf("landed %s; want the P1 first over the lower id", got)
	}
}

func TestPassReportsActiveBead(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-a")
	var seen []string
	h.w.Active = func(id string) { seen = append(seen, id) }
	h.w.Pass(context.Background())
	if strings.Join(seen, ",") != "gt-a," {
		t.Fatalf("Active calls = %q, want gt-a then cleared", seen)
	}
}

func ciSilenceErr() error {
	return &land.InfraError{Stage: "ci", Err: fmt.Errorf(
		"%w: ci / gate (push) reported nothing on the candidate candidate (land/gt-abc) within its wait window", land.ErrCISilence)}
}

// TestClassifyCISilenceIsInfrastructure: the candidate gate reporting no
// verdict is an infrastructure outcome, never the rework a red CI verdict is.
func TestClassifyCISilenceIsInfrastructure(t *testing.T) {
	t.Parallel()
	if got := classify(context.Background(), ciSilenceErr()); got != outInfra {
		t.Fatalf("classify(CI silence) = %v, want outInfra", got)
	}
	red := &land.Rejection{Kind: land.RejectGate, Rework: true, Reason: "the candidate gate ci / gate (push) failed on the merged tree"}
	if got := classify(context.Background(), red); got != outRejectedRework {
		t.Fatalf("classify(CI red) = %v, want outRejectedRework", got)
	}
}

// TestWorkerCarriesAStillRunningGateToTheNextAttempt: a gate left running hands
// its SHA to the bead's next landing as Work.PendingGate, any other outcome
// clears it, and the error is not counted as a CI silence (gt-bbh235).
func TestWorkerCarriesAStillRunningGateToTheNextAttempt(t *testing.T) {
	t.Parallel()
	running := func(sha string) error { return &land.StillRunningError{SHA: sha, RunID: 7} }
	for _, tc := range []struct {
		name string
		errs []error // nil lands
		want []string
	}{
		{"carried", []error{running("abc"), nil}, []string{"", "abc"}},
		{"cleared after a landing", []error{running("abc"), nil, nil}, []string{"", "abc", ""}},
		{"not a CI silence", []error{running("abc")}, []string{""}},
		{"still running after the park expired", []error{running("abc"), running("def"), nil}, []string{"", "abc", "def"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.seedReady(t, "gt-abc")
			var escalations atomic.Int32
			h.w.Escalate = func(string, string, string) { escalations.Add(1) }
			h.lander.fn = func(n int, _ land.Work) (land.Result, error) { return land.Result{}, tc.errs[n-1] }
			// A still-running error parks the bead; the park ending lets the next
			// pass try again, with the pending SHA still on the bead.
			for i, want := range tc.want {
				h.w.Pass(context.Background())
				if len(h.lander.calls) != i+1 {
					t.Fatalf("after attempt %d Land was called %d times; want %d", i+1, len(h.lander.calls), i+1)
				}
				if got := h.lander.calls[i].PendingGate; got != want {
					t.Fatalf("attempt %d carried PendingGate %q; want %q", i+1, got, want)
				}
				h.now = h.now.Add(infraParkWait)
			}
			if s, e := h.w.bead("gt-abc").ciSilences, escalations.Load(); s != 0 || e != 0 {
				t.Fatalf("still-running gate counted %d CI silences and %d escalations; want none", s, e)
			}
		})
	}
}

// TestWorkerCancelsAHeldGateRunPastTheHoldBound: a parked bead's still-running
// gate is kept until it is GateHold old, then its run is canceled once with its
// id, and a later pass does not cancel it again (gt-0q3o7x).
func TestWorkerCancelsAHeldGateRunPastTheHoldBound(t *testing.T) {
	t.Parallel()
	const hold = 20 * time.Minute
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.lander.fn = func(int, land.Work) (land.Result, error) {
		return land.Result{}, &land.StillRunningError{SHA: "abc", RunID: 7}
	}
	h.w.CancelGate, h.w.GateHold = h.cancel.Cancel, hold
	h.w.Pass(context.Background())
	h.now = h.now.Add(hold - time.Second)
	h.w.Pass(context.Background())
	if len(h.cancel.runs) != 0 {
		t.Fatalf("canceled runs %v under the hold bound; want none", h.cancel.runs)
	}
	h.now = h.now.Add(time.Second)
	h.w.Pass(context.Background())
	h.w.Pass(context.Background())
	if !slices.Equal(h.cancel.runs, []int64{7}) {
		t.Fatalf("canceled runs %v at the hold bound; want [7] once", h.cancel.runs)
	}
	if n := len(h.lander.calls); n != 1 {
		t.Fatalf("parked bead landed %d times; want 1", n)
	}
}

// TestWorkerCancelHoldSurvivesARetryOfTheSameRun: a retry that lands the same
// still-running run keeps the age the run was first held at, so the pass that
// retries it is past the bound and cancels it (gt-0q3o7x).
func TestWorkerCancelHoldSurvivesARetryOfTheSameRun(t *testing.T) {
	t.Parallel()
	const hold = 20 * time.Minute
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.lander.fn = func(int, land.Work) (land.Result, error) {
		return land.Result{}, &land.StillRunningError{SHA: "abc", RunID: 7}
	}
	h.w.CancelGate, h.w.GateHold = h.cancel.Cancel, hold
	h.w.Pass(context.Background())
	// The park ends, so this pass retries run 7; a reset age would not reach the bound.
	h.now = h.now.Add(infraParkWait)
	h.w.Pass(context.Background())
	if len(h.lander.calls) != 2 || !slices.Equal(h.cancel.runs, []int64{7}) {
		t.Fatalf("retry of run 7: Land called %d times, canceled %v; want 2 calls and [7]", len(h.lander.calls), h.cancel.runs)
	}
}

// TestWorkerCancelFailureKeepsThePark: a gate cancel that fails leaves the bead
// parked as the landing left it, logs one line and posts one comment holding
// the run id and the error. A later run on the bead that fails to cancel is
// announced too, and neither run is tried again on a later pass (gt-0q3o7x).
func TestWorkerCancelFailureKeepsThePark(t *testing.T) {
	t.Parallel()
	const hold = 20 * time.Minute
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	runs := []int64{7, 8}
	h.lander.fn = func(n int, _ land.Work) (land.Result, error) {
		return land.Result{}, &land.StillRunningError{SHA: "abc", RunID: runs[n-1]}
	}
	h.cancel.err = errors.New("forgejo: 500")
	var logs []string
	h.w.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	h.w.CancelGate, h.w.GateHold = h.cancel.Cancel, hold
	h.w.Pass(context.Background())
	h.now = h.now.Add(hold)
	h.w.Pass(context.Background())
	h.now = h.now.Add(time.Minute)
	h.w.Pass(context.Background())
	// The park ends and the retry holds run 8, whose age starts there.
	h.now = h.now.Add(infraParkWait)
	h.w.Pass(context.Background())
	if !slices.Equal(h.cancel.runs, []int64{7}) {
		t.Fatalf("canceled runs %v before run 8 was past the bound; want [7] once", h.cancel.runs)
	}
	h.now = h.now.Add(hold)
	h.w.Pass(context.Background())
	if !slices.Equal(h.cancel.runs, []int64{7, 8}) {
		t.Fatalf("canceled runs %v; want [7 8], each once", h.cancel.runs)
	}
	if !h.w.parked("gt-abc") || len(h.lander.calls) != 2 {
		t.Fatalf("a failed cancel changed the landing: parked %t, Land called %d times; want parked, 2 calls", h.w.parked("gt-abc"), len(h.lander.calls))
	}
	var cancelLogs int
	for _, l := range logs {
		if strings.Contains(l, "cancel of gate run") {
			cancelLogs++
		}
	}
	if cancelLogs != 2 {
		t.Fatalf("failed cancels wrote %d log lines; want one per run, of %q", cancelLogs, logs)
	}
	comments := h.comments(t, "gt-abc")
	for _, run := range runs {
		var notes []string
		for _, c := range comments {
			if strings.Contains(c, fmt.Sprintf("/actions/runs/%d/cancel", run)) {
				notes = append(notes, c)
			}
		}
		if len(notes) != 1 || !strings.Contains(notes[0], "forgejo: 500") {
			t.Fatalf("cancel comments for run %d %q; want one holding the error", run, notes)
		}
	}
}

// TestWorkerDropsAStillRunningGateForAnotherHead: a gate left running hands its
// SHA only to a landing of the head it tested. A bead submitted again with
// another head lands that head with no pending gate, so the old head's red
// cannot reject it before the new head is pushed or tested (gt-jvfbem).
func TestWorkerDropsAStillRunningGateForAnotherHead(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.lander.fn = func(n int, _ land.Work) (land.Result, error) {
		if n == 1 {
			return land.Result{}, &land.StillRunningError{SHA: "abc", RunID: 7}
		}
		return land.Result{}, nil
	}
	h.w.Pass(context.Background())
	if len(h.lander.calls) != 1 {
		t.Fatalf("first pass called Land %d times; want 1", len(h.lander.calls))
	}
	// The bead is submitted again with another head: the branch moves to it and
	// the ready note names it.
	const next = "3333333333333333333333333333333333333333"
	h.remote.tips[branch] = next
	h.bd.Seed(beads.Issue{ID: "gt-abc", Title: "work", Status: "hooked", Type: "task", Assignee: "gastown/polecats/opal",
		Labels: []string{land.LabelReadyToLand}, Notes: land.FormatReadyNote(land.Work{Branch: branch, Head: next, Target: "main", Worker: "opal"}), UpdatedAt: seededRowAt})
	h.now = h.now.Add(infraParkWait)
	h.w.Pass(context.Background())
	if len(h.lander.calls) != 2 {
		t.Fatalf("second pass called Land %d times; want 2", len(h.lander.calls))
	}
	if got := h.lander.calls[1]; got.Head != next || got.PendingGate != "" {
		t.Fatalf("second landing of head %s carried PendingGate %q; want head %s and no pending gate", got.Head, got.PendingGate, next)
	}
}

// TestWorkerCancelsTheGateOfADroppedHead: a landing of another head cancels the
// held gate run once with its run id and lands with no pending gate; a landing
// of the same head cancels nothing and carries the gate (gt-xrsw1e).
func TestWorkerCancelsTheGateOfADroppedHead(t *testing.T) {
	t.Parallel()
	const next = "3333333333333333333333333333333333333333"
	for _, tc := range []struct {
		name, head, gate string
		cancel           []int64
	}{
		{"another head cancels", next, "", []int64{7}},
		{"same head carries", tipHead, "abc", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.seedReady(t, "gt-abc")
			errs := []error{&land.StillRunningError{SHA: "abc", RunID: 7}, nil}
			h.lander.fn = func(n int, _ land.Work) (land.Result, error) { return land.Result{}, errs[n-1] }
			h.w.CancelGate, h.w.GateHold = h.cancel.Cancel, 20*time.Minute
			h.w.Pass(context.Background())
			if tc.head != tipHead {
				h.remote.tips[branch] = tc.head
				h.bd.Seed(beads.Issue{ID: "gt-abc", Title: "work", Status: "hooked", Type: "task", Assignee: "gastown/polecats/opal", Labels: []string{land.LabelReadyToLand}, Notes: land.FormatReadyNote(land.Work{Branch: branch, Head: tc.head, Target: "main", Worker: "opal"}), UpdatedAt: seededRowAt})
			}
			h.now = h.now.Add(infraParkWait)
			h.w.Pass(context.Background())
			if !slices.Equal(h.cancel.runs, tc.cancel) || len(h.lander.calls) != 2 {
				t.Fatalf("canceled %v, Land called %d times; want %v and 2", h.cancel.runs, len(h.lander.calls), tc.cancel)
			}
			if got := h.lander.calls[1]; got.Head != tc.head || got.PendingGate != tc.gate {
				t.Fatalf("second landing of head %s carried PendingGate %q; want head %s and %q", got.Head, got.PendingGate, tc.head, tc.gate)
			}
		})
	}
}

// TestPassRepeatedCISilencesEscalateEachAttempt: DefaultCISilenceEscalateAfter
// candidate-gate silences in a row raise one escalation naming the bead, and
// further silences stay quiet (gt-fn9e6.5).
func TestPassRepeatedCISilencesEscalateEachAttempt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t)
		h.seedReady(t, "gt-abc")
		var mu sync.Mutex
		var got []string
		h.w.Escalate = func(beadID, _, message string) {
			mu.Lock()
			defer mu.Unlock()
			got = append(got, beadID+": "+message)
		}
		h.lander.fn = func(int, land.Work) (land.Result, error) { return land.Result{}, ciSilenceErr() }
		attempts := DefaultCISilenceEscalateAfter + 3
		for i := 0; i < attempts; i++ {
			h.w.Pass(context.Background())
			synctest.Wait()
			mu.Lock()
			n := len(got)
			mu.Unlock()
			// Every silence after a park ran out is a new run and as loud as the
			// first: one escalation per attempt.
			if want := i + 1; n != want {
				t.Fatalf("after %d silences: %d escalations, want %d", i+1, n, want)
			}
			h.now = h.now.Add(infraParkWait)
		}
		if len(h.lander.calls) != attempts {
			t.Fatalf("landed %d times; want %d", len(h.lander.calls), attempts)
		}
		if !strings.HasPrefix(got[0], "gt-abc: ") || !strings.Contains(got[0], "candidate gate") {
			t.Fatalf("escalation %q; want the bead and the candidate gate", got[0])
		}
	})
}

// TestPassCISilenceRunIsBrokenByAnotherOutcome: the count is of consecutive
// silences, so a pass that fails another way restarts it.
func TestPassCISilenceRunIsBrokenByAnotherOutcome(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t)
		h.seedReady(t, "gt-abc")
		var escalations atomic.Int32
		h.w.Escalate = func(string, string, string) { escalations.Add(1) }
		h.w.CISilenceEscalateAfter = 2
		h.lander.fn = func(n int, _ land.Work) (land.Result, error) {
			if n == 2 {
				return land.Result{}, &land.InfraError{Stage: "ci", Err: errors.New("connection refused")}
			}
			return land.Result{}, ciSilenceErr()
		}
		// silence, other failure, silence: never two in a row.
		for i := 0; i < 3; i++ {
			h.w.Pass(context.Background())
			h.now = h.now.Add(infraParkWait)
		}
		synctest.Wait()
		if n := escalations.Load(); n != 0 {
			t.Fatalf("escalated %d times without %d silences in a row", n, h.w.CISilenceEscalateAfter)
		}
	})
}

// TestPassAsksForTheAgentOnlyWhenItLands: a record repair carries the agent
// its record holds, and a bead whose branch is gone lands nothing, so
// neither asks the seat record for its agent (gt-4atwn).
func TestPassAsksForTheAgentOnlyWhenItLands(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		setup func(h *harness)
	}{
		{"repair of a landing on the target", func(h *harness) {
			h.files.recs = []land.LandingRecord{{BeadID: "gt-abc", Rig: "gastown", Branch: branch, Head: "a932cb5a", Target: "main", LandedCommit: "6db29a35"}}
			h.remote.contains["6db29a35"] = true
			h.w.startupDone = true
		}},
		{"branch missing from origin", func(h *harness) {
			h.remote.tips = map[string]string{}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.seedReady(t, "gt-abc")
			tc.setup(h)
			h.w.SeatAgentRecord = func(polecat string) (string, error) {
				t.Errorf("asked for the agent of %q though nothing lands", polecat)
				return "", nil
			}
			h.w.Pass(context.Background())
		})
	}
}

// TestPassCrewLandingAsksNoSeatForAnAgent:a crew landing has no seat, so the
// worker records no agent and never asks a seat record for one — the crew's
// own bead is not a polecat seat (gt-mukgk.6).
func TestPassCrewLandingAsksNoSeatForAnAgent(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	w := land.Work{Branch: branch, Head: noteHead, Target: "main"}
	h.bd.Seed(beads.Issue{ID: "gt-crew", Title: "work", Status: "hooked", Type: "task", Assignee: crewSeat,
		Labels: []string{land.LabelReadyToLand}, Notes: land.FormatReadyNote(w)})
	// A crew session's gt done records the submission as a comment under the
	// identity the session runs as; the note it writes names no worker.
	if err := h.bd.AddCommentAs("gt-crew", crewSeat, "Submitted for landing: "+branch+" @ "+noteHead+" onto main"); err != nil {
		t.Fatal(err)
	}
	h.w.SeatAgentRecord = func(polecat string) (string, error) {
		t.Errorf("asked for the agent of a crew landing's worker %q", polecat)
		return "", nil
	}
	if rep := h.w.Pass(context.Background()); rep.Landed != 1 {
		t.Fatalf("report %v; want one landing", rep)
	}
	if got := h.lander.calls[0].Agent; got != "" {
		t.Errorf("crew landing recorded agent %q, want none", got)
	}
}

// failingUpdateStore is the fake whose Update never reaches the bead: reads
// answer as usual, and the pass's label write fails (gt-46bh2y).
type failingUpdateStore struct {
	*beadsfake.Fake
	err error
}

func (s failingUpdateStore) Update(string, beads.UpdateOptions) error { return s.err }

// TestPassLandingRetryLabelUnparksOneBead: an operator's gt:landing-retry
// label unparks one bead without a daemon restart. The pass removes the label
// and lands that bead again, and the ready bead beside it is not retried
// (gt-46bh2y).
func TestPassLandingRetryLabelUnparksOneBead(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-parked")
	h.seedReady(t, "gt-other")
	attempts := map[string]int{}
	h.lander.fn = func(_ int, w land.Work) (land.Result, error) {
		attempts[w.BeadID]++
		if w.BeadID == "gt-parked" && attempts[w.BeadID] == 1 {
			return land.Result{}, &land.InfraError{Stage: "merge", Err: errors.New("gtwrap: the call sets no BEADS_DIR")}
		}
		return land.Result{LandedCommit: "cccccccccc", PatchID: "pppppppppp"}, nil
	}
	h.w.Pass(context.Background())
	if n := h.landedTimes("gt-parked"); n != 1 {
		t.Fatalf("first pass: gt-parked attempted %d times; want the one failing attempt", n)
	}
	if n := h.landedTimes("gt-other"); n != 1 {
		t.Fatalf("first pass: gt-other landed %d times; want once", n)
	}
	// Without the label the park holds.
	h.now = h.now.Add(time.Hour)
	h.w.Pass(context.Background())
	if n := h.landedTimes("gt-parked"); n != 1 {
		t.Fatalf("before the label: gt-parked attempted %d times; want the park to hold", n)
	}
	if n := h.landedTimes("gt-other"); n != 2 {
		t.Fatalf("before the label: gt-other attempted %d times; want once per pass", n)
	}

	if err := h.bd.Update("gt-parked", beads.UpdateOptions{AddLabels: []string{LabelLandingRetry}}); err != nil {
		t.Fatal(err)
	}
	h.now = h.now.Add(time.Hour)
	h.w.Pass(context.Background())
	if n := h.landedTimes("gt-parked"); n != 2 {
		t.Fatalf("after the label: gt-parked attempted %d times; want one more attempt", n)
	}
	bead, err := h.bd.Show("gt-parked")
	if err != nil {
		t.Fatal(err)
	}
	if beads.HasLabel(bead, LabelLandingRetry) {
		t.Fatalf("gt-parked still carries %s; want it removed", LabelLandingRetry)
	}
	if n := h.landedTimes("gt-other"); n != 3 {
		t.Fatalf("gt-other attempted %d times; the retry pass landed it more than once", n)
	}
}

// TestPassLandingRetryLabelFailureAnnouncesAgain: a failure after the label is
// a new run, so it posts a new announcement and raises a new escalation on the
// same failure count as the first (gt-46bh2y).
func TestPassLandingRetryLabelFailureAnnouncesAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t)
		h.seedReady(t, "gt-abc")
		rec := &escalateRecorder{}
		h.w.FailingEscalate = rec.failingRaise
		h.lander.fn = func(int, land.Work) (land.Result, error) {
			return land.Result{}, &land.InfraError{Stage: "merge", Err: errors.New("gtwrap: the call sets no BEADS_DIR")}
		}
		h.w.Pass(context.Background())
		synctest.Wait()
		if got := rec.specs(); len(got) != 1 {
			t.Fatalf("after the first failure: escalations %v; want one", got)
		}
		if cs := h.comments(t, "gt-abc"); len(cs) != 1 {
			t.Fatalf("after the first failure: comments %q; want one notice", cs)
		}

		if err := h.bd.Update("gt-abc", beads.UpdateOptions{AddLabels: []string{LabelLandingRetry}}); err != nil {
			t.Fatal(err)
		}
		h.now = h.now.Add(time.Hour)
		h.w.Pass(context.Background())
		synctest.Wait()
		if got := rec.specs(); len(got) != 2 {
			t.Fatalf("after the label: escalations %v; want the new run to raise a second one", got)
		}
		if cs := h.comments(t, "gt-abc"); len(cs) != 2 || !strings.Contains(cs[1], "parked") {
			t.Fatalf("after the label: comments %q; want a second notice saying the bead is parked", cs)
		}
	})
}

// TestPassLandingRetryLabelWriteFailureKeepsThePark: when the label cannot be
// removed the pass attempts no landing and the park stands, so the label is
// tried again on the next pass rather than the bead retrying against a state
// the operator never cleared (gt-46bh2y).
func TestPassLandingRetryLabelWriteFailureKeepsThePark(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.lander.fn = func(int, land.Work) (land.Result, error) {
		return land.Result{}, &land.InfraError{Stage: "merge", Err: errors.New("gtwrap: the call sets no BEADS_DIR")}
	}
	h.w.Pass(context.Background())
	if n := h.landedTimes("gt-abc"); n != 1 {
		t.Fatalf("first pass: gt-abc attempted %d times; want the one failing attempt", n)
	}
	if err := h.bd.Update("gt-abc", beads.UpdateOptions{AddLabels: []string{LabelLandingRetry}}); err != nil {
		t.Fatal(err)
	}
	store := h.w.Beads
	h.w.Beads = failingUpdateStore{Fake: h.bd, err: errors.New("bd: write refused")}
	h.now = h.now.Add(time.Hour)
	if rep := h.w.Pass(context.Background()); rep.Landed != 0 {
		t.Fatalf("report %v; a failed label write landed something", rep)
	}
	if n := h.landedTimes("gt-abc"); n != 1 {
		t.Fatalf("after the failed label write: gt-abc attempted %d times; want the park to stand", n)
	}
	bead, err := h.bd.Show("gt-abc")
	if err != nil {
		t.Fatal(err)
	}
	if !beads.HasLabel(bead, LabelLandingRetry) {
		t.Fatalf("gt-abc lost %s though the write failed; want it kept for the next pass", LabelLandingRetry)
	}

	// The next pass with the store healthy removes the label and lands again.
	h.w.Beads = store
	h.now = h.now.Add(time.Hour)
	h.w.Pass(context.Background())
	if n := h.landedTimes("gt-abc"); n != 2 {
		t.Fatalf("the pass after the write recovered attempted gt-abc %d times; want the retry", n)
	}
}

// TestPassRetryLabelLandsANeverParkedBead: a bead the operator labelled before
// any failure has no run to end, so the label comes off and the bead lands in
// the same pass (gt-5nhzhw).
func TestPassRetryLabelLandsANeverParkedBead(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	if err := h.bd.Update("gt-abc", beads.UpdateOptions{AddLabels: []string{LabelLandingRetry}}); err != nil {
		t.Fatal(err)
	}
	if rep := h.w.Pass(context.Background()); rep.Landed != 1 {
		t.Fatalf("report %v; want the never-parked labelled bead to land in the pass that removes the label", rep)
	}
	bead, err := h.bd.Show("gt-abc")
	if err != nil {
		t.Fatal(err)
	}
	if beads.HasLabel(bead, LabelLandingRetry) {
		t.Fatalf("gt-abc still carries %s; want it removed", LabelLandingRetry)
	}
}

// TestPassRetryLabelRemovalFailureEscalatesAndClears: a retry label that
// cannot be removed is a failed pass, not a skip, and raises the retry-label
// escalation; the next removal that succeeds clears it (gt-h0ecma).
func TestPassRetryLabelRemovalFailureEscalatesAndClears(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	if err := h.bd.Update("gt-abc", beads.UpdateOptions{AddLabels: []string{LabelLandingRetry}}); err != nil {
		t.Fatal(err)
	}
	ctx := waitCtx(t)
	raised := make(chan string, 2)
	cleared := make(chan string, 2)
	h.w.Escalate = func(beadID, lane, _ string) { raised <- beadID + "#" + lane }
	h.w.RetryLabelClear = func(beadID string) { cleared <- beadID }

	store := h.w.Beads
	h.w.Beads = failingUpdateStore{Fake: h.bd, err: errors.New("bd: write refused")}
	if rep := h.w.Pass(context.Background()); rep.Failed != 1 {
		t.Fatalf("report %v; want the failed label removal counted as one failure", rep)
	}
	if got := recvBounded(t, ctx, raised, "the retry-label escalation"); got != "gt-abc#"+RetryLabelLane {
		t.Fatalf("escalation %q; want gt-abc under the %s lane", got, RetryLabelLane)
	}
	if n := h.landedTimes("gt-abc"); n != 0 {
		t.Fatalf("gt-abc attempted %d times; a failed label removal must not land it", n)
	}

	// The next pass removes the label, and that clears the alarm the failure
	// raised.
	h.w.Beads = store
	if rep := h.w.Pass(context.Background()); rep.Landed != 1 {
		t.Fatalf("report %v; want the recovered removal to land the bead", rep)
	}
	if got := recvBounded(t, ctx, cleared, "the clear after a successful removal"); got != "gt-abc" {
		t.Fatalf("cleared %q; want gt-abc", got)
	}
}
