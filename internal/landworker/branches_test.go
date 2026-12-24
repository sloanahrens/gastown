package landworker

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/land"
)

func TestBranchForBead(t *testing.T) {
	t.Parallel()
	cases := []struct {
		ref  string
		bead string
		want bool
	}{
		{"refs/heads/polecat/opal/gt-abc+x1", "gt-abc", true},
		{"refs/heads/polecat/agate/gt-abc+x0", "gt-abc", true},
		{"refs/heads/polecat/opal/gt-abc.10+x1", "gt-abc", false}, // a child is not the parent
		{"refs/heads/polecat/opal/gt-abc.1+x1", "gt-abc", false},
		{"refs/heads/polecat/opal/gt-abc.10+x1", "gt-abc.1", false},
		{"refs/heads/polecat/opal/gt-abc.1+x1", "gt-abc.1", true},
		{"refs/heads/polecat/opal/gt-abcd+x1", "gt-abc", false},
		{"refs/heads/polecat/opal/gt-abc", "gt-abc", false}, // no mutation suffix
		{"refs/heads/polecat//gt-abc+x1", "gt-abc", false},
		{"refs/heads/polecat/gt-abc+x1", "gt-abc", false},
		{"refs/heads/owner/gt-abc+x1", "gt-abc", false},
		{"refs/heads/main", "gt-abc", false},
	}
	for _, c := range cases {
		if got := branchForBead(c.ref, c.bead); got != c.want {
			t.Errorf("branchForBead(%q, %q) = %v; want %v", c.ref, c.bead, got, c.want)
		}
	}
}

func TestLandingDeletesTheBeadsPolecatBranches(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.remote.remoteRefs = map[string]string{
		"refs/heads/polecat/opal/gt-abc+x1":    tipHead,  // the branch that landed
		"refs/heads/polecat/agate/gt-abc+x0":   noteHead, // an earlier rejected attempt
		"refs/heads/polecat/opal/gt-abc.10+x1": noteHead, // a child bead
		"refs/heads/polecat/opal/gt-abcd+x1":   noteHead, // a longer id sharing the prefix
		"refs/heads/owner/gt-abc+x1":           noteHead, // not a polecat branch
		"refs/heads/main":                      noteHead,
	}

	rep := h.w.Pass(context.Background())
	if rep.Landed != 1 {
		t.Fatalf("report %v; want one landing", rep)
	}
	want := []string{"polecat/agate/gt-abc+x0", "polecat/opal/gt-abc+x1"}
	if strings.Join(h.remote.deleted, ",") != strings.Join(want, ",") {
		t.Fatalf("deleted %v; want %v", h.remote.deleted, want)
	}
	for _, ref := range []string{
		"refs/heads/polecat/opal/gt-abc.10+x1",
		"refs/heads/polecat/opal/gt-abcd+x1",
		"refs/heads/owner/gt-abc+x1",
		"refs/heads/main",
	} {
		if _, ok := h.remote.remoteRefs[ref]; !ok {
			t.Errorf("%s was deleted; want it kept", ref)
		}
	}
}

func TestLandingLeavesABranchThatMovedAfterListing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.remote.remoteRefs = map[string]string{
		"refs/heads/polecat/opal/gt-abc+x1":  tipHead,
		"refs/heads/polecat/agate/gt-abc+x0": noteHead,
	}
	moved := strings.Repeat("9", 40)
	h.remote.beforeDelete = func(branch string) {
		if branch == "polecat/opal/gt-abc+x1" {
			h.remote.remoteRefs["refs/heads/"+branch] = moved
		}
	}

	rep := h.w.Pass(context.Background())
	if rep.Landed != 1 {
		t.Fatalf("report %v; want one landing", rep)
	}
	if h.remote.remoteRefs["refs/heads/polecat/opal/gt-abc+x1"] != moved {
		t.Fatal("the branch that moved after listing was deleted; want it left alone")
	}
	if _, ok := h.remote.remoteRefs["refs/heads/polecat/agate/gt-abc+x0"]; ok {
		t.Fatal("the unmoved earlier attempt survived; want it deleted")
	}
}

func TestLandingSurvivesAFailedBranchListing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.remote.remoteRefs = map[string]string{"refs/heads/polecat/opal/gt-abc+x1": tipHead}
	h.remote.listErr = errors.New("origin unreachable")
	var logs []string
	h.w.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

	rep := h.w.Pass(context.Background())
	if rep.Landed != 1 {
		t.Fatalf("report %v; want the landing to succeed", rep)
	}
	if len(h.remote.deleted) != 0 {
		t.Fatalf("deleted %v; want none", h.remote.deleted)
	}
	if !logged(logs, "origin unreachable") {
		t.Fatalf("logs %q; want one naming the failed listing", logs)
	}
}

func TestLandingSurvivesAFailedBranchDelete(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.remote.remoteRefs = map[string]string{
		"refs/heads/polecat/opal/gt-abc+x1":  tipHead,
		"refs/heads/polecat/agate/gt-abc+x0": noteHead,
	}
	h.remote.deleteErr = map[string]error{"polecat/opal/gt-abc+x1": errors.New("no lease")}
	var logs []string
	h.w.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

	rep := h.w.Pass(context.Background())
	if rep.Landed != 1 {
		t.Fatalf("report %v; want the landing to succeed", rep)
	}
	if _, ok := h.remote.remoteRefs["refs/heads/polecat/opal/gt-abc+x1"]; !ok {
		t.Fatal("the branch whose delete failed was deleted anyway")
	}
	if _, ok := h.remote.remoteRefs["refs/heads/polecat/agate/gt-abc+x0"]; ok {
		t.Fatal("one delete's failure stopped the next; want the rest attempted")
	}
	if !logged(logs, "no lease") {
		t.Fatalf("logs %q; want one naming the failed delete", logs)
	}
}

// seedReadyNamingBranch seeds a ready-to-land bead whose READY TO LAND block
// names branch, the note a seat's gt done leaves for the landing worker.
func (h *harness) seedReadyNamingBranch(t *testing.T, id, branch string) {
	t.Helper()
	w := land.Work{Branch: branch, Head: noteHead, Target: "main", Worker: "coma"}
	h.bd.Seed(beads.Issue{ID: id, Title: "work", Status: "hooked", Type: "task", Assignee: "gastown/polecats/coma",
		Labels: []string{land.LabelReadyToLand}, Notes: land.FormatReadyNote(w), UpdatedAt: seededRowAt})
}

// failingListStore is the fake whose List fails; every other method reaches
// the embedded fake.
type failingListStore struct {
	*beadsfake.Fake
	err error
}

func (s failingListStore) List(beads.ListOptions) ([]*beads.Issue, error) { return nil, s.err }

// TestReapKeepsABranchAnotherReadyBeadNames is the incident of gt-wlrgk8: the
// branch gt-ug7zed was landed from holds a commit past the landed head, and
// the ready-to-land bead that commit belongs to names the branch.
func TestReapBeadBranchesKeepsABranchAnotherReadyBeadNames(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	const held = "polecat/coma/gt-ug7zed+mwmuimru"
	h.seedReadyNamingBranch(t, "gt-wlrgk8", held)
	h.remote.remoteRefs = map[string]string{"refs/heads/" + held: noteHead}
	var logs []string
	h.w.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

	h.w.reapBeadBranches("gt-ug7zed")

	if len(h.remote.deleted) != 0 {
		t.Fatalf("deleted %v; want the branch kept", h.remote.deleted)
	}
	if _, ok := h.remote.remoteRefs["refs/heads/"+held]; !ok {
		t.Fatal("the branch gt-wlrgk8 names was deleted; want it kept")
	}
	if !logged(logs, held) || !logged(logs, "gt-wlrgk8") {
		t.Fatalf("logs %q; want one naming the kept branch and gt-wlrgk8", logs)
	}
}

// TestReapDeletesOnlyTheBranchNoReadyBeadNames: a ready bead protects the one
// branch it names, not the landed bead's other attempts.
func TestReapBeadBranchesDeletesOnlyTheBranchNoReadyBeadNames(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReadyNamingBranch(t, "gt-wlrgk8", "polecat/coma/gt-ug7zed+mwmuimru")
	h.remote.remoteRefs = map[string]string{
		"refs/heads/polecat/opal/gt-ug7zed+x1":       tipHead,
		"refs/heads/polecat/coma/gt-ug7zed+mwmuimru": noteHead,
	}

	h.w.reapBeadBranches("gt-ug7zed")

	want := []string{"polecat/opal/gt-ug7zed+x1"}
	if strings.Join(h.remote.deleted, ",") != strings.Join(want, ",") {
		t.Fatalf("deleted %v; want %v", h.remote.deleted, want)
	}
	if _, ok := h.remote.remoteRefs["refs/heads/polecat/coma/gt-ug7zed+mwmuimru"]; !ok {
		t.Fatal("the branch a ready bead names was deleted; want it kept")
	}
}

// TestReapBeadBranchesSparesAnUnparsedHolder: a ready-to-land bead whose READY
// TO LAND block cannot be parsed still names its branch in its notes, and the
// landed bead's reap must keep that branch on origin (gt-ebg6yx).
func TestReapBeadBranchesSparesAnUnparsedHolder(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	const held = "polecat/coma/gt-ug7zed+mwmuimru"
	// A block with no Head line: ParseReadyNote finds it and refuses it.
	h.bd.Seed(beads.Issue{ID: "gt-wlrgk8", Title: "work", Status: "hooked", Type: "task",
		Assignee: "gastown/polecats/coma", Labels: []string{land.LabelReadyToLand},
		Notes: "READY TO LAND\nBranch: " + held + "\nTarget: main\n", UpdatedAt: seededRowAt})
	h.remote.remoteRefs = map[string]string{
		"refs/heads/polecat/opal/gt-ug7zed+x1": tipHead,
		"refs/heads/" + held:                   noteHead,
	}
	var logs []string
	h.w.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

	h.w.reapBeadBranches("gt-ug7zed")

	if _, ok := h.remote.remoteRefs["refs/heads/"+held]; !ok {
		t.Fatal("the branch the unparsed ready bead's notes name was deleted; want it kept")
	}
	want := []string{"polecat/opal/gt-ug7zed+x1"}
	if strings.Join(h.remote.deleted, ",") != strings.Join(want, ",") {
		t.Fatalf("deleted %v; want %v", h.remote.deleted, want)
	}
	if !logged(logs, "gt-wlrgk8") {
		t.Fatalf("logs %q; want one naming the holding bead", logs)
	}
}

// TestReapDeletesNothingWhenTheReadyListFails: an unread ready list cannot
// show which branch a bead holds, so the reap keeps every branch it found.
func TestReapBeadBranchesDeletesNothingWhenTheReadyListFails(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.remote.remoteRefs = map[string]string{
		"refs/heads/polecat/opal/gt-abc+x1":  tipHead,
		"refs/heads/polecat/agate/gt-abc+x0": noteHead,
	}
	h.w.Beads = failingListStore{Fake: h.bd, err: errors.New("bd list failed")}
	var logs []string
	h.w.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

	h.w.reapBeadBranches("gt-abc")

	if len(h.remote.deleted) != 0 {
		t.Fatalf("deleted %v; want none", h.remote.deleted)
	}
	if len(h.remote.remoteRefs) != 2 {
		t.Fatalf("remote refs %v; want both branches kept", h.remote.remoteRefs)
	}
	if !logged(logs, "bd list failed") {
		t.Fatalf("logs %q; want one naming the failed ready-to-land listing", logs)
	}
}

func logged(lines []string, substr string) bool {
	for _, l := range lines {
		if strings.Contains(l, substr) {
			return true
		}
	}
	return false
}

// countLogs counts the lines containing substr.
func countLogs(lines []string, substr string) int {
	n := 0
	for _, l := range lines {
		if strings.Contains(l, substr) {
			n++
		}
	}
	return n
}

// seedLeftover puts one origin polecat branch for bead on the fake remote,
// with the bead in status and the branch tipped age ago. It turns the sweep on
// (WatchTarget) so the pass that follows sweeps.
func (h *harness) seedLeftover(t *testing.T, branch, bead, status string, merged bool, age time.Duration) {
	t.Helper()
	h.w.WatchTarget = "main"
	h.bd.Seed(beads.Issue{ID: bead, Title: "work", Status: status, Type: "task"})
	if h.remote.remoteRefs == nil {
		h.remote.remoteRefs = map[string]string{}
	}
	if h.remote.landed == nil {
		h.remote.landed = map[string]bool{}
	}
	if h.remote.times == nil {
		h.remote.times = map[string]time.Time{}
	}
	head := headFor(branch)
	h.remote.remoteRefs["refs/heads/"+branch] = head
	if merged {
		h.remote.landed[branch] = true
	}
	h.remote.times[head] = h.now.Add(-age)
}

// headFor is a commit id of its own per branch, so a test can age one
// leftover branch without aging another.
func headFor(branch string) string {
	sum := fnv.New64a()
	_, _ = sum.Write([]byte(branch))
	return fmt.Sprintf("%040x", sum.Sum64())
}

// TestSweepDeletesABranchALandingLeftBehind: the first pass of a run sweeps
// the branch a landing left on origin when the daemon died before the
// post-landing reap could run (gt-xz4ir). No bead is ready: the sweep is all
// this pass does.
func TestSweepDeletesABranchALandingLeftBehind(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedLeftover(t, "polecat/opal/gt-abc+x1", "gt-abc", "closed", true, 2*time.Hour)

	rep := h.w.Pass(context.Background())

	if rep.Landed != 0 || rep.Failed != 0 {
		t.Fatalf("report %v; want an idle pass", rep)
	}
	if len(h.remote.deleted) != 1 || h.remote.deleted[0] != "polecat/opal/gt-abc+x1" {
		t.Fatalf("deleted %v; want the landed bead's leftover branch", h.remote.deleted)
	}
}

// TestSweepDeletesTheRigReposCopyToo: the branch the sweep deletes on origin
// goes from the rig repository with it. The sweep reaped origin alone, so the
// rig's own copy of a branch its landing never reaped stayed there for good
// (gt-4j1pl).
//
// The proof is the sweep's own: BranchLandedOn saw the work on the target by
// content, which is what a squash merge leaves and what the repository's own
// main — and so git's merged test — would refuse (gt-22ewa). No landing
// record is seeded, and the target's containment is no help either, so the
// branch goes on nothing but the proof the caller passed down.
func TestSweepDeletesTheRigReposCopyToo(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedLeftover(t, branch, "gt-abc", "closed", true, 2*time.Hour)
	h.remote.localBranches = map[string]string{branch: headFor(branch)}

	rep := h.w.Pass(context.Background())

	if rep.Failed != 0 {
		t.Fatalf("report %v; want no failure", rep)
	}
	if len(h.remote.deleted) != 1 || h.remote.deleted[0] != branch {
		t.Fatalf("deleted %v; want origin's copy gone", h.remote.deleted)
	}
	if _, ok := h.remote.localBranches[branch]; ok {
		t.Fatal("the rig repository still has the branch the sweep deleted on origin")
	}
}

// TestSweepLocalPolecatBranches: the listing interval's local sweep deletes a
// rig branch the fetched target contains and no worktree checks out, pinned
// at its listed tip, and logs one line with the count deleted when it deletes
// any; branches the listing does not answer are kept; a failed fetch or
// listing deletes nothing and logs; a failed delete logs and the sweep goes
// on to the next branch.
func TestSweepLocalPolecatBranches(t *testing.T) {
	t.Parallel()
	const one, two = "polecat/opal/gt-abc+x1", "polecat/opal/gt-def+x1"
	for _, tc := range []struct {
		name    string
		setup   func(*harness)
		kept    []string
		deleted []string
		wantLog string
	}{
		{"contained branch deleted", func(*harness) {}, nil, []string{one, two}, "deleted 2 local polecat branch(es) contained in main"},
		{"unmerged branch kept", func(h *harness) { delete(h.remote.localMerged, two) }, []string{two}, []string{one}, "deleted 1 local polecat branch(es) contained in main"},
		{"checked out branch kept", func(h *harness) { h.remote.checkedOut = map[string]bool{two: true} }, []string{two}, []string{one}, "deleted 1 local polecat branch(es) contained in main"},
		{"fetch fails", func(h *harness) { h.remote.fetchTargetErr = errors.New("remote unreachable") }, []string{one, two}, nil, "fetching main: remote unreachable"},
		{"listing fails", func(h *harness) { h.remote.localMergedErr = errors.New("for-each-ref failed") }, []string{one, two}, nil, "for-each-ref failed"},
		{"delete fails and the sweep goes on", func(h *harness) { h.remote.localErr = map[string]error{one: errors.New("lock refused")} }, []string{one}, []string{two}, "lock refused"},
		{"tip moved since the listing", func(h *harness) {
			h.remote.localBeforeDelete = func(b string) {
				if b == one {
					h.remote.localBranches[one] = strings.Repeat("9", 40)
				}
			}
		}, []string{one}, []string{two}, "not at the proven"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.w.WatchTarget = "main"
			h.remote.localBranches = map[string]string{one: headFor(one), two: headFor(two)}
			h.remote.localMerged = map[string]bool{one: true, two: true}
			tc.setup(h)
			var logs []string
			h.w.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

			rep := h.w.Pass(context.Background())

			if rep.Failed != 0 {
				t.Fatalf("report %v; want no failure", rep)
			}
			for _, b := range tc.kept {
				if _, ok := h.remote.localBranches[b]; !ok {
					t.Errorf("%s was deleted; want it kept", b)
				}
			}
			if !slices.Equal(h.remote.localDeleted, tc.deleted) {
				t.Errorf("localDeleted %v; want %v", h.remote.localDeleted, tc.deleted)
			}
			if tc.wantLog != "" && !logged(logs, tc.wantLog) {
				t.Fatalf("logs %q; want one naming %q", logs, tc.wantLog)
			}
		})
	}
}

// TestSweepLocalRunsWithEveryOriginListing: the local sweep runs in the pass
// that lists origin, and again at the next listing; passes that only work
// through the queued origin leftovers leave local branches alone.
func TestSweepLocalRunsWithEveryOriginListing(t *testing.T) {
	t.Parallel()
	const one, two = "polecat/opal/gt-local1+x1", "polecat/opal/gt-local2+x1"
	h := sweepFixture(t, 7)
	h.remote.localBranches = map[string]string{one: headFor(one)}
	h.remote.localMerged = map[string]bool{one: true}

	h.w.Pass(context.Background())

	if _, ok := h.remote.localBranches[one]; ok {
		t.Fatalf("%s was not deleted in the pass that listed origin", one)
	}
	if len(h.w.sweepQueue) != 2 {
		t.Fatalf("queue %v; want a 5-branch slice taken and 2 left", h.w.sweepQueue)
	}

	h.remote.localBranches[two] = headFor(two)
	h.remote.localMerged[two] = true
	h.now = h.now.Add(2 * time.Hour)
	h.w.Pass(context.Background())
	if _, ok := h.remote.localBranches[two]; !ok {
		t.Fatalf("%s was deleted while the pass only drained origin leftovers", two)
	}
	if len(h.w.sweepQueue) != 0 {
		t.Fatalf("queue %v; want it drained", h.w.sweepQueue)
	}

	h.now = h.now.Add(2 * time.Hour)
	h.w.Pass(context.Background())
	if _, ok := h.remote.localBranches[two]; ok {
		t.Fatalf("%s was not deleted at the next listing", two)
	}
}

// TestSweepDeletesTheLocalCopyOfARecordedLanding: a landing record is proof
// the bead's work is on the target whatever its tip's ancestry shows, so the
// sweep's local half takes that branch too (gt-4j1pl).
func TestSweepDeletesTheLocalCopyOfARecordedLanding(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.files.recs = []land.LandingRecord{{BeadID: "gt-abc", LandedCommit: tipHead, Target: "main"}}
	h.seedLeftover(t, branch, "gt-abc", "open", true, 2*time.Hour)
	h.remote.localBranches = map[string]string{branch: headFor(branch)}

	rep := h.w.Pass(context.Background())

	if rep.Failed != 0 {
		t.Fatalf("report %v; want no failure", rep)
	}
	if _, ok := h.remote.localBranches[branch]; ok {
		t.Fatal("the rig repository kept the branch of a recorded landing")
	}
}

// TestSweepKeepsTheRigReposCopyOfABranchItKeeps: one it keeps is kept in both
// places (gt-4j1pl).
func TestSweepKeepsTheRigReposCopyOfABranchItKeeps(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedLeftover(t, branch, "gt-abc", "closed", true, 10*time.Minute)
	h.remote.localBranches = map[string]string{branch: headFor(branch)}

	rep := h.w.Pass(context.Background())

	if rep.Failed != 0 {
		t.Fatalf("report %v; want no failure", rep)
	}
	if len(h.remote.deleted) != 0 {
		t.Fatalf("deleted %v; want the young branch kept on origin", h.remote.deleted)
	}
	if _, ok := h.remote.localBranches[branch]; !ok {
		t.Fatal("the rig repository lost a branch the sweep kept on origin")
	}
}

// TestSweepLogsALocalDeleteFailureOnce: the local half is best effort like the
// rest of the pass — a failure leaves the branch and is reported through the
// sweep's once-a-run line, never as a failure of the pass (gt-4j1pl).
func TestSweepLogsALocalDeleteFailureOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedLeftover(t, branch, "gt-abc", "closed", true, 2*time.Hour)
	h.remote.localBranches = map[string]string{branch: headFor(branch)}
	h.remote.localErr = map[string]error{branch: errors.New("checked out in a worktree")}
	var logs []string
	h.w.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

	rep := h.w.Pass(context.Background())

	if rep.Failed != 0 {
		t.Fatalf("report %v; want the local failure to stay out of it", rep)
	}
	if _, ok := h.remote.localBranches[branch]; !ok {
		t.Fatal("a branch whose local delete failed is gone from the rig repository")
	}
	if !logged(logs, "checked out in a worktree") {
		t.Fatalf("logs %q; want one naming the failed local delete", logs)
	}
	if !h.w.sweepLogged[branch] {
		t.Error("the local-delete failure skipped the sweep's once-a-run log")
	}
}

// TestSweepSweepsWhatALandingLeftBehind: the shape of the branch that
// started this (gt-ck1if) — the landing's reap never ran because the daemon
// restarted in the moment after the push — and the next run's first pass
// sweeps what it left.
func TestSweepSweepsWhatALandingLeftBehind(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.w.WatchTarget = "main"
	h.seedReady(t, "gt-abc")
	h.remote.remoteRefs = map[string]string{"refs/heads/polecat/opal/gt-abc+x1": tipHead}
	h.remote.times = map[string]time.Time{tipHead: h.now.Add(-2 * time.Hour)}
	h.remote.landed = map[string]bool{"polecat/opal/gt-abc+x1": true}
	h.remote.listErr = errors.New("origin unreachable") // the reap cannot run

	if rep := h.w.Pass(context.Background()); rep.Landed != 1 {
		t.Fatalf("report %v; want the landing", rep)
	}
	if len(h.remote.deleted) != 0 {
		t.Fatalf("deleted %v; want the reap to have failed, leaving the branch", h.remote.deleted)
	}

	// The daemon restarted before the reap could retry: the bead is closed
	// with a landing record, and the new run's first pass sweeps.
	h.remote.listErr = nil
	h.w.sweptAt = time.Time{}
	h.bd.Seed(beads.Issue{ID: "gt-abc", Title: "work", Status: "closed", Type: "task"})
	h.files.recs = []land.LandingRecord{{BeadID: "gt-abc", LandedCommit: tipHead, Target: "main"}}

	if rep := h.w.Pass(context.Background()); rep.Failed != 0 || rep.Landed != 0 {
		t.Fatalf("report %v; want a clean sweep pass", rep)
	}
	if len(h.remote.deleted) != 1 || h.remote.deleted[0] != "polecat/opal/gt-abc+x1" {
		t.Fatalf("deleted %v; want the branch the landing left", h.remote.deleted)
	}
}

// TestSweepSweepsABeadWithALandingRecord: a bead whose landing record the
// file holds is done even when its status was never closed (the daemon
// stopped between the push and the close).
func TestSweepSweepsABeadWithALandingRecord(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.files.recs = []land.LandingRecord{{BeadID: "gt-abc", LandedCommit: tipHead, Target: "main"}}
	h.seedLeftover(t, "polecat/opal/gt-abc+x1", "gt-abc", "open", true, 2*time.Hour)

	rep := h.w.Pass(context.Background())

	if rep.Failed != 0 {
		t.Fatalf("report %v; want no failure", rep)
	}
	if len(h.remote.deleted) != 1 {
		t.Fatalf("deleted %v; want the recorded landing's branch", h.remote.deleted)
	}
}

// TestSweepKeepsTheBranchOfABeadStillInPlay: a bead that is open, in
// progress, blocked, deferred or hooked keeps its branch, whatever origin
// holds.
func TestSweepKeepsTheBranchOfABeadStillInPlay(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"open", "in_progress", "blocked", "deferred", "hooked"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.seedLeftover(t, "polecat/opal/gt-abc+x1", "gt-abc", status, true, 2*time.Hour)

			rep := h.w.Pass(context.Background())

			if rep.Failed != 0 {
				t.Fatalf("report %v; want no failure", rep)
			}
			if len(h.remote.deleted) != 0 {
				t.Fatalf("deleted %v; want the %s bead's branch kept", h.remote.deleted, status)
			}
			if _, ok := h.remote.remoteRefs["refs/heads/polecat/opal/gt-abc+x1"]; !ok {
				t.Fatalf("the %s bead's branch is gone from origin", status)
			}
		})
	}
}

// TestSweepKeepsAnUnmergedBranchAndSaysSoOnce: work that is not on the
// landing branch is never deleted, and the sweep says so once per run, not
// once per interval.
func TestSweepKeepsAnUnmergedBranchAndSaysSoOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedLeftover(t, "polecat/opal/gt-abc+x1", "gt-abc", "closed", false, 2*time.Hour)
	var logs []string
	h.w.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

	rep := h.w.Pass(context.Background())
	h.now = h.now.Add(2 * time.Hour)
	h.w.Pass(context.Background())

	if rep.Failed != 0 {
		t.Fatalf("report %v; want no failure", rep)
	}
	if len(h.remote.deleted) != 0 {
		t.Fatalf("deleted %v; want the unmerged branch kept", h.remote.deleted)
	}
	if n := countLogs(logs, "kept polecat/opal/gt-abc+x1: not merged into main"); n != 1 {
		t.Fatalf("kept lines = %d, want 1 over two sweeps:\n%s", n, strings.Join(logs, "\n"))
	}
}

// TestSweepKeepsAYoungBranch: a branch pushed within the hour may belong to a
// landing or a rework still in flight.
func TestSweepKeepsAYoungBranch(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedLeftover(t, "polecat/opal/gt-abc+x1", "gt-abc", "closed", true, 10*time.Minute)

	rep := h.w.Pass(context.Background())

	if rep.Failed != 0 {
		t.Fatalf("report %v; want no failure", rep)
	}
	if len(h.remote.deleted) != 0 {
		t.Fatalf("deleted %v; want the young branch kept", h.remote.deleted)
	}
}

// TestSweepKeepsABranchThatMoved: the delete is a lease on the hash the
// listing saw, so a branch that moved in between stays.
func TestSweepKeepsABranchThatMoved(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedLeftover(t, "polecat/opal/gt-abc+x1", "gt-abc", "closed", true, 2*time.Hour)
	moved := strings.Repeat("9", 40)
	h.remote.beforeDelete = func(branch string) {
		h.remote.remoteRefs["refs/heads/"+branch] = moved
	}
	var logs []string
	h.w.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

	rep := h.w.Pass(context.Background())

	if rep.Failed != 0 {
		t.Fatalf("report %v; want no failure", rep)
	}
	if got := h.remote.remoteRefs["refs/heads/polecat/opal/gt-abc+x1"]; got != moved {
		t.Fatalf("the branch that moved is %s; want it kept", got)
	}
	if !logged(logs, "moved since it was listed") {
		t.Fatalf("logs %q; want one naming the refused delete", logs)
	}
}

// rereadRemote runs move after the queue's listing, making its tips stale, and
// counts the sweep's re-reads of branch, which fail with rereadErr when set.
type rereadRemote struct {
	*fakeRemote
	move      func(*fakeRemote)
	rereadErr error
	rereads   int
}

func (r *rereadRemote) ListRemoteRefs(prefix string) ([]RemoteRef, error) {
	if prefix == "refs/heads/"+branch {
		r.rereads++
		if r.rereadErr != nil {
			return nil, r.rereadErr
		}
	}
	refs, err := r.fakeRemote.ListRemoteRefs(prefix)
	if prefix == polecatRefPrefix && r.move != nil {
		r.move(r.fakeRemote)
	}
	return refs, err
}

// TestSweepRereadsTheTipBeforeDeleting: the queue's listing can be minutes old
// and the delete leases its hash, so the tip is read again (gt-infrkc).
func TestSweepRereadsTheTipBeforeDeleting(t *testing.T) {
	t.Parallel()
	ref := "refs/heads/" + branch
	moved := strings.Repeat("9", 40)
	for _, tc := range []struct {
		name      string
		move      func(*fakeRemote)
		rereadErr error
		deletes   int    // delete attempts the sweep makes
		wantTip   string // origin's tip after the pass, "" when gone
		wantLog   string
	}{
		{name: "unmoved", deletes: 1, wantLog: "deleted the leftover polecat branch"},
		{name: "moved", move: func(r *fakeRemote) { r.remoteRefs[ref] = moved }, wantTip: moved, wantLog: "its tip moved to " + moved},
		{name: "gone", move: func(r *fakeRemote) { delete(r.remoteRefs, ref); r.remoteRefs[ref+"0"] = moved }, wantLog: "already gone"},
		{name: "re-read fails", rereadErr: errors.New("origin hung up"), wantTip: headFor(branch), wantLog: "re-reading its tip"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.seedLeftover(t, branch, "gt-abc", "closed", true, 2*time.Hour)
			remote := &rereadRemote{fakeRemote: h.remote, move: tc.move, rereadErr: tc.rereadErr}
			h.w.Remote = remote
			attempts := 0
			h.remote.beforeDelete = func(string) { attempts++ }
			var logs []string
			h.w.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

			rep := h.w.Pass(context.Background())

			if remote.rereads != 1 {
				t.Fatalf("re-reads of %s = %d; want the guard reached once", branch, remote.rereads)
			}
			if rep.Failed != 0 || attempts != tc.deletes || len(h.remote.deleted) != tc.deletes {
				t.Fatalf("report %v, %d delete attempts, deleted %v; want no failure and %d delete", rep, attempts, h.remote.deleted, tc.deletes)
			}
			if got := h.remote.remoteRefs[ref]; got != tc.wantTip {
				t.Fatalf("origin's tip is %q; want %q", got, tc.wantTip)
			}
			if !logged(logs, tc.wantLog) {
				t.Fatalf("logs %q; want one naming %q", logs, tc.wantLog)
			}
		})
	}
}

// TestSweepNeverHoldsUpALanding: a remote that refuses the sweep's questions
// is one log line, and the landing this pass still lands.
func TestSweepNeverHoldsUpALanding(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.seedLeftover(t, "polecat/old/gt-old+x1", "gt-old", "closed", true, 2*time.Hour)
	h.remote.listErr = errors.New("origin unreachable")
	var logs []string
	h.w.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

	rep := h.w.Pass(context.Background())

	if rep.Landed != 1 || rep.Failed != 0 {
		t.Fatalf("report %v; want the landing to stand", rep)
	}
	if !logged(logs, "origin unreachable") {
		t.Fatalf("logs %q; want one naming the failed sweep", logs)
	}
}

// TestSweepRunsAtMostOnceAnInterval: the sweep is an origin listing, so a
// pass inside the interval does not list again.
func TestSweepRunsAtMostOnceAnInterval(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedLeftover(t, "polecat/opal/gt-abc+x1", "gt-abc", "closed", true, 2*time.Hour)

	h.w.Pass(context.Background())
	afterFirst := h.remote.listCalls
	if afterFirst != 2 {
		t.Fatalf("listings after the first pass = %d, want 2: the queue's and the branch's re-read", afterFirst)
	}
	h.w.Pass(context.Background())
	if h.remote.listCalls != afterFirst {
		t.Fatalf("listings after a pass inside the interval = %d, want %d", h.remote.listCalls, afterFirst)
	}
	h.now = h.now.Add(2 * time.Hour)
	h.w.Pass(context.Background())
	if h.remote.listCalls != afterFirst+1 {
		t.Fatalf("listings after the interval = %d, want %d", h.remote.listCalls, afterFirst+1)
	}
}

// TestSweepLeavesBranchesItCannotPlace: a branch that is not a polecat
// branch, or that names no bead, is none of the sweep's business.
func TestSweepLeavesBranchesItCannotPlace(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedLeftover(t, "polecat/opal/gt-abc+x1", "gt-abc", "closed", true, 2*time.Hour)
	for _, ref := range []string{"refs/heads/main", "refs/heads/polecat/opal/nobeat", "refs/heads/polecat//gt-abc+x1"} {
		h.remote.remoteRefs[ref] = headFor(ref)
	}

	rep := h.w.Pass(context.Background())

	if rep.Failed != 0 {
		t.Fatalf("report %v; want no failure", rep)
	}
	if len(h.remote.deleted) != 1 || h.remote.deleted[0] != "polecat/opal/gt-abc+x1" {
		t.Fatalf("deleted %v; want only the polecat branch that names a done bead", h.remote.deleted)
	}
}

// beadForBranchCases holds the branch shapes beadForBranch accepts and
// refuses, read by the parser's test and the export's parity test.
var beadForBranchCases = []struct {
	branch string
	want   string
}{
	{"polecat/opal/gt-abc+x1", "gt-abc"},
	{"polecat/agate/gt-abc.10+x0", "gt-abc.10"},
	{"polecat/opal/gt-abc", ""},               // no mutation suffix
	{"polecat/opal/gt-abc+", ""},              // no mutation
	{"polecat//gt-abc+x1", ""},                // no author
	{"polecat/gt-abc+x1", ""},                 // no bead segment
	{"polecat", ""},                           // the prefix alone
	{"owner/gt-abc+x1", ""},                   // not a polecat branch
	{"refs/heads/polecat/opal/gt-abc+x1", ""}, // a full ref, not the name
	{"polecat/opal/-x+y", ""},                 // a flag is not an id
	{"polecat/opal/--read-only+y", ""},        // neither is a long one
	{"", ""},
}

func TestBeadForBranch(t *testing.T) {
	t.Parallel()
	for _, c := range beadForBranchCases {
		if got := beadForBranch(c.branch); got != c.want {
			t.Errorf("beadForBranch(%q) = %q; want %q", c.branch, got, c.want)
		}
	}
}

// TestBeadForBranchExportMatches fails where the exported wrapper and
// beadForBranch disagree, so it cannot become a second parser (gt-iy9apl).
func TestBeadForBranchExportMatches(t *testing.T) {
	t.Parallel()
	for _, c := range beadForBranchCases {
		if got, want := BeadForBranch(c.branch), beadForBranch(c.branch); got != want {
			t.Errorf("BeadForBranch(%q) = %q; beadForBranch = %q", c.branch, got, want)
		}
	}
}

// TestPolecatBranchesIn: a branch named in free text is read with the
// punctuation around it trimmed, under its full ref name too, and a field that
// is not shaped like a polecat branch yields nothing (gt-ebg6yx).
func TestPolecatBranchesIn(t *testing.T) {
	t.Parallel()
	const b = "polecat/coma/gt-abc+x1"
	cases := []struct{ notes, want string }{
		{"work pushed to " + b + " for review", b},      // prose
		{"the tip of refs/heads/" + b + " is green", b}, // a full ref
		{"(see `" + b + "`).", b},                       // wrapped in prose
		{"- **" + b + "**", b},                          // bold in a list
		{"grep polecat/coma/gt-abc fails", ""},          // no mutation suffix
		{"polecat/coma/-h+x1", ""},                      // a flag is not an id
		{"README: " + b + ", then " + b, b},             // named twice, read once
		{"nothing to see", ""},                          // none
	}
	for _, c := range cases {
		if got := polecatBranchesIn(c.notes); strings.Join(got, ",") != c.want {
			t.Errorf("polecatBranchesIn(%q) = %v; want %q", c.notes, got, c.want)
		}
	}
}

// TestLandingRefreshesEachAuthorSeat: the landing that just deleted a bead's
// origin branches refreshes the seat worktree of every polecat that authored
// one — the landed branch's author and an earlier attempt's, which can differ
// — and nobody else (gt-fn9e6.55).
func TestLandingRefreshesEachAuthorSeat(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.remote.remoteRefs = map[string]string{
		"refs/heads/polecat/opal/gt-abc+x1":    tipHead,  // the branch that landed
		"refs/heads/polecat/agate/gt-abc+x0":   noteHead, // an earlier rejected attempt
		"refs/heads/polecat/opal/gt-abc.10+x1": noteHead, // a child bead
		"refs/heads/owner/gt-abc+x1":           noteHead, // not a polecat branch
		"refs/heads/main":                      noteHead,
	}
	var refreshed []string
	h.w.RefreshAuthorSeat = func(polecat string) error {
		refreshed = append(refreshed, polecat)
		return nil
	}

	rep := h.w.Pass(context.Background())

	if rep.Landed != 1 {
		t.Fatalf("report %v; want one landing", rep)
	}
	if want := []string{"agate", "opal"}; strings.Join(refreshed, ",") != strings.Join(want, ",") {
		t.Fatalf("refreshed seats %v; want %v (every author of a branch for the bead, and only those)", refreshed, want)
	}
}

// TestLandingAuthorSeatRefreshFailureIsLoggedOnce covers the hook's best
// effort: a seat whose worktree is missing or whose fetch fails is one log
// line, and the landing it follows stands.
func TestLandingAuthorSeatRefreshFailureIsLoggedOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.remote.remoteRefs = map[string]string{"refs/heads/polecat/opal/gt-abc+x1": tipHead}
	var logs []string
	h.w.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	h.w.RefreshAuthorSeat = func(string) error { return errors.New("fetch: connection refused") }

	rep := h.w.Pass(context.Background())

	if rep.Landed != 1 || rep.Failed != 0 {
		t.Fatalf("report %v; want the landing to stand", rep)
	}
	lines := 0
	for _, l := range logs {
		if strings.Contains(l, "refreshing the seat worktree of gastown/opal") {
			lines++
		}
	}
	if lines != 1 {
		t.Fatalf("author-seat refresh log lines = %d, want 1:\n%s", lines, strings.Join(logs, "\n"))
	}
}

// TestLandingRefreshesTheRequestsWorkerWhenTheBranchesCannotBeListed: a
// failed listing leaves the earlier attempts unknown, and the landing
// request's worker is the author that is still known.
func TestLandingRefreshesTheRequestsWorkerWhenTheBranchesCannotBeListed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.remote.listErr = errors.New("origin unreachable")
	var refreshed []string
	h.w.RefreshAuthorSeat = func(polecat string) error {
		refreshed = append(refreshed, polecat)
		return nil
	}

	rep := h.w.Pass(context.Background())

	if rep.Landed != 1 {
		t.Fatalf("report %v; want the landing to succeed", rep)
	}
	if strings.Join(refreshed, ",") != "opal" {
		t.Fatalf("refreshed seats %v; want the landing request's worker", refreshed)
	}
}

func TestAuthorPolecat(t *testing.T) {
	t.Parallel()
	cases := []struct {
		branch string
		want   string
	}{
		{"polecat/opal/gt-abc+x1", "opal"},
		{"polecat/agate/gt-abc.10+x0", "agate"},
		{"polecat//gt-abc+x1", ""},     // no author
		{"polecat/gt-abc+x1", ""},      // no bead segment, so no author
		{"polecat", ""},                // the prefix alone
		{"owner/gt-abc+x1", ""},        // not a polecat branch
		{"refs/heads/polecat/x+y", ""}, // a full ref, not the short name
		{"", ""},
	}
	for _, c := range cases {
		if got := authorPolecat(c.branch); got != c.want {
			t.Errorf("authorPolecat(%q) = %q; want %q", c.branch, got, c.want)
		}
	}
}

// TestAuthorSeats covers the set a landing's seat refresh covers: every
// distinct author the bead's branches name, then the landing request's
// worker when it is a bare polecat name (a crew address names no seat).
func TestAuthorSeats(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		branches []string
		worker   string
		want     []string
	}{
		{"the landed branch and an earlier attempt", []string{"polecat/opal/gt-abc+x1", "polecat/agate/gt-abc+x0"}, "opal", []string{"opal", "agate"}},
		{"the worker is not doubled", []string{"polecat/opal/gt-abc+x1"}, "opal", []string{"opal"}},
		{"no branches listed still refreshes the request's worker", nil, "opal", []string{"opal"}},
		{"branches that name nobody leave only the worker", []string{"main", "polecat//gt-abc+x1"}, "opal", []string{"opal"}},
		{"nothing to refresh", nil, "", nil},
		{"a crew actor's takeover landing refreshes no seat", nil, "town/crew/overseer", nil},
		{"a crew actor's takeover landing refreshes the branch's author", []string{"polecat/opal/gt-abc+x1"}, "town/crew/overseer", []string{"opal"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := authorSeats(c.branches, c.worker); strings.Join(got, ",") != strings.Join(c.want, ",") {
				t.Errorf("authorSeats(%v, %q) = %v; want %v", c.branches, c.worker, got, c.want)
			}
		})
	}
}

// A landing reaps the branch that landed from the rig's own repository as
// well as from origin, and leaves the bead's other branches there: the
// ledger's record names one head, so it proves the branch at that head and,
// of the bead's other branches, an earlier attempt the landing never took is
// kept whatever it holds (gt-kne58, gt-xpmr7).
func TestLandingDeletesOnlyTheBeadsLocalBranchAtTheLandedHead(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.remote.remoteRefs = map[string]string{
		"refs/heads/polecat/opal/gt-abc+x1":  tipHead,
		"refs/heads/polecat/agate/gt-abc+x0": noteHead,
		"refs/heads/owner/gt-abc+x1":         noteHead,
	}
	h.remote.localBranches = map[string]string{
		"polecat/opal/gt-abc+x1":  tipHead,
		"polecat/agate/gt-abc+x0": noteHead,
		"owner/gt-abc+x1":         noteHead,
	}
	h.files.recs = []land.LandingRecord{{BeadID: "gt-abc", Head: tipHead, LandedCommit: "cccccccccc"}}
	var logs []string
	h.w.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

	rep := h.w.Pass(context.Background())
	if rep.Landed != 1 {
		t.Fatalf("report %v; want one landing", rep)
	}
	if got := strings.Join(h.remote.localDeleted, ","); got != "polecat/opal/gt-abc+x1" {
		t.Fatalf("deleted locally %q; want only the branch at the landed head", got)
	}
	if _, ok := h.remote.localBranches["polecat/agate/gt-abc+x0"]; !ok {
		t.Error("the local copy of an earlier unlanded attempt was deleted with the landed branch")
	}
	if !logged(logs, "kept local polecat/agate/gt-abc+x0: its tip") {
		t.Fatalf("logs %q; want the kept branch named with the tip that kept it", logs)
	}
	if _, ok := h.remote.localBranches["owner/gt-abc+x1"]; !ok {
		t.Error("a branch that is not a polecat branch of the bead was deleted")
	}
}

// With no landing record the reap falls back to the target's containment: a
// tip origin's target contains goes, and one it does not is kept and logged
// (gt-kne58).
//
// That fallback is the accepted case of gt-22ewa: the branch's work reached
// origin's target and the repository's own main has not merged it — nothing
// writes that main — so the proof, and not git's merged test, has to be what
// the delete rests on.
func TestLandingDeletesTheLocalBranchTheTargetContains(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.w.WatchTarget = "main"
	h.remote.remoteRefs = map[string]string{"refs/heads/polecat/opal/gt-abc+x1": tipHead}
	h.remote.localBranches = map[string]string{"polecat/opal/gt-abc+x1": tipHead}
	h.remote.contains[tipHead] = true

	if rep := h.w.Pass(context.Background()); rep.Landed != 1 {
		t.Fatalf("report %v; want the landing to succeed", rep)
	}
	if len(h.remote.localDeleted) != 1 {
		t.Fatalf("deleted locally %v; want the branch whose tip the target contains", h.remote.localDeleted)
	}
}

// A seat that committed past the head it landed keeps that branch: those
// commits are on no target, and with origin's copy reaped the rig
// repository's is the only one left (gt-xpmr7).
func TestLandingKeepsALocalBranchAheadOfTheLandedHead(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.remote.remoteRefs = map[string]string{"refs/heads/polecat/opal/gt-abc+x1": noteHead}
	h.remote.localBranches = map[string]string{"polecat/opal/gt-abc+x1": noteHead}
	h.files.recs = []land.LandingRecord{{BeadID: "gt-abc", Head: tipHead, LandedCommit: "cccccccccc"}}
	var logs []string
	h.w.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

	if rep := h.w.Pass(context.Background()); rep.Landed != 1 {
		t.Fatalf("report %v; want the landing to succeed", rep)
	}
	if _, ok := h.remote.localBranches["polecat/opal/gt-abc+x1"]; !ok {
		t.Fatal("a branch whose tip is past the landed head was deleted")
	}
	if !logged(logs, "kept local polecat/opal/gt-abc+x1: its tip") {
		t.Fatalf("logs %q; want the kept branch named with the tip that kept it", logs)
	}
}

// A landing record that names no head proves no branch: the reap keeps the
// branch rather than reading the missing head as any head (gt-xpmr7).
func TestLandingKeepsTheLocalBranchWhenTheRecordNamesNoHead(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.remote.remoteRefs = map[string]string{"refs/heads/polecat/opal/gt-abc+x1": tipHead}
	h.remote.localBranches = map[string]string{"polecat/opal/gt-abc+x1": tipHead}
	h.files.recs = []land.LandingRecord{{BeadID: "gt-abc", LandedCommit: "cccccccccc"}}
	var logs []string
	h.w.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

	if rep := h.w.Pass(context.Background()); rep.Landed != 1 {
		t.Fatalf("report %v; want the landing to succeed", rep)
	}
	if _, ok := h.remote.localBranches["polecat/opal/gt-abc+x1"]; !ok {
		t.Fatal("a record naming no head was taken as proof of the branch")
	}
	if !logged(logs, "names no head") {
		t.Fatalf("logs %q; want the record named as the reason", logs)
	}
}

func TestLandingKeepsTheLocalBranchThatIsNotMerged(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.w.WatchTarget = "main"
	h.remote.remoteRefs = map[string]string{"refs/heads/polecat/opal/gt-abc+x1": tipHead}
	h.remote.localBranches = map[string]string{"polecat/opal/gt-abc+x1": tipHead}
	var logs []string
	h.w.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

	if rep := h.w.Pass(context.Background()); rep.Landed != 1 {
		t.Fatalf("report %v; want the landing to succeed", rep)
	}
	if _, ok := h.remote.localBranches["polecat/opal/gt-abc+x1"]; !ok {
		t.Fatal("an unmerged local branch with no landing record was deleted")
	}
	if !logged(logs, "kept local polecat/opal/gt-abc+x1: not merged") {
		t.Fatalf("logs %q; want the kept branch named", logs)
	}
}

// A branch a worktree has checked out is a polecat still working in it, and
// the landing that reaps its origin copy leaves the local one alone
// (gt-kne58).
func TestLandingKeepsTheLocalBranchAWorktreeHasCheckedOut(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.remote.remoteRefs = map[string]string{"refs/heads/polecat/opal/gt-abc+x1": tipHead}
	h.remote.localBranches = map[string]string{"polecat/opal/gt-abc+x1": tipHead}
	h.remote.checkedOut = map[string]bool{"polecat/opal/gt-abc+x1": true}
	h.files.recs = []land.LandingRecord{{BeadID: "gt-abc", Head: tipHead, LandedCommit: "cccccccccc"}}
	var logs []string
	h.w.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

	if rep := h.w.Pass(context.Background()); rep.Landed != 1 {
		t.Fatalf("report %v; want the landing to succeed", rep)
	}
	if _, ok := h.remote.localBranches["polecat/opal/gt-abc+x1"]; !ok {
		t.Fatal("a branch a worktree has checked out was deleted")
	}
	if !logged(logs, "checked out") {
		t.Fatalf("logs %q; want the refusal named", logs)
	}
}

// A local delete that fails is logged and changes nothing: the landing, the
// counters and reapBeadBranches' return are the origin half's (gt-kne58).
func TestLandingSurvivesAFailedLocalDelete(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.remote.remoteRefs = map[string]string{"refs/heads/polecat/opal/gt-abc+x1": tipHead}
	h.remote.localBranches = map[string]string{"polecat/opal/gt-abc+x1": tipHead}
	h.remote.localErr = map[string]error{"polecat/opal/gt-abc+x1": errors.New("repository is locked")}
	h.files.recs = []land.LandingRecord{{BeadID: "gt-abc", Head: tipHead, LandedCommit: "cccccccccc"}}
	var logs []string
	h.w.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

	rep := h.w.Pass(context.Background())
	if rep.Landed != 1 {
		t.Fatalf("report %v; want the landing to succeed", rep)
	}
	if _, ok := h.remote.remoteRefs["refs/heads/polecat/opal/gt-abc+x1"]; ok {
		t.Error("a failed local delete stopped the origin one")
	}
	if !logged(logs, "repository is locked") {
		t.Fatalf("logs %q; want one naming the failed local delete", logs)
	}
}

// Reaping one bead twice is a no-op: the branch the first pass took is not
// there to take again, and that is not an error (gt-kne58).
func TestLocalReapTwiceIsANoOp(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.remote.localBranches = map[string]string{branch: tipHead}
	h.files.recs = []land.LandingRecord{{BeadID: "gt-abc", Head: tipHead}}
	var logs []string
	h.w.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

	h.w.deleteLocalBranch("gt-abc", branch, tipHead, false, h.w.logf)
	h.w.deleteLocalBranch("gt-abc", branch, tipHead, false, h.w.logf)

	if got := strings.Join(h.remote.localDeleted, ","); got != branch {
		t.Fatalf("deleted %q; want %q once", got, branch)
	}
	if n := countLogs(logs, "deleted the local"); n != 1 {
		t.Fatalf("logged the local delete %d times; want once", n)
	}
}

// A landings file that cannot be read is a keep: the record is the proof,
// and without it the branch stays (gt-kne58).
func TestLocalDeleteKeepsTheBranchWhenTheLedgerCannotBeRead(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.files.err = errors.New("landings file: permission denied")
	h.remote.localBranches = map[string]string{branch: tipHead}
	var logs []string
	h.w.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

	h.w.deleteLocalBranch("gt-abc", branch, tipHead, false, h.w.logf)

	if _, ok := h.remote.localBranches[branch]; !ok {
		t.Fatal("the branch was deleted without the record that proves it landed")
	}
	if !logged(logs, "permission denied") {
		t.Fatalf("logs %q; want one naming the unreadable ledger", logs)
	}
}

// A branch that moves between the reap's read of it and the delete stays: the
// delete is pinned at the head the reap read, so the pin and not luck is what
// keeps whatever commits moved it (gt-xpmr7).
func TestLocalDeleteKeepsABranchThatMovedUnderIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.remote.localBranches = map[string]string{branch: tipHead}
	h.remote.localBeforeDelete = func(string) { h.remote.localBranches[branch] = noteHead }
	h.files.recs = []land.LandingRecord{{BeadID: "gt-abc", Head: tipHead}}
	var logs []string
	h.w.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

	h.w.deleteLocalBranch("gt-abc", branch, tipHead, false, h.w.logf)

	if got := h.remote.localBranches[branch]; got != noteHead {
		t.Fatalf("the branch is at %q; want the commit that moved it kept", got)
	}
	if !logged(logs, "not at the proven") {
		t.Fatalf("logs %q; want the pin named as the reason", logs)
	}
}

// A branch the reap cannot read is a keep: the branch it cannot read is one it
// cannot prove is the landed head (gt-xpmr7).
func TestLocalDeleteKeepsTheBranchItCannotRead(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.remote.localBranches = map[string]string{branch: tipHead}
	h.remote.localTipErr = map[string]error{branch: errors.New("repository is locked")}
	h.files.recs = []land.LandingRecord{{BeadID: "gt-abc", Head: tipHead}}
	var logs []string
	h.w.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

	h.w.deleteLocalBranch("gt-abc", branch, tipHead, false, h.w.logf)

	if _, ok := h.remote.localBranches[branch]; !ok {
		t.Fatal("a branch the reap could not read was deleted")
	}
	if !logged(logs, "repository is locked") {
		t.Fatalf("logs %q; want one naming the unreadable branch", logs)
	}
}

// deleteLocalBranch keeps the rig repository's copy of a branch unless its tip
// is the landed head or an ancestor of it: a tip behind the head is a commit the
// head already holds, so the delete is pinned at that tip and drops nothing.
// A tip ahead of or diverged from the head, and a failed ancestry read, keep
// the branch and are logged (gt-jczy2c).
func TestLocalDeleteByTipAgainstTheLandedHead(t *testing.T) {
	t.Parallel()
	const (
		behindTip   = "3333333333333333333333333333333333333333"
		divergedTip = "4444444444444444444444444444444444444444"
	)
	cases := []struct {
		name        string
		tip         string
		ancestryErr error
		deleted     bool
		logged      string
	}{
		{"a tip equal to the landed head is deleted", tipHead, nil, true, "deleted the local polecat branch"},
		{"a tip behind the landed head is deleted, pinned at the tip", behindTip, nil, true, "deleted the local polecat branch"},
		{"a diverged tip is kept", divergedTip, nil, false, "is not the landed head"},
		{"a tip ahead of the landed head is kept", noteHead, nil, false, "is not the landed head"},
		{"a failed ancestry read keeps the branch and logs it", behindTip, errors.New("repository is locked"), false, "repository is locked"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.remote.localBranches = map[string]string{branch: c.tip}
			h.remote.ancestors = map[string]bool{behindTip: true}
			h.remote.ancestryErr = c.ancestryErr
			h.files.recs = []land.LandingRecord{{BeadID: "gt-abc", Head: tipHead}}
			var logs []string
			h.w.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

			h.w.deleteLocalBranch("gt-abc", branch, tipHead, false, h.w.logf)

			_, held := h.remote.localBranches[branch]
			if held == c.deleted {
				t.Fatalf("branch held = %v; want it deleted = %v", held, c.deleted)
			}
			if !logged(logs, c.logged) {
				t.Fatalf("logs %q; want one containing %q", logs, c.logged)
			}
		})
	}
}

// sweepFixture seeds n closed, merged leftover branches (gt-sw00 ... ) and
// returns the harness: the sweep's reads of their beads are the subject of the
// rows below (gt-f5os6z).
func sweepFixture(t *testing.T, n int) *harness {
	t.Helper()
	h := newHarness(t)
	for i := 0; i < n; i++ {
		bead := fmt.Sprintf("gt-sw%02d", i)
		h.seedLeftover(t, "polecat/opal/"+bead+"+x1", bead, "closed", true, 2*time.Hour)
	}
	return h
}

// passUntilSwept runs passes until the sweep's queue is empty: one pass judges
// at most sweepBatchSize branches (gt-j06rsg).
func (h *harness) passUntilSwept(ctx context.Context) {
	h.t.Helper()
	for i := 0; i < 20; i++ {
		h.w.Pass(ctx)
		if len(h.w.sweepQueue) == 0 {
			return
		}
	}
	h.t.Fatalf("the sweep queue %v did not drain in 20 passes", h.w.sweepQueue)
}

// TestSweepReadsBeadsInOneBatch: the sweep reads its branches' beads with one
// ShowMultiple and no Show, leaves a bead with a landing record out of the
// batch, and falls back to one Show per branch for a store without ShowMultiple
// or a batch that fails; every row still deletes the finished branches
// (gt-f5os6z).
func TestSweepReadsBeadsInOneBatch(t *testing.T) {
	t.Parallel()
	const branches = 10
	t.Run("one batch per slice and no show", func(t *testing.T) {
		t.Parallel()
		h := sweepFixture(t, branches)
		store := &batchStore{Beads: h.bd, fake: h.bd}
		h.w.Beads = store

		h.passUntilSwept(context.Background())

		if len(store.batches) != 2 || len(store.batches[0])+len(store.batches[1]) != branches || len(store.shows) != 0 {
			t.Errorf("batches %v and shows %v, want two slice batches of %d ids and no show", store.batches, store.shows, branches)
		}
		if len(h.remote.deleted) != branches {
			t.Errorf("deleted %d branches, want %d", len(h.remote.deleted), branches)
		}
	})
	t.Run("a landing record is not read", func(t *testing.T) {
		t.Parallel()
		h := sweepFixture(t, branches)
		h.files.recs = []land.LandingRecord{{BeadID: "gt-sw03", LandedCommit: tipHead, Target: "main"}}
		store := &batchStore{Beads: h.bd, fake: h.bd}
		h.w.Beads = store

		h.passUntilSwept(context.Background())

		// The startup repair reads the record's bead in a batch of its own; the
		// sweep's batches are the slices of the other nine.
		swept := 0
		for _, b := range store.batches {
			if !slices.Contains(b, "gt-sw03") {
				swept += len(b)
			}
		}
		if swept != branches-1 || len(store.shows) != 0 {
			t.Errorf("batches %v and shows %v, want the nine beads without a landing record in slice batches and no show", store.batches, store.shows)
		}
	})
	t.Run("a store without ShowMultiple reads one at a time", func(t *testing.T) {
		t.Parallel()
		h := sweepFixture(t, branches)
		store := &perRecordStore{Beads: h.bd, fake: h.bd}
		h.w.Beads = store

		h.passUntilSwept(context.Background())

		if len(store.shows) != branches || len(h.remote.deleted) != branches {
			t.Errorf("shows %d, deleted %d, want %d each", len(store.shows), len(h.remote.deleted), branches)
		}
	})
	t.Run("an unreadable landings file keeps every branch", func(t *testing.T) {
		t.Parallel()
		h := sweepFixture(t, branches)
		h.files.err = errors.New("the landings file cannot be read")

		h.passUntilSwept(context.Background())

		if len(h.remote.deleted) != 0 {
			t.Errorf("deleted %v, want every branch kept while the landings file cannot be read", h.remote.deleted)
		}
	})
	t.Run("a failed batch reads one at a time", func(t *testing.T) {
		t.Parallel()
		h := sweepFixture(t, branches)
		store := &batchStore{Beads: h.bd, fake: h.bd, batchErr: errors.New("bd show: context deadline exceeded")}
		h.w.Beads = store

		h.passUntilSwept(context.Background())

		if len(store.batches) != 2 || len(store.shows) != branches || len(h.remote.deleted) != branches {
			t.Errorf("batches %d, shows %d, deleted %d, want 2, %d and %d", len(store.batches), len(store.shows), len(h.remote.deleted), branches, branches)
		}
	})
}

// partialBatchStore is the batch double with an answer that is only partial:
// drop names the ids it answers nothing for, as the real client leaves out an
// id it could not find (Beads.ShowMultiple: "Missing IDs are not included"),
// nilEntry names the ids it answers with no record at all, and blankStatus
// names the ids whose entry carries an empty status.
type partialBatchStore struct {
	*batchStore
	drop        map[string]bool
	nilEntry    map[string]bool
	blankStatus map[string]bool
}

func (s *partialBatchStore) ShowMultiple(ids []string) (map[string]*beads.Issue, error) {
	all, err := s.batchStore.ShowMultiple(ids)
	if err != nil {
		return nil, err
	}
	out := make(map[string]*beads.Issue, len(all))
	for id, issue := range all {
		switch {
		case s.drop[id]:
			continue
		case s.nilEntry[id]:
			out[id] = nil
		case s.blankStatus[id]:
			blank := *issue
			blank.Status = ""
			out[id] = &blank
		default:
			out[id] = issue
		}
	}
	return out, nil
}

// TestSweepPartialBatchReadsMissingBeads: a batch that answers only some of
// its ids is not a whole answer. An open bead and one bd cannot find are each
// read with one Show and keep their branch; a closed bead the batch left out
// is read with Show and swept. Counting a missing bead done deletes the first
// two (gt-vnktef).
func TestSweepPartialBatchReadsMissingBeads(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	const (
		openBranch   = "polecat/opal/gt-swp0+x1"
		goneBranch   = "polecat/opal/gt-swp1+x1"
		closedBranch = "polecat/opal/gt-swp2+x1"
	)
	h.seedLeftover(t, openBranch, "gt-swp0", "open", true, 2*time.Hour)
	h.seedLeftover(t, goneBranch, "gt-swp1", "closed", true, 2*time.Hour)
	h.seedLeftover(t, closedBranch, "gt-swp2", "closed", true, 2*time.Hour)
	if err := h.bd.DeleteIssues("gt-swp1"); err != nil {
		t.Fatalf("removing gt-swp1: %v", err)
	}
	store := &partialBatchStore{
		batchStore: &batchStore{Beads: h.bd, fake: h.bd},
		drop:       map[string]bool{"gt-swp0": true, "gt-swp2": true},
	}
	h.w.Beads = store
	var logs []string
	h.w.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

	h.w.Pass(context.Background())

	if want := []string{closedBranch}; !slices.Equal(h.remote.deleted, want) {
		t.Errorf("deleted %v; want only %v", h.remote.deleted, want)
	}
	if got := slices.Sorted(slices.Values(store.shows)); !slices.Equal(got, []string{"gt-swp0", "gt-swp1", "gt-swp2"}) {
		t.Errorf("shows %v; want one Show for each bead the batch left out", store.shows)
	}
	for _, branch := range []string{openBranch, goneBranch} {
		if _, ok := h.remote.remoteRefs["refs/heads/"+branch]; !ok {
			t.Errorf("%s is gone from origin; want it kept", branch)
		}
	}
	if !logged(logs, "gt-swp1") {
		t.Errorf("logs %q; want one naming the bead bd cannot find", logs)
	}
}

// TestSweepPartialBatchKeepsANilEntry: a batch entry with no record proves
// nothing about its bead, so its branch stays. Counting a nil entry done
// deletes it (gt-vnktef).
func TestSweepPartialBatchKeepsANilEntry(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	const kept = "polecat/opal/gt-swn0+x1"
	h.seedLeftover(t, kept, "gt-swn0", "closed", true, 2*time.Hour)
	store := &partialBatchStore{
		batchStore: &batchStore{Beads: h.bd, fake: h.bd},
		nilEntry:   map[string]bool{"gt-swn0": true},
	}
	h.w.Beads = store

	h.w.Pass(context.Background())

	if len(h.remote.deleted) != 0 {
		t.Errorf("deleted %v; want the nil entry's branch kept", h.remote.deleted)
	}
	if _, ok := h.remote.remoteRefs["refs/heads/"+kept]; !ok {
		t.Fatalf("%s is gone from origin; want it kept", kept)
	}
	if len(store.shows) != 0 {
		t.Errorf("shows %v; want no Show for an id the batch answered", store.shows)
	}
}

// queueRefs seeds n polecat refs gt-q00 onwards plus a polecat ref that names
// no bead, and returns the sweepable ones as the listing answers them: name
// and the hash origin points at.
func (h *harness) queueRefs(n int) []RemoteRef {
	if h.remote.remoteRefs == nil {
		h.remote.remoteRefs = map[string]string{}
	}
	h.remote.remoteRefs["refs/heads/polecat/opal/a"] = headFor("a")
	refs := make([]RemoteRef, 0, n)
	for i := 0; i < n; i++ {
		name := fmt.Sprintf("refs/heads/polecat/opal/gt-q%02d+x1", i)
		h.remote.remoteRefs[name] = headFor(name)
		refs = append(refs, RemoteRef{Name: name, Hash: headFor(name)})
	}
	return refs
}

// unfilteredRemote hands a listing a ref the polecat prefix would not have
// returned, so a test can prove the queue drops a name that is no polecat
// branch rather than trusting the listing's filter (gt-jb5nz7).
type unfilteredRemote struct {
	*fakeRemote
	extra []RemoteRef
}

func (r *unfilteredRemote) ListRemoteRefs(prefix string) ([]RemoteRef, error) {
	refs, err := r.fakeRemote.ListRemoteRefs(prefix)
	if err != nil {
		return nil, err
	}
	return append(refs, r.extra...), nil
}

// TestSweepQueueAnswersFiveAtATime: one listing answers the first five
// sweepable refs in listing order, the next call the next five with no
// listing, and a name that is no polecat branch is never queued (gt-jb5nz7).
func TestSweepQueueAnswersFiveAtATime(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	listing := h.queueRefs(12)
	h.w.Remote = &unfilteredRemote{fakeRemote: h.remote, extra: []RemoteRef{{Name: "refs/heads/main", Hash: headFor("main")}}}
	for _, want := range [][2]int{{0, 5}, {5, 10}} {
		got := h.w.sweepQueueDue()
		if !slices.Equal(got, listing[want[0]:want[1]]) || h.remote.listCalls != 1 {
			t.Fatalf("answer %v with %d listings; want %v from one", got, h.remote.listCalls, listing[want[0]:want[1]])
		}
		got[0].Name = "refs/heads/polecat/opal/tampered"
		if h.w.sweepQueue[0] != listing[want[0]] {
			t.Fatalf("the queue head %v changed with the answer; want %v", h.w.sweepQueue[0], listing[want[0]])
		}
		h.w.sweepQueue = h.w.sweepQueue[len(got):]
	}
	if !slices.Equal(h.w.sweepQueue, listing[10:]) {
		t.Fatalf("queue %v; want the remaining polecat refs %v and no refs/heads/main", h.w.sweepQueue, listing[10:])
	}
}

// TestSweepQueueListsOnlyWhenEmptyAndDue: an empty queue inside the interval
// answers none; refs remaining are answered past it without relisting; once
// empty and past it a listing happens; a failed listing is logged and waits.
func TestSweepQueueListsOnlyWhenEmptyAndDue(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.queueRefs(12)
	var logs []string
	h.w.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	h.w.sweptAt = h.now.Add(-10 * time.Minute)
	if got := h.w.sweepQueueDue(); len(got) != 0 || h.remote.listCalls != 0 {
		t.Fatalf("inside the interval: answered %d with %d listings; want none", len(got), h.remote.listCalls)
	}
	h.now = h.now.Add(2 * time.Hour)
	if got := h.w.sweepQueueDue(); len(got) != 5 || h.remote.listCalls != 1 {
		t.Fatalf("due sweep: answered %d with %d listings; want 5 from one", len(got), h.remote.listCalls)
	}
	h.now = h.now.Add(2 * time.Hour)
	if got := h.w.sweepQueueDue(); len(got) != 5 || h.remote.listCalls != 1 {
		t.Fatalf("refs remaining: answered %d with %d listings; want 5 without relisting", len(got), h.remote.listCalls)
	}
	h.w.sweepQueue = nil
	h.remote.listErr = errors.New("origin unreachable")
	if got := h.w.sweepQueueDue(); len(got) != 0 || !logged(logs, "origin unreachable") {
		t.Fatalf("failed listing: answered %d, logs %q; want none and the failure named", len(got), logs)
	}
	h.remote.listErr = nil
	if got := h.w.sweepQueueDue(); len(got) != 0 || h.remote.listCalls != 2 {
		t.Fatalf("after a failed listing: answered %d with %d listings; want none and no relisting", len(got), h.remote.listCalls)
	}
	h.now = h.now.Add(2 * time.Hour)
	if got := len(h.w.sweepQueueDue()); got != 5 || h.remote.listCalls != 3 {
		t.Fatalf("after the interval: answered %d with %d listings; want 5 from a new listing", got, h.remote.listCalls)
	}
}

// TestSweepJudgesOneSlicePerPass: twelve branches take three passes — five,
// five and two — from one listing, and a fourth pass inside the interval judges
// nothing (gt-j06rsg).
func TestSweepJudgesOneSlicePerPass(t *testing.T) {
	t.Parallel()
	h := sweepFixture(t, 12)
	var judged []int
	for i := 0; i < 3; i++ {
		before := len(h.remote.deleted)
		h.w.Pass(context.Background())
		judged = append(judged, len(h.remote.deleted)-before)
	}
	h.w.Pass(context.Background())
	if want := []int{5, 5, 2}; !slices.Equal(judged, want) || len(h.remote.deleted) != 12 || h.remote.listCalls != 13 {
		t.Fatalf("passes judged %v then %d deleted from %d listings; want %v, 12 and 13: the queue's and a re-read of each", judged, len(h.remote.deleted), h.remote.listCalls, want)
	}
}

// TestSweepSliceStopsOnDrain: a worker that starts draining, or whose context
// ends, judges no further branch and keeps the rest of the slice queued for a
// later pass (gt-j06rsg).
func TestSweepSliceStopsOnDrain(t *testing.T) {
	t.Parallel()
	for name, stop := range map[string]func(*harness) context.Context{
		"a worker that starts draining": func(h *harness) context.Context {
			h.w.Draining = func() bool { return len(h.remote.deleted) > 0 }
			return context.Background()
		},
		"a context that ends": func(h *harness) context.Context {
			ctx, cancel := context.WithCancel(context.Background())
			h.remote.beforeDelete = func(string) { cancel() }
			return ctx
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := sweepFixture(t, 3)
			h.w.Pass(stop(h))
			if len(h.remote.deleted) != 1 || len(h.w.sweepQueue) != 2 {
				t.Fatalf("deleted %v with queue %v; want the one judged branch and the two it left queued", h.remote.deleted, h.w.sweepQueue)
			}
			h.w.Draining, h.remote.beforeDelete = nil, nil
			h.w.Pass(context.Background())
			if len(h.remote.deleted) != 3 || len(h.w.sweepQueue) != 0 {
				t.Fatalf("deleted %v with queue %v; want the next pass to judge the remaining two", h.remote.deleted, h.w.sweepQueue)
			}
		})
	}
}

// TestSweepFetchesTheTargetOncePerSlice: the target is fetched once, before
// the first merge test and shared with the local branch sweep; a slice with
// no branch reaching a merge test still pays the local sweep's one fetch
// (gt-mcs1uj).
func TestSweepFetchesTheTargetOncePerSlice(t *testing.T) {
	t.Parallel()
	t.Run("a slice judged", func(t *testing.T) {
		t.Parallel()
		h := sweepFixture(t, 4)
		h.w.Pass(context.Background())
		want := []string{"fetch", "merge", "merge", "merge", "merge"}
		if h.remote.fetchTargetN != 1 || !slices.Equal(h.remote.events, want) {
			t.Fatalf("fetches %d, events %v; want one fetch before the four merge tests %v", h.remote.fetchTargetN, h.remote.events, want)
		}
	})
	t.Run("no branch judged", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		for i := 0; i < 4; i++ {
			bead := fmt.Sprintf("gt-nf%02d", i)
			h.seedLeftover(t, "polecat/opal/"+bead+"+x1", bead, "open", true, 2*time.Hour)
		}
		h.w.Pass(context.Background())
		if h.remote.fetchTargetN != 1 || !slices.Equal(h.remote.events, []string{"fetch"}) {
			t.Fatalf("fetches %d, events %v; want the local sweep's one fetch and no merge test", h.remote.fetchTargetN, h.remote.events)
		}
	})
}

// TestSweepTargetFetchFailureJudgesNothing: a failed target fetch judges,
// deletes and remembers nothing of the slice, which a later sweep re-lists.
func TestSweepTargetFetchFailureJudgesNothing(t *testing.T) {
	t.Parallel()
	h := sweepFixture(t, 3)
	h.remote.fetchTargetErr = errors.New("fetch: could not read from remote")
	var logs []string
	h.w.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

	h.w.Pass(context.Background())

	if h.remote.fetchTargetN != 1 {
		t.Errorf("fetches %d; want the slice's one attempt", h.remote.fetchTargetN)
	}
	if len(h.remote.deleted) != 0 || !slices.Equal(h.remote.events, []string{"fetch"}) {
		t.Errorf("deleted %v, events %v; want no branch judged after the failed fetch", h.remote.deleted, h.remote.events)
	}
	if len(h.w.sweepNotMerged) != 0 {
		t.Errorf("remembered %v; want no branch remembered", h.w.sweepNotMerged)
	}
	if len(h.w.sweepQueue) != 0 {
		t.Errorf("queue %v; want the failed slice off it", h.w.sweepQueue)
	}
	if !logged(logs, "fetch: could not read from remote") {
		t.Errorf("logs %q; want the failed fetch named", logs)
	}

	h.remote.fetchTargetErr = nil
	h.now = h.now.Add(2 * time.Hour)
	h.w.Pass(context.Background())

	if len(h.remote.deleted) != 3 {
		t.Fatalf("deleted %v after the fetch recovered; want the later sweep to judge all three", h.remote.deleted)
	}
}

// TestSweepLocalFetchFailureSkipsBothSteps: a failed local fetch ends the pass.
// The origin step needs the same fetch for every branch it judges, so it is
// skipped too: one fetch, no merge test, and the origin branch stays queued
// for the next interval.
func TestSweepLocalFetchFailureSkipsBothSteps(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	const branch = "polecat/opal/gt-old+x1"
	h.seedLeftover(t, branch, "gt-old", "closed", true, 2*time.Hour)
	h.remote.fetchTargetErr = errors.New("remote unreachable")
	var logs []string
	h.w.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

	h.w.Pass(context.Background())

	if h.remote.fetchTargetN != 1 || !slices.Equal(h.remote.events, []string{"fetch"}) {
		t.Errorf("fetches %d, events %v; want the local sweep's one attempt and no origin step", h.remote.fetchTargetN, h.remote.events)
	}
	if !logged(logs, "local polecat branches: fetching main") {
		t.Errorf("logs %q; want the local fetch failure named", logs)
	}
	if _, ok := h.remote.remoteRefs["refs/heads/"+branch]; !ok {
		t.Errorf("%s left origin; want it kept when the fetch fails", branch)
	}
	if len(h.w.sweepQueue) != 0 {
		t.Errorf("queue %v; want the origin step to have queued nothing", h.w.sweepQueue)
	}
}

// TestSweepPartialBatchKeepsAnEmptyStatus: a batch entry whose status is empty
// says nothing about the bead, and an unknown status never licenses a delete.
// Counting an empty status done deletes the branch (gt-vnktef).
func TestSweepPartialBatchKeepsAnEmptyStatus(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	const kept = "polecat/opal/gt-swe0+x1"
	h.seedLeftover(t, kept, "gt-swe0", "closed", true, 2*time.Hour)
	store := &partialBatchStore{
		batchStore:  &batchStore{Beads: h.bd, fake: h.bd},
		blankStatus: map[string]bool{"gt-swe0": true},
	}
	h.w.Beads = store

	h.w.Pass(context.Background())

	if len(h.remote.deleted) != 0 {
		t.Errorf("deleted %v; want an empty-status entry's branch kept", h.remote.deleted)
	}
	if _, ok := h.remote.remoteRefs["refs/heads/"+kept]; !ok {
		t.Fatalf("%s is gone from origin; want it kept", kept)
	}
	if len(store.shows) != 0 {
		t.Errorf("shows %v; want no Show for an id the batch answered", store.shows)
	}
}

// TestSweepRemembersABranchNotMerged: a branch answered not merged, no error,
// stays out of the next listing at that hash; a moved head is judged (gt-g7tiv2).
func TestSweepRemembersABranchNotMerged(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	const parked = "polecat/opal/gt-nmr0+x1"
	h.seedLeftover(t, parked, "gt-nmr0", "closed", false, 2*time.Hour)
	store := &batchStore{Beads: h.bd, fake: h.bd}
	h.w.Beads = store
	h.w.Pass(context.Background())
	// Now merged at the same hash: a merge test would delete it, a bead read would show.
	h.remote.landed[parked] = true
	reads := len(store.batches) + len(store.shows)
	h.now = h.now.Add(2 * time.Hour)
	h.w.Pass(context.Background())
	if got := len(store.batches) + len(store.shows); got != reads || len(h.remote.deleted) != 0 {
		t.Fatalf("same hash: %d bead reads, deleted %v; want no bead read and no merge test", got-reads, h.remote.deleted)
	}
	moved := headFor(parked + "-moved")
	h.remote.remoteRefs["refs/heads/"+parked] = moved
	h.remote.times[moved] = h.now.Add(-2 * time.Hour)
	h.now = h.now.Add(2 * time.Hour)
	h.w.Pass(context.Background())
	if !slices.Equal(h.remote.deleted, []string{parked}) {
		t.Fatalf("deleted %v; want the moved head judged again and deleted", h.remote.deleted)
	}
}

// TestSweepForgetsABranchGoneFromOrigin: a remembered branch that left origin
// is forgotten at the next listing, so pushing it again judges it (gt-g7tiv2).
func TestSweepForgetsABranchGoneFromOrigin(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	const parked = "polecat/opal/gt-nfg+x1"
	h.seedLeftover(t, parked, "gt-nfg", "closed", false, 2*time.Hour)
	h.w.Pass(context.Background())
	delete(h.remote.remoteRefs, "refs/heads/"+parked)
	h.remote.landed[parked] = true
	h.now = h.now.Add(2 * time.Hour)
	h.w.Pass(context.Background())
	h.remote.remoteRefs["refs/heads/"+parked] = headFor(parked)
	h.now = h.now.Add(2 * time.Hour)
	h.w.Pass(context.Background())
	if !slices.Equal(h.remote.deleted, []string{parked}) {
		t.Fatalf("deleted %v; want the branch pushed again at the same hash judged and deleted", h.remote.deleted)
	}
}

// TestSweepRemembersOnlyNotMerged: a bead read error, an open bead, a failed
// merge test, a tip too young, an unreadable commit time and a failed delete
// are no answer, so the branch is judged again next sweep (gt-g7tiv2).
func TestSweepRemembersOnlyNotMerged(t *testing.T) {
	t.Parallel()
	const parked = "polecat/opal/gt-nmo+x1"
	for _, tc := range []struct {
		name, status, fail string
		age                time.Duration
	}{
		{"a bead read error", "closed", "show", 2 * time.Hour},
		{"an open bead", "open", "", 2 * time.Hour},
		{"a merge test error", "closed", "landed", 2 * time.Hour},
		{"a tip too young", "closed", "", 10 * time.Minute},
		{"an unreadable commit time", "closed", "time", 2 * time.Hour},
		{"a failed delete", "closed", "delete", 2 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.seedLeftover(t, parked, "gt-nmo", tc.status, true, tc.age)
			switch tc.fail {
			case "show":
				h.w.Beads = &perRecordStore{Beads: h.bd, fake: h.bd}
				h.bd.FailWith("show", errors.New("bd show: context deadline exceeded"))
			case "landed":
				h.remote.landedErr = errors.New("git cherry: exit 128")
			case "time":
				h.remote.timeErr = errors.New("git log: bad object")
			case "delete":
				h.remote.deleteErr = map[string]error{parked: errors.New("no lease")}
			}
			h.w.Pass(context.Background())
			if len(h.remote.deleted) != 0 {
				t.Fatalf("first sweep deleted %v; want the branch kept", h.remote.deleted)
			}
			h.remote.landedErr, h.remote.timeErr, h.remote.deleteErr = nil, nil, nil
			h.bd.FailWith("show", nil)
			h.bd.Seed(beads.Issue{ID: "gt-nmo", Title: "work", Status: "closed", Type: "task"})
			h.now = h.now.Add(2 * time.Hour)
			h.w.Pass(context.Background())
			if !slices.Equal(h.remote.deleted, []string{parked}) {
				t.Fatalf("deleted %v; want the next sweep to judge the branch again and delete it", h.remote.deleted)
			}
		})
	}
}

const sweepBoom = "sweep boom"
const sweepOld = "polecat/old/gt-old+x1"

// panicFetchRemote panics on every target fetch.
type panicFetchRemote struct{ *fakeRemote }

func (*panicFetchRemote) FetchTarget(string) error { panic(sweepBoom) }

// Red without the sweep in landOne: a local branch the target contains is gone
// before the pass's ready bead lands.
func TestLandOneSweepsLocalBranchesBeforeALanding(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.w.WatchTarget = "main"
	h.remote.localBranches = map[string]string{sweepOld: headFor(sweepOld)}
	h.remote.localMerged = map[string]bool{sweepOld: true}
	var swept bool
	h.lander.fn = func(int, land.Work) (land.Result, error) {
		swept = slices.Contains(h.remote.localDeleted, sweepOld)
		return land.Result{LandedCommit: "cccccccccc", PatchID: "pppppppppp"}, nil
	}
	if rep := h.w.Pass(context.Background()); rep.Landed != 1 || !swept {
		t.Fatalf("report %v, swept before landing %v (localDeleted %v); want %s swept first", rep, swept, h.remote.localDeleted, sweepOld)
	}
}

// A draining worker sweeps nothing before a landing, and the landing still runs.
func TestLandOneDrainingSweepsNothingBeforeALanding(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.w.WatchTarget = "main"
	h.w.Draining = func() bool { return true }
	h.remote.localBranches = map[string]string{sweepOld: headFor(sweepOld)}
	h.remote.localMerged = map[string]bool{sweepOld: true}
	var rep Report
	work := h.w.landingWork(land.Work{BeadID: "gt-abc", Branch: branch, Head: noteHead, Target: "main", Worker: "opal"}, "gt-abc", false)
	h.w.landOne(context.Background(), work, &rep)
	if len(h.lander.calls) != 1 || rep.Landed != 1 || !h.w.sweptAt.IsZero() || h.remote.fetchTargetN != 0 || len(h.remote.localDeleted) != 0 {
		t.Fatalf("landings %d, report %v, sweptAt %v, fetches %d, localDeleted %v; want the landing and no sweep", len(h.lander.calls), rep, h.w.sweptAt, h.remote.fetchTargetN, h.remote.localDeleted)
	}
}

// A panic in the sweep before a landing parks no bead: the landing runs and
// OnPanic sees the panic once.
func TestLandOneSweepPanicLeavesTheLanding(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedReady(t, "gt-abc")
	h.w.WatchTarget = "main"
	h.w.Remote = &panicFetchRemote{fakeRemote: h.remote}
	var panics []string
	h.w.OnPanic = func(r any) { panics = append(panics, fmt.Sprint(r)) }
	var rep Report
	work := h.w.landingWork(land.Work{BeadID: "gt-abc", Branch: branch, Head: noteHead, Target: "main", Worker: "opal"}, "gt-abc", false)
	h.w.landOne(context.Background(), work, &rep)
	if len(h.lander.calls) != 1 || rep.Landed != 1 || h.w.bead("gt-abc").parked || len(panics) != 1 || panics[0] != sweepBoom {
		t.Fatalf("landings %d, report %v, parked %v, OnPanic %q; want gt-abc landed with the sweep's panic once", len(h.lander.calls), rep, h.w.bead("gt-abc").parked, panics)
	}
}
