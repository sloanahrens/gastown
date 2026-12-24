package daemon

import (
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/outbox"
)

// followupDiffGit answers the follow-up budget's numstat read and counts the reads; origin's other reads are seatOriginGit's.
type followupDiffGit struct {
	*seatOriginGit
	numstat    string
	numstatErr error
	reads      int
}

func (g *followupDiffGit) DiffNumstat(base, head string) (string, error) {
	g.reads++
	return g.numstat, g.numstatErr
}

// TestFollowupBudgetSeatSubmission (gt-teuqaf): the daemon refuses a follow-up bead's seat submission over the diff budget or whose diff read fails, reads no diff for a bead without the label, and passes a submission within the budget.
func TestFollowupBudgetSeatSubmission(t *testing.T) {
	t.Parallel()
	const branch = "polecat/keeper/gt-teuqaf+x1"
	history, _, clean := seatOriginFixture(t)
	held := []git.RemoteRef{{Name: "refs/heads/" + branch, Hash: clean}}
	result := outbox.Result{Status: outbox.StatusDone, Submission: &outbox.Submission{Branch: branch, Head: clean, Target: "main"}}
	followup := &beads.Issue{ID: "gt-teuqaf", Status: "open", Labels: []string{land.FollowUpLabel}}
	cases := []struct {
		name, numstat, wantRefusal string
		issue                      *beads.Issue
		numstatErr                 error
		wantReads                  int
	}{
		{"over the added-line budget", "81\t0\ta.go\n", "over the diff budget of a follow-up bead", followup, nil, 1},
		{"within the budget", "80\t0\ta.go\n", "", followup, nil, 1},
		{"unlabelled bead reads no diff", "81\t0\ta.go\n", "", &beads.Issue{ID: "gt-open", Status: "open"}, nil, 0},
		{"failed diff read", "", "git diff --numstat: bad revision", followup, errors.New("bad revision"), 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := &Daemon{config: &Config{TownRoot: t.TempDir()}}
			w := &followupDiffGit{seatOriginGit: &seatOriginGit{&pushStubGit{daemonGit: history, originRefs: held}}, numstat: tc.numstat, numstatErr: tc.numstatErr}
			d.openGitFn = func(string) daemonGit { return w }
			got := (&patrolScanHost{d: d}).seatSubmissionOrigin("gastown", tc.issue, result)
			if tc.wantRefusal == "" && got.Refusal != "" || tc.wantRefusal != "" && !strings.Contains(got.Refusal, tc.wantRefusal) {
				t.Errorf("Refusal = %q, want it to contain %q", got.Refusal, tc.wantRefusal)
			}
			if w.reads != tc.wantReads {
				t.Errorf("diff reads = %d, want %d", w.reads, tc.wantReads)
			}
		})
	}
}

// seatOriginGit scripts origin through pushStubGit and delegates the revert detector's history reads to the fake worktree.
type seatOriginGit struct{ *pushStubGit }

func (g *seatOriginGit) MergeBase(a, b string) (string, error) {
	return g.pushStubGit.daemonGit.MergeBase(a, b)
}
func (g *seatOriginGit) TreeFileBlobs(r string) (map[string]string, error) {
	return g.pushStubGit.daemonGit.TreeFileBlobs(r)
}
func (g *seatOriginGit) CommitFileChanges(r string, limit int) ([]git.CommitFileChange, error) {
	return g.pushStubGit.daemonGit.CommitFileChanges(r, limit)
}

// seatOriginFixture commits a tip that reverts origin/main's merged work; it returns the worktree, that tip, and the merge commit before it.
func seatOriginFixture(t *testing.T) (daemonGit, string, string) {
	t.Helper()
	polecat, g := newCheckpointRevertScenario(t, &Daemon{})
	clean := headOf(t, g)
	writeWorkFiles(t, polecat, map[string]string{"keep.txt": "keep\n"})
	mustNoErr(t, g.Add("keep.txt"))
	mustNoErr(t, g.Commit("revert the merged keep.txt"))
	return g.(daemonGit), headOf(t, g), clean
}

// TestSeatSubmissionOrigin (gt-kgj101): only a tip that shows the submission is rechecked for reverts; any other tip is answered as submissionOrigin found it.
func TestSeatSubmissionOrigin(t *testing.T) {
	t.Parallel()
	const branch, other = "polecat/slit/gt-kgj101+x1", "fedcba9876543210fedcba9876543210fedcba98"
	history, revertHead, cleanHead := seatOriginFixture(t)
	fetchFail := errors.New("could not resolve host: origin")
	waiving := &beads.Issue{Description: "Delete keep.txt.", Labels: []string{"deletes-by-spec"}}
	held := func(head string) []git.RemoteRef { return []git.RemoteRef{{Name: "refs/heads/" + branch, Hash: head}} }
	cases := []struct {
		name, head  string
		refs        []git.RemoteRef
		fetchErr    error
		issue       *beads.Issue
		wantRefusal string
		wantErr     error
		fetches     int
	}{
		{"unwaived revert", revertHead, held(revertHead), nil, nil, "keep.txt", nil, 2},
		{"waived revert", revertHead, held(revertHead), nil, waiving, "", nil, 2},
		{"clean history", cleanHead, held(cleanHead), nil, nil, "", nil, 2},
		{"failed fetch", revertHead, held(revertHead), fetchFail, nil, "", fetchFail, 1},
		{"another commit", revertHead, held(other), nil, nil, "", nil, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := &Daemon{config: &Config{TownRoot: t.TempDir()}}
			w := &seatOriginGit{&pushStubGit{daemonGit: history, originRefs: tc.refs, fetchErr: tc.fetchErr}}
			d.openGitFn = func(string) daemonGit { return w }
			got := (&patrolScanHost{d: d}).seatSubmissionOrigin("gastown", tc.issue, outbox.Result{Status: outbox.StatusDone, Submission: &outbox.Submission{Branch: branch, Head: tc.head, Target: "main"}})
			if want := tc.refs[0].Hash; got.Head != want || !got.Held || !errors.Is(got.Err, tc.wantErr) {
				t.Errorf("tip = %+v, want head %s held with err %v", got, want, tc.wantErr)
			}
			if (tc.wantRefusal == "" && got.Refusal != "") || (tc.wantRefusal != "" && !strings.Contains(got.Refusal, tc.wantRefusal)) {
				t.Errorf("Refusal = %q, want %q", got.Refusal, tc.wantRefusal)
			}
			if len(w.fetches) != tc.fetches {
				t.Errorf("fetches = %v, want %d", w.fetches, tc.fetches)
			}
		})
	}
}

// TestSeatSubmissionOriginClosedBead (gt-brruj8): a closed bead refuses its seat's submission without the fetch, while an open bead, a failed origin read and a deferred result keep the answer submissionOrigin found.
func TestSeatSubmissionOriginClosedBead(t *testing.T) {
	t.Parallel()
	const branch = "polecat/slit/gt-brruj8+x1"
	history, _, head := seatOriginFixture(t)
	originErr := errors.New("could not resolve host: origin")
	held := []git.RemoteRef{{Name: "refs/heads/" + branch, Hash: head}}
	sub := &outbox.Submission{Branch: branch, Head: head, Target: "main"}
	done := outbox.Result{Status: outbox.StatusDone, Submission: sub}
	closed := &beads.Issue{ID: "gt-closed", Status: "closed"}
	cases := []struct {
		name, wantRefusal string
		issue             *beads.Issue
		result            outbox.Result
		originErr         error
		wantHead          string
		wantHeld          bool
		wantErr           error
		fetches           int
	}{
		{"closed bead with submission", "bead gt-closed is closed, so its submission is not accepted", closed, done, nil, head, true, nil, 0},
		{"open bead with submission", "", &beads.Issue{ID: "gt-open", Status: "open"}, done, nil, head, true, nil, 2},
		{"closed bead with origin read error", "", closed, done, originErr, "", false, originErr, 0},
		{"closed bead with no submission", "", closed, outbox.Result{Status: outbox.StatusDeferred}, nil, "", false, nil, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := &Daemon{config: &Config{TownRoot: t.TempDir()}}
			w := &seatOriginGit{&pushStubGit{daemonGit: history, originRefs: held, originErr: tc.originErr}}
			d.openGitFn = func(string) daemonGit { return w }
			got := (&patrolScanHost{d: d}).seatSubmissionOrigin("gastown", tc.issue, tc.result)
			if got.Head != tc.wantHead || got.Held != tc.wantHeld || !errors.Is(got.Err, tc.wantErr) {
				t.Errorf("tip = %+v, want head %q held %v with err %v", got, tc.wantHead, tc.wantHeld, tc.wantErr)
			}
			if got.Refusal != tc.wantRefusal {
				t.Errorf("Refusal = %q, want %q", got.Refusal, tc.wantRefusal)
			}
			if len(w.fetches) != tc.fetches {
				t.Errorf("fetches = %v, want %d", w.fetches, tc.fetches)
			}
		})
	}
}

// TestSeatSubmissionOriginUncheckedBoxes (gt-cg4ly6): a submission whose bead still has an unchecked box after the seat's ticks is refused before the fetch, naming the count and the boxes; a closed bead keeps its own message, a fully ticked submission and a result with no submission are not refused.
func TestSeatSubmissionOriginUncheckedBoxes(t *testing.T) {
	t.Parallel()
	const branch, oneBox = "polecat/furiosa/gt-cg4ly6+x1", "- [ ] Run the gate"
	history, _, head := seatOriginFixture(t)
	held := []git.RemoteRef{{Name: "refs/heads/" + branch, Hash: head}}
	sub := &outbox.Submission{Branch: branch, Head: head, Target: "main"}
	done := outbox.Result{Status: outbox.StatusDone, Submission: sub}
	ticked := outbox.Result{Status: outbox.StatusDone, Submission: sub, Ticked: []int{0}}
	cases := []struct {
		name, wantRefusal string
		issue             *beads.Issue
		result            outbox.Result
		wantHead          string
		wantHeld          bool
		fetches           int
	}{
		{"unticked box", "bead gt-box has 1 unchecked acceptance criteria after the seat's ticks, so its submission is not accepted: " + oneBox, &beads.Issue{ID: "gt-box", Status: "open", AcceptanceCriteria: oneBox}, done, head, true, 0},
		{"ticked box", "", &beads.Issue{ID: "gt-box", Status: "open", AcceptanceCriteria: oneBox}, ticked, head, true, 2},
		{"unticked section box", "bead gt-section has 1 unchecked acceptance criteria after the seat's ticks, so its submission is not accepted: " + oneBox, &beads.Issue{ID: "gt-section", Status: "open", Description: "## Acceptance\n" + oneBox + "\n"}, done, head, true, 0},
		{"closed bead with unticked box", "bead gt-closed is closed, so its submission is not accepted", &beads.Issue{ID: "gt-closed", Status: "closed", AcceptanceCriteria: oneBox}, done, head, true, 0},
		{"unticked box with no submission", "", &beads.Issue{ID: "gt-box", Status: "open", AcceptanceCriteria: oneBox}, outbox.Result{Status: outbox.StatusDeferred}, "", false, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := &Daemon{config: &Config{TownRoot: t.TempDir()}}
			w := &seatOriginGit{&pushStubGit{daemonGit: history, originRefs: held}}
			d.openGitFn = func(string) daemonGit { return w }
			got := (&patrolScanHost{d: d}).seatSubmissionOrigin("gastown", tc.issue, tc.result)
			if got.Head != tc.wantHead || got.Held != tc.wantHeld || got.Err != nil {
				t.Errorf("tip = %+v, want head %q held %v with no err", got, tc.wantHead, tc.wantHeld)
			}
			if got.Refusal != tc.wantRefusal {
				t.Errorf("Refusal = %q, want %q", got.Refusal, tc.wantRefusal)
			}
			if len(w.fetches) != tc.fetches {
				t.Errorf("fetches = %v, want %d", w.fetches, tc.fetches)
			}
		})
	}
}

// TestUncheckedMark (gt-5cc67i): only the unchecked-boxes refusal is marked.
func TestUncheckedMark(t *testing.T) {
	t.Parallel()
	const branch, oneBox = "polecat/furiosa/gt-5cc67i+x1", "- [ ] Run the gate"
	history, _, head := seatOriginFixture(t)
	held := []git.RemoteRef{{Name: "refs/heads/" + branch, Hash: head}}
	sub := &outbox.Submission{Branch: branch, Head: head, Target: "main"}
	cases := []struct {
		name   string
		issue  *beads.Issue
		result outbox.Result
		want   bool
	}{
		{"unticked box", &beads.Issue{ID: "gt-box", Status: "open", AcceptanceCriteria: oneBox}, outbox.Result{Status: outbox.StatusDone, Submission: sub}, true},
		{"closed bead", &beads.Issue{ID: "gt-closed", Status: "closed", AcceptanceCriteria: oneBox}, outbox.Result{Status: outbox.StatusDone, Submission: sub}, false},
		{"ticked box", &beads.Issue{ID: "gt-box", Status: "open", AcceptanceCriteria: oneBox}, outbox.Result{Status: outbox.StatusDone, Submission: sub, Ticked: []int{0}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := &Daemon{config: &Config{TownRoot: t.TempDir()}}
			w := &seatOriginGit{&pushStubGit{daemonGit: history, originRefs: held}}
			d.openGitFn = func(string) daemonGit { return w }
			got := (&patrolScanHost{d: d}).seatSubmissionOrigin("gastown", tc.issue, tc.result)
			if got.Unchecked != tc.want {
				t.Errorf("Unchecked = %v, want %v (Refusal %q)", got.Unchecked, tc.want, got.Refusal)
			}
		})
	}
}

// TestSeatSubmissionOriginUnchangedHead (gt-2308ik): a rework bead whose rejection names the submitted head is refused before the fetch, while a moved head and a rejection the diff did not cause pass to the fetch as before.
func TestSeatSubmissionOriginUnchangedHead(t *testing.T) {
	t.Parallel()
	const branch = "polecat/slit/gt-2308ik+x1"
	history, _, head := seatOriginFixture(t)
	held := []git.RemoteRef{{Name: "refs/heads/" + branch, Hash: head}}
	sub := &outbox.Submission{Branch: branch, Head: head, Target: "main"}
	doneResult := outbox.Result{Status: outbox.StatusDone, Submission: sub}
	rework := func(kind, rejected string) *beads.Issue {
		note := land.FormatRejectionNote(land.RejectionNote{Attempt: 1, Kind: kind, Reason: "the gate refused it", Branch: branch, Target: "main", MR: "gt-2308ik", Head: rejected})
		return &beads.Issue{ID: "gt-2308ik", Status: "open", Labels: []string{land.LabelRework}, Notes: note}
	}
	cases := []struct {
		name, wantRefusal string
		issue             *beads.Issue
		fetches           int
	}{
		{"rejection names the submitted head", "head unchanged since the rejection", rework("gate", head), 0},
		{"head moved past the rejection", "", rework("gate", "2222222222222222222222222222222222222222"), 2},
		{"rejection the diff did not cause", "", rework("conflict", head), 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := &Daemon{config: &Config{TownRoot: t.TempDir()}}
			w := &seatOriginGit{&pushStubGit{daemonGit: history, originRefs: held}}
			d.openGitFn = func(string) daemonGit { return w }
			got := (&patrolScanHost{d: d}).seatSubmissionOrigin("gastown", tc.issue, doneResult)
			if got.Head != head || !got.Held || got.Err != nil {
				t.Errorf("tip = %+v, want head %q held with no err", got, head)
			}
			if (tc.wantRefusal == "" && got.Refusal != "") || (tc.wantRefusal != "" && !strings.Contains(got.Refusal, tc.wantRefusal)) {
				t.Errorf("Refusal = %q, want %q", got.Refusal, tc.wantRefusal)
			}
			if len(w.fetches) != tc.fetches {
				t.Errorf("fetches = %v, want %d", w.fetches, tc.fetches)
			}
		})
	}
}

// TestUnderRigGitLock (gt-h6epz6): a rig with a lock stored runs fn inside it, a rig with none runs fn directly, and fn's error comes back unchanged.
func TestUnderRigGitLock(t *testing.T) {
	t.Parallel()
	fnErr := errors.New("fetch refused")
	cases := []struct {
		name   string
		stored bool
		want   int
	}{{"locked rig", true, 1}, {"unlocked rig", false, 0}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, inside := &Daemon{}, 0
			if tc.stored {
				d.rigGitLocks.Store("gastown", func(fn func() error) error {
					inside++
					defer func() { inside-- }()
					return fn()
				})
			}
			seen := -1
			err := d.underRigGitLock("gastown", func() error { seen = inside; return fnErr })
			if seen != tc.want || err != fnErr {
				t.Errorf("fn saw %d inside the lock and returned %v, want %d and %v", seen, err, tc.want, fnErr)
			}
		})
	}
}
