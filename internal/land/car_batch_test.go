package land

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
)

// batchWorld is a batch fixture: origin main carries the om config and risk list.
type batchWorld struct {
	f     *landFixture
	l     *Lander
	store *AheadStore
	repo  Repo
	main0 string
}

func newBatchWorld(t *testing.T) *batchWorld {
	t.Helper()
	f := newLandFixture(t)
	main0 := f.git.Commit(t, f.origin, "main", "main: config and risk list", map[string]string{
		omConfigFile: keyOMConfig, RiskPathsFile: "risky/**\n"})
	f.base = f.git.Commit(t, f.origin, "main", "main: b on main", map[string]string{"b.txt": "main-line\n"})
	l := f.lander()
	l.Reviewer = reuseLandReviewer{fakeReviewer: f.review, version: stubOMVersion}
	store := TownAheadStore(f.town, "gastown")
	store.Now = l.Now
	l.Ahead = store
	config := filepath.Join(t.TempDir(), "om.json")
	if err := os.WriteFile(config, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	l.OMConfigPath = config
	return &batchWorld{f: f, l: l, store: store, repo: f.git.Open(f.origin), main0: main0}
}

// addWork makes a branch, seeds its ready bead, and stores an approving review.
func (bw *batchWorld) addWork(t *testing.T, bead, branch, from string, files map[string]string, seed bool, labels ...string) Work {
	t.Helper()
	f := bw.f
	f.git.SetRef(t, f.origin, "refs/heads/"+branch, from)
	head := f.git.Commit(t, f.origin, branch, "feat: "+bead, files)
	w := Work{BeadID: bead, Rig: "gastown", Branch: branch, Head: head, Target: "main", Worker: "opal"}
	f.bd.Seed(beads.Issue{ID: bead, Title: bead, Status: "hooked", Type: "task",
		Assignee: "gastown/polecats/opal", Labels: append([]string{LabelReadyToLand}, labels...),
		Notes: FormatReadyNote(w)})
	if seed {
		rec := reuseAskRecord(bw.key(t, w), f.base, bw.l.now().Add(-time.Minute))
		if err := bw.store.Put(rec); err != nil {
			t.Fatal(err)
		}
	}
	return w
}
func (bw *batchWorld) key(t *testing.T, w Work) ReviewKey {
	t.Helper()
	issue, err := bw.f.bd.Show(w.BeadID)
	if err != nil {
		t.Fatal(err)
	}
	op := bw.l.operatorConfig(w.BeadID)
	accepted, _ := bw.l.acceptedRisks(w.BeadID, op)
	in := BuildReviewInput(issue, bw.l.beadComments(issue), op, accepted, bw.l.roundsText(w.BeadID),
		bw.f.base, w.Head, w.Branch, "", bw.repo)
	key, _, err := bw.l.reviewKey(context.Background(), bw.repo, bw.repo, w, in, bw.f.base, w.Head)
	if err != nil {
		t.Fatalf("reviewKey: %v", err)
	}
	return key
}
func (bw *batchWorld) bead(t *testing.T, id string) *beads.Issue {
	t.Helper()
	is, err := bw.f.bd.Show(id)
	if err != nil {
		t.Fatal(err)
	}
	return is
}

// storeRejection stores a request-changes record for w.
func (bw *batchWorld) storeRejection(t *testing.T, w Work) {
	t.Helper()
	rec := reuseAskRecord(bw.key(t, w), bw.f.base, bw.l.now().Add(-time.Minute))
	rec.Verdict = storedOnlyRejection()
	if err := bw.store.Put(rec); err != nil {
		t.Fatal(err)
	}
}

// storeOtherHead stores an approve for w's bead at another head, which does not fit w.
func (bw *batchWorld) storeOtherHead(t *testing.T, w Work) {
	t.Helper()
	w.Head = bw.addWork(t, "gt-other", "polecat/other/gt-other+x1", bw.f.base, map[string]string{"x.txt": "x\n"}, false).Head
	if err := bw.store.Put(reuseAskRecord(bw.key(t, w), bw.f.base, bw.l.now().Add(-time.Minute))); err != nil {
		t.Fatal(err)
	}
}

// wtPath is the landing worktree the fixture's first slot uses.
func (bw *batchWorld) wtPath() string { return filepath.Join(bw.f.workRoot, "wt") }

// hasWorktree fails unless the landing worktree is present.
func (bw *batchWorld) hasWorktree(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(bw.wtPath()); err != nil {
		t.Fatalf("worktree before cleanup: %v; want it present", err)
	}
}

// cleanupRemovesWorktree runs cleanup and fails if the worktree remains.
func (bw *batchWorld) cleanupRemovesWorktree(t *testing.T, cleanup func()) {
	t.Helper()
	cleanup()
	if _, err := os.Stat(bw.wtPath()); !os.IsNotExist(err) {
		t.Errorf("worktree still present after cleanup: %v", err)
	}
}

// TestStackBatchStacksDisjointBranches: two branches stack, the second on the first, no om.
func TestStackBatchStacksDisjointBranches(t *testing.T) {
	t.Parallel()
	bw := newBatchWorld(t)
	w1 := bw.addWork(t, "gt-one", "polecat/one/gt-one+x1", bw.f.base, map[string]string{"g1.txt": "one\n"}, true)
	w2 := bw.addWork(t, "gt-two", "polecat/two/gt-two+x1", bw.f.base, map[string]string{"g2.txt": "two\n"}, true)
	members, outcomes, cleanup := bw.l.stackBatch(context.Background(), []Work{w1, w2})
	defer cleanup()
	if len(outcomes) != 0 || len(members) != 2 {
		t.Fatalf("members = %d, outcomes = %+v; want 2 members and no outcome", len(members), outcomes)
	}
	if n := len(bw.f.review.calls); n != 0 {
		t.Errorf("om ran %d time(s); want 0", n)
	}
	m1, m2 := members[0].car.merged, members[1].car.merged
	if m1 == "" || m2 == "" || m1 == m2 {
		t.Fatalf("merged commits = %q, %q; want two distinct commits", m1, m2)
	}
	if p := bw.f.parents(m2); len(p) != 2 || p[0] != m1 || members[1].car.base != m1 {
		t.Errorf("second commit parents = %v, base = %s; want parent and base %s", p, members[1].car.base, m1)
	}
	if members[0].reviewed.verdict.Verdict != VerdictApprove || members[1].reviewed.verdict.Verdict != VerdictApprove {
		t.Errorf("verdicts = %q, %q; want the stored approve",
			members[0].reviewed.verdict.Verdict, members[1].reviewed.verdict.Verdict)
	}
	if got := bw.f.originMain(); got != bw.f.base {
		t.Errorf("origin/main moved to %s; want %s", got, bw.f.base)
	}
	bw.hasWorktree(t)
	bw.cleanupRemovesWorktree(t, cleanup)
}

// TestStackBatchLeaves: every leaving reason sets its work aside and the stack goes on.
func TestStackBatchLeaves(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		from     func(*batchWorld) string
		files    map[string]string
		seed     bool
		labels   []string
		conflict bool
		firstBad bool
		stale    bool
		edit     func(*batchWorld, Work)
		wantLine string
	}{
		{name: "risk path", files: map[string]string{"risky/x.txt": "x\n"},
			wantLine: "gt-two: batch: left for its own turn: it changes a risk path"},
		{name: "shared file", files: map[string]string{"g1.txt": "other\n"}, seed: true,
			wantLine: "gt-two: batch: left for its own turn: it changes g1.txt, which a stacked member changes"},
		{name: "no stored review", files: map[string]string{"u.txt": "u\n"},
			wantLine: "gt-two: batch: left for its own turn: no stored review exists (the ahead review has not started or not finished)"},
		{name: "no stored review first", files: map[string]string{"u.txt": "u\n"}, firstBad: true,
			wantLine: "gt-two: batch: left for its own turn: no stored review exists (the ahead review has not started or not finished)"},
		{name: "stored approve for another head", files: map[string]string{"o.txt": "o\n"}, stale: true,
			wantLine: "gt-two: batch: left for its own turn: its stored review does not fit this landing"},
		{name: "revert label", files: map[string]string{"r.txt": "r\n"}, seed: true, labels: []string{batchRevertLabel},
			wantLine: "gt-two: batch: left for its own turn: it is a revert"},
		{name: "later member conflict", from: func(bw *batchWorld) string { return bw.main0 },
			files: map[string]string{"b.txt": "theirs\n"}, seed: true,
			wantLine: "gt-two: batch: left for its own turn: it conflicts with the stack in b.txt (1 file(s))"},
		{name: "stored conflict", files: map[string]string{"s.txt": "s\n"}, conflict: true,
			wantLine: "gt-two: batch: left for its own turn: it has a stored conflict"},
		{name: "unreadable stored record", files: map[string]string{"un.txt": "un\n"},
			edit: func(bw *batchWorld, bad Work) {
				bw.store.readFile = func(path string) ([]byte, error) {
					if strings.Contains(path, bad.BeadID) {
						return nil, errors.New("record unreadable")
					}
					return os.ReadFile(path)
				}
			}},
		{name: "missing head author", files: map[string]string{"au.txt": "au\n"}, seed: true,
			edit: func(bw *batchWorld, bad Work) {
				bw.l.authorOf = func(w Work) (Identity, error) {
					if w.BeadID == bad.BeadID {
						return Identity{}, errors.New("no head author")
					}
					return Identity{Name: "Seat Opal", Email: "opal@gastown.local"}, nil
				}
			}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bw := newBatchWorld(t)
			first := bw.addWork(t, "gt-one", "polecat/one/gt-one+x1", bw.f.base, map[string]string{"g1.txt": "one\n"}, true)
			from := bw.f.base
			if tc.from != nil {
				from = tc.from(bw)
			}
			bad := bw.addWork(t, "gt-two", "polecat/two/gt-two+x1", from, tc.files, tc.seed, tc.labels...)
			if tc.stale {
				bw.storeOtherHead(t, bad)
			}
			if tc.conflict {
				rec := reuseAskRecord(bw.key(t, bad), bw.f.base, bw.l.now().Add(-time.Minute))
				rec.Outcome, rec.Verdict = aheadOutcomeConflict, Verdict{}
				if err := bw.store.Put(rec); err != nil {
					t.Fatal(err)
				}
			}
			last := bw.addWork(t, "gt-three", "polecat/three/gt-three+x1", bw.f.base, map[string]string{"g3.txt": "three\n"}, true)
			if tc.edit != nil {
				tc.edit(bw, bad)
			}
			works := []Work{first, bad, last}
			if tc.firstBad {
				works = []Work{bad, first, last}
			}
			before := bw.bead(t, bad.BeadID)
			var out strings.Builder
			bw.l.Out = &out
			members, outcomes, cleanup := bw.l.stackBatch(context.Background(), works)
			defer cleanup()
			if len(members) != 2 || members[0].car.w.BeadID != first.BeadID || members[1].car.w.BeadID != last.BeadID {
				t.Fatalf("members = %+v; want %s and %s", members, first.BeadID, last.BeadID)
			}
			if len(outcomes) != 1 || outcomes[0].Work.BeadID != bad.BeadID || !outcomes[0].Left ||
				outcomes[0].Err != nil || outcomes[0].Result.LandedCommit != "" {
				t.Fatalf("outcomes = %+v; want one Left outcome for %s", outcomes, bad.BeadID)
			}
			if tc.wantLine != "" {
				if !strings.Contains(out.String(), tc.wantLine) {
					t.Errorf("log = %q; want %q", out.String(), tc.wantLine)
				}
			} else if strings.Contains(out.String(), bad.BeadID+": batch: left for its own turn:") {
				t.Errorf("log = %q; want no left line for %s", out.String(), bad.BeadID)
			}
			if p := bw.f.parents(members[1].car.merged); len(p) == 0 || p[0] != members[0].car.merged {
				t.Errorf("last member parents = %v; want first parent %s", p, members[0].car.merged)
			}
			after := bw.bead(t, bad.BeadID)
			if after.Status != before.Status || !slices.Equal(after.Labels, before.Labels) || after.Notes != before.Notes {
				t.Errorf("left bead changed: status %s->%s labels %v->%v notes changed=%v",
					before.Status, after.Status, before.Labels, after.Labels, after.Notes != before.Notes)
			}
			if n := len(bw.f.review.calls); n != 0 {
				t.Errorf("om ran %d time(s); want 0", n)
			}
			if got := bw.f.originMain(); got != bw.f.base {
				t.Errorf("origin/main moved to %s; want %s", got, bw.f.base)
			}
		})
	}
}

// TestLandBatchUpToRiskPathLeavesIt: with room for two, a risk-path work first
// in the list is Left and the two works after it land together.
func TestLandBatchUpToRiskPathLeavesIt(t *testing.T) {
	t.Parallel()
	bw := newBatchWorld(t)
	bw.l.Candidate = &fakeCandidate{res: CandidateResult{State: CandidatePassed, Context: "ci / gate (push)"}}
	risky := bw.addWork(t, "gt-risk", "polecat/risk/gt-risk+x1", bw.f.base, map[string]string{"risky/x.txt": "x\n"}, false)
	two := bw.addWork(t, "gt-two", "polecat/two/gt-two+x1", bw.f.base, map[string]string{"g2.txt": "two\n"}, true)
	three := bw.addWork(t, "gt-three", "polecat/three/gt-three+x1", bw.f.base, map[string]string{"g3.txt": "three\n"}, true)
	out, err := bw.l.LandBatchUpTo(context.Background(), []Work{risky, two, three}, 2)
	if err != nil || len(out) != 3 || !out[0].Left || out[0].Work.BeadID != "gt-risk" {
		t.Fatalf("LandBatchUpTo = %+v, %v; want gt-risk Left and no error", out, err)
	}
	batch := []string{"gt-two", "gt-three"}
	for _, o := range out[1:] {
		if o.Left || o.Err != nil || o.Result.LandedCommit == "" || !slices.Equal(o.Result.BatchBeads, batch) {
			t.Errorf("outcome %s = %+v; want a landed member of %v", o.Work.BeadID, o, batch)
		}
	}
	if len(bw.f.merger.calls) != 1 || bw.f.merger.calls[0].Work.BeadID != "gt-three" || bw.f.merger.calls[0].Head != out[2].Result.LandedCommit {
		t.Errorf("merges = %+v; want one merge of gt-three at %s", bw.f.merger.calls, out[2].Result.LandedCommit)
	}
}

// TestLandBatchUpToStopsAtMaxStack: with room for two and three eligible works,
// the third is Left with no merge of its head and no log line naming it.
func TestLandBatchUpToStopsAtMaxStack(t *testing.T) {
	t.Parallel()
	bw := newBatchWorld(t)
	cand := &fakeCandidate{res: CandidateResult{State: CandidatePassed, Context: "ci / gate (push)"}}
	bw.l.Candidate = cand
	w1, w2 := addTwoWorks(t, bw)
	w3 := bw.addWork(t, "gt-three", "polecat/three/gt-three+x1", bw.f.base, map[string]string{"g3.txt": "three\n"}, true)
	var log strings.Builder
	bw.l.Out = &log
	out, err := bw.l.LandBatchUpTo(context.Background(), []Work{w1, w2, w3}, 2)
	if err != nil || len(out) != 3 || out[0].Left || out[1].Left || !out[2].Left || out[2].Err != nil || out[2].Result.LandedCommit != "" {
		t.Fatalf("LandBatchUpTo = %+v, %v; want gt-one and gt-two landed and gt-three Left", out, err)
	}
	if len(cand.calls) != 1 || cand.calls[0].BeadID != "gt-two" || len(bw.f.merger.calls) != 1 || bw.f.merger.calls[0].Work.BeadID != "gt-two" || bw.f.merger.calls[0].Head != out[1].Result.LandedCommit {
		t.Errorf("gate calls = %+v, merges = %+v; want one of each at gt-two's top %s", cand.calls, bw.f.merger.calls, out[1].Result.LandedCommit)
	}
	if strings.Contains(log.String(), "gt-three") {
		t.Errorf("log = %q; want no line naming gt-three", log.String())
	}
}

// TestStackBatchNoStoredReason: the reason names the store answer that leaves a work.
func TestStackBatchNoStoredReason(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		edit func(*batchWorld)
		want string
	}{
		{name: "no store", edit: func(bw *batchWorld) { bw.l.Ahead = nil }, want: noStoredReviewAbsent},
		{name: "record cannot be read", want: "its stored review cannot be read", edit: func(bw *batchWorld) {
			bw.store.readFile = func(string) ([]byte, error) { return nil, errors.New("record unreadable") }
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bw := newBatchWorld(t)
			w := bw.addWork(t, "gt-two", "polecat/two/gt-two+x1", bw.f.base, map[string]string{"u.txt": "u\n"}, false)
			tc.edit(bw)
			if got := bw.l.noStoredReviewReason(w); got != tc.want {
				t.Errorf("reason = %q; want %q", got, tc.want)
			}
		})
	}
}

// TestStackBatchCleanupRemovesWorktreeOnError: an error outcome still cleans up.
func TestStackBatchCleanupRemovesWorktreeOnError(t *testing.T) {
	t.Parallel()
	bw := newBatchWorld(t)
	first := bw.addWork(t, "gt-one", "polecat/one/gt-one+x1", bw.f.base, map[string]string{"g1.txt": "one\n"}, true)
	missing := Work{BeadID: "gt-missing", Rig: "gastown", Branch: "polecat/x/gt-missing+x1", Head: bw.f.base, Target: "main"}
	members, outcomes, cleanup := bw.l.stackBatch(context.Background(), []Work{first, missing})
	if len(members) != 1 || len(outcomes) != 1 || outcomes[0].Err == nil || outcomes[0].Left {
		t.Fatalf("members = %d, outcomes = %+v; want one member and one error outcome", len(members), outcomes)
	}
	bw.hasWorktree(t)
	bw.cleanupRemovesWorktree(t, cleanup)
}

// TestStackBatchFirstWorkRejected: a rejected first work leaves a fresh
// worktree for the next two works, which stack from the target tip.
func TestStackBatchFirstWorkRejected(t *testing.T) {
	t.Parallel()
	bw := newBatchWorld(t)
	bad := bw.addWork(t, "gt-one", "polecat/one/gt-one+x1", bw.f.base, map[string]string{"g1.txt": "one\n"}, false)
	bw.storeRejection(t, bad)
	w2 := bw.addWork(t, "gt-two", "polecat/two/gt-two+x1", bw.f.base, map[string]string{"g2.txt": "two\n"}, true)
	w3 := bw.addWork(t, "gt-three", "polecat/three/gt-three+x1", bw.f.base, map[string]string{"g3.txt": "three\n"}, true)
	members, outcomes, cleanup := bw.l.stackBatch(context.Background(), []Work{bad, w2, w3})
	defer cleanup()
	if len(members) != 2 || members[0].car.w.BeadID != w2.BeadID || members[1].car.w.BeadID != w3.BeadID {
		t.Fatalf("members = %d; want the two good works stacked", len(members))
	}
	var rej *Rejection
	if len(outcomes) != 1 || outcomes[0].Work.BeadID != bad.BeadID || outcomes[0].Left ||
		!errors.As(outcomes[0].Err, &rej) || rej.Kind != RejectReview {
		t.Fatalf("outcomes = %+v; want one review rejection for %s", outcomes, bad.BeadID)
	}
	if p := bw.f.parents(members[0].car.merged); len(p) != 2 || p[0] != bw.f.base {
		t.Errorf("first member parents = %v; want first parent %s", p, bw.f.base)
	}
	if p := bw.f.parents(members[1].car.merged); len(p) != 2 || p[0] != members[0].car.merged {
		t.Errorf("second member parents = %v; want first parent %s", p, members[0].car.merged)
	}
	if n := len(bw.f.review.calls); n != 0 {
		t.Errorf("om ran %d time(s); want 0", n)
	}
}

// TestStackBatchStoredRequestChangesRejects: a stored rejection rejects its bead only.
func TestStackBatchStoredRequestChangesRejects(t *testing.T) {
	t.Parallel()
	bw := newBatchWorld(t)
	first := bw.addWork(t, "gt-one", "polecat/one/gt-one+x1", bw.f.base, map[string]string{"g1.txt": "one\n"}, true)
	bad := bw.addWork(t, "gt-two", "polecat/two/gt-two+x1", bw.f.base, map[string]string{"g2.txt": "two\n"}, false)
	bw.storeRejection(t, bad)
	last := bw.addWork(t, "gt-three", "polecat/three/gt-three+x1", bw.f.base, map[string]string{"g3.txt": "three\n"}, true)
	members, outcomes, cleanup := bw.l.stackBatch(context.Background(), []Work{first, bad, last})
	defer cleanup()
	if len(members) != 2 || members[0].car.w.BeadID != first.BeadID || members[1].car.w.BeadID != last.BeadID {
		t.Fatalf("members = %d; want first and last stacked", len(members))
	}
	if len(outcomes) != 1 || outcomes[0].Work.BeadID != bad.BeadID || outcomes[0].Left {
		t.Fatalf("outcomes = %+v; want one rejected outcome for %s", outcomes, bad.BeadID)
	}
	var rej *Rejection
	if !errors.As(outcomes[0].Err, &rej) || rej.Kind != RejectReview || !rej.Rework {
		t.Fatalf("outcome error = %T %v; want a rework review rejection", outcomes[0].Err, outcomes[0].Err)
	}
	b := bw.bead(t, bad.BeadID)
	if b.Status != "open" || b.Assignee != "" || !beads.HasLabel(b, LabelRework) || beads.HasLabel(b, LabelReadyToLand) ||
		!strings.Contains(b.Notes, MergeRejectionNoteMarker) {
		t.Errorf("rejected bead: status=%s assignee=%q labels=%v notes=%q", b.Status, b.Assignee, b.Labels, b.Notes)
	}
	if n := len(bw.f.review.calls); n != 0 {
		t.Errorf("om ran %d time(s); want 0", n)
	}
}

// batchFailRepo makes the stack's path read or ResetHard fail, or PatchID fail
// for a base other than okBase, or a merge of failHead fail with git's text and
// no conflicting files; when merged is set it records each merge ref.
type batchFailRepo struct {
	Repo
	failDiff  bool
	failReset bool
	okBase    string
	failHead  string
	merged    *[]string
}

// mergeFault is the error a merge of head returns when failHead names it.
func (r batchFailRepo) mergeFault(head string) error {
	if r.failHead != "" && head == r.failHead {
		return errors.New("git merge: refusing unrelated histories 7f3a9c")
	}
	return nil
}

func (r batchFailRepo) DiffNameOnly(base, head string) ([]string, error) {
	if r.failDiff {
		return nil, errors.New("git diff: bad revision")
	}
	return r.Repo.DiffNameOnly(base, head)
}
func (r batchFailRepo) ResetHard(ref string) error {
	if r.failReset {
		return errors.New("git reset: failed")
	}
	return r.Repo.ResetHard(ref)
}
func (r batchFailRepo) MergeNoFF(branch, message string) error {
	if r.merged != nil {
		*r.merged = append(*r.merged, branch)
	}
	if err := r.mergeFault(branch); err != nil {
		return err
	}
	return r.Repo.MergeNoFF(branch, message)
}
func (r batchFailRepo) MergeSquash(branch, message string) error {
	if r.merged != nil {
		*r.merged = append(*r.merged, branch)
	}
	if err := r.mergeFault(branch); err != nil {
		return err
	}
	return r.Repo.MergeSquash(branch, message)
}
func (r batchFailRepo) PatchID(base, head string) (string, error) {
	if r.okBase != "" && base != r.okBase {
		return "", errors.New("git patch-id failed")
	}
	return r.Repo.PatchID(base, head)
}

// TestStackBatchWorkErrors: a failed path read or patch-id is an error outcome.
func TestStackBatchWorkErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		second bool
		wrap   func(*batchWorld)
	}{
		{name: "branch paths unreadable", wrap: func(bw *batchWorld) {
			base := bw.l.openRepo
			bw.l.openRepo = func(dir string) Repo { return batchFailRepo{Repo: base(dir), failDiff: true} }
		}},
		{name: "later member patch-id fails", second: true, wrap: func(bw *batchWorld) {
			base := bw.l.openRepo
			bw.l.openRepo = func(dir string) Repo { return batchFailRepo{Repo: base(dir), okBase: bw.f.base} }
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bw := newBatchWorld(t)
			works := []Work{bw.addWork(t, "gt-one", "polecat/one/gt-one+x1", bw.f.base, map[string]string{"g1.txt": "one\n"}, true)}
			wantMembers, wantStage := 0, "batch paths"
			if tc.second {
				works = append(works, bw.addWork(t, "gt-two", "polecat/two/gt-two+x1", bw.f.base, map[string]string{"g2.txt": "two\n"}, true))
				wantMembers, wantStage = 1, "patch-id"
			}
			tc.wrap(bw)
			members, outcomes, cleanup := bw.l.stackBatch(context.Background(), works)
			if len(members) != wantMembers || len(outcomes) != 1 || outcomes[0].Left {
				t.Fatalf("members = %d, outcomes = %+v; want %d members and one error outcome", len(members), outcomes, wantMembers)
			}
			var infra *InfraError
			if !errors.As(outcomes[0].Err, &infra) || infra.Stage != wantStage {
				t.Fatalf("outcome error = %v; want an *InfraError at stage %q", outcomes[0].Err, wantStage)
			}
			bw.cleanupRemovesWorktree(t, cleanup)
		})
	}
}

// TestStackBatchMergeFaultIsNotAConflict: a later member whose merge fails with
// no conflicting files is left naming the merge stage, and the error's text stays out of the log.
func TestStackBatchMergeFaultIsNotAConflict(t *testing.T) {
	t.Parallel()
	bw := newBatchWorld(t)
	first := bw.addWork(t, "gt-one", "polecat/one/gt-one+x1", bw.f.base, map[string]string{"g1.txt": "one\n"}, true)
	later := bw.addWork(t, "gt-two", "polecat/two/gt-two+x1", bw.f.base, map[string]string{"g2.txt": "two\n"}, true)
	base := bw.l.openRepo
	bw.l.openRepo = func(dir string) Repo { return batchFailRepo{Repo: base(dir), failHead: later.Head} }
	var out strings.Builder
	bw.l.Out = &out
	members, outcomes, cleanup := bw.l.stackBatch(context.Background(), []Work{first, later})
	defer cleanup()
	if len(members) != 1 || len(outcomes) != 1 || outcomes[0].Work.BeadID != later.BeadID ||
		!outcomes[0].Left || outcomes[0].Err != nil {
		t.Fatalf("members = %d, outcomes = %+v; want one member and %s Left", len(members), outcomes, later.BeadID)
	}
	if want := "gt-two: batch: left for its own turn: it could not be merged onto the stack: the merge step failed"; !strings.Contains(out.String(), want) {
		t.Errorf("log = %q; want %q", out.String(), want)
	}
	if strings.Contains(out.String(), "7f3a9c") {
		t.Errorf("log = %q; want the merge error's text kept out", out.String())
	}
}

// TestStackBatchResetFailureEndsTheStack: a failed reset after a member stacked
// leaves every later work left, and with no member stacked the stack goes on.
func TestStackBatchResetFailureEndsTheStack(t *testing.T) {
	t.Parallel()
	failReset := func(bw *batchWorld) *[]string {
		base := bw.l.openRepo
		merged := &[]string{}
		bw.l.openRepo = func(dir string) Repo {
			return batchFailRepo{Repo: base(dir), failReset: true, merged: merged}
		}
		return merged
	}
	t.Run("after a stacked member", func(t *testing.T) {
		t.Parallel()
		bw := newBatchWorld(t)
		merged := failReset(bw)
		g1 := bw.addWork(t, "gt-one", "polecat/one/gt-one+x1", bw.f.base, map[string]string{"g1.txt": "one\n"}, true)
		unrev := bw.addWork(t, "gt-two", "polecat/two/gt-two+x1", bw.f.base, map[string]string{"g2.txt": "two\n"}, false)
		g2 := bw.addWork(t, "gt-three", "polecat/three/gt-three+x1", bw.f.base, map[string]string{"g3.txt": "three\n"}, true)
		var out strings.Builder
		bw.l.Out = &out
		members, outcomes, cleanup := bw.l.stackBatch(context.Background(), []Work{g1, unrev, g2})
		defer cleanup()
		if len(members) != 1 || members[0].car.w.BeadID != g1.BeadID {
			t.Fatalf("members = %d; want only %s stacked", len(members), g1.BeadID)
		}
		if len(outcomes) != 2 || outcomes[0].Work.BeadID != unrev.BeadID || outcomes[1].Work.BeadID != g2.BeadID {
			t.Fatalf("outcomes = %+v; want left outcomes for %s and %s", outcomes, unrev.BeadID, g2.BeadID)
		}
		if want := "gt-three: batch: left for its own turn: an earlier worktree reset failed"; !strings.Contains(out.String(), want) {
			t.Errorf("log = %q; want %q", out.String(), want)
		}
		for _, o := range outcomes {
			if !o.Left || o.Err != nil {
				t.Errorf("outcome %s: Left=%v Err=%v; want Left with no error", o.Work.BeadID, o.Left, o.Err)
			}
		}
		if !slices.Contains(*merged, unrev.Head) {
			t.Errorf("merged = %v; want the unreviewed work's head %s merged", *merged, unrev.Head)
		}
		if slices.Contains(*merged, g2.Head) {
			t.Errorf("merged = %v; want no merge of %s after the failed reset", *merged, g2.Head)
		}
	})
	t.Run("with no member stacked", func(t *testing.T) {
		t.Parallel()
		bw := newBatchWorld(t)
		failReset(bw)
		unrev := bw.addWork(t, "gt-one", "polecat/one/gt-one+x1", bw.f.base, map[string]string{"g1.txt": "one\n"}, false)
		g1 := bw.addWork(t, "gt-two", "polecat/two/gt-two+x1", bw.f.base, map[string]string{"g2.txt": "two\n"}, true)
		g2 := bw.addWork(t, "gt-three", "polecat/three/gt-three+x1", bw.f.base, map[string]string{"g3.txt": "three\n"}, true)
		var out strings.Builder
		bw.l.Out = &out
		members, outcomes, cleanup := bw.l.stackBatch(context.Background(), []Work{unrev, g1, g2})
		defer cleanup()
		if len(outcomes) != 1 || outcomes[0].Work.BeadID != unrev.BeadID || !outcomes[0].Left || outcomes[0].Err != nil {
			t.Fatalf("outcomes = %+v; want one Left outcome for %s", outcomes, unrev.BeadID)
		}
		if !strings.Contains(out.String(), "gt-one: batch: the worktree could not be reset (git reset: failed)") {
			t.Errorf("log does not record the failed reset of %s in the no-member case", unrev.BeadID)
		}
		if len(members) != 2 || members[0].car.w.BeadID != g1.BeadID || members[1].car.w.BeadID != g2.BeadID {
			t.Fatalf("members = %d; want %s then %s stacked", len(members), g1.BeadID, g2.BeadID)
		}
		if members[0].car.base != bw.f.base {
			t.Errorf("first member base = %s; want %s", members[0].car.base, bw.f.base)
		}
		if p := bw.f.parents(members[1].car.merged); len(p) == 0 || p[0] != members[0].car.merged {
			t.Errorf("last member parents = %v; want first parent %s", p, members[0].car.merged)
		}
	})
}

// TestReuseOnlyStoredRejectionWritesItsRecords: a stored rejection, and a
// stored approve whose major finding rejects it, met while stacking write
// their records and are refused; only a passing reuse defers them.
func TestReuseOnlyStoredRejectionWritesItsRecords(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		verdict Verdict
	}{
		{name: "stored request_changes", verdict: storedOnlyRejection()},
		{name: "stored approve with a major finding", verdict: Verdict{Verdict: VerdictApprove, Score: 0.9,
			Findings: []Finding{{ID: "abc123", Severity: "major", Path: "b.txt", Line: 1, Title: "wrong"}}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, l, store, _ := reuseLandSetup(t)
			reviews := reviewsFileIn(t)
			l.Reviews, l.RoundsDir = reviews, t.TempDir()
			// The key digests the rounds ledger, so it is computed with the dir set.
			rec := reuseAskRecord(reuseLandKey(t, f, l, f.git.Open(f.origin)), f.base, l.now().Add(-time.Minute))
			rec.Verdict = tc.verdict
			storedOnlyPut(t, store, rec)
			p, _, err := l.precheckCar(context.Background(), f.work)
			if p == nil {
				t.Fatalf("precheckCar: %v", err)
			}
			c, cleanup, _, err := l.mergeCar(context.Background(), p.g, p.issue, f.work, p.base, p.storedConflict, 0)
			if c == nil {
				t.Fatalf("mergeCar: %v", err)
			}
			defer cleanup()
			c.reuseOnly = true
			c.w.CandidateBranch, c.w.CandidateHead = c.w.Candidate(), c.merged
			_, err = l.reviewCar(WithLandingID(context.Background(), c.landingID), c)
			var rej *Rejection
			if !errors.As(err, &rej) || rej.Kind != RejectReview || !rej.Rework {
				t.Fatalf("reviewCar error = %v; want a rework review rejection", err)
			}
			if lines, rounds, verdicts := reviewRecordCounts(t, f, reviews, l.RoundsDir, f.work.BeadID); lines != 1 || rounds != 1 || verdicts != 1 {
				t.Errorf("records = %d line(s), %d round(s), %d comment(s); want one of each", lines, rounds, verdicts)
			}
		})
	}
}

// TestReuseOnlyReviewStagesTheStoredVerdictOnly: reuseOnly runs no om, keeps the record.
func TestReuseOnlyReviewStagesTheStoredVerdictOnly(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		seed       bool
		edit       func(*AheadRecord)
		unreadable bool
		wantHit    bool
	}{
		{name: "reusable approve", seed: true, wantHit: true},
		{name: "another head", seed: true, edit: func(rec *AheadRecord) { rec.Head = strings.Repeat("cd", 20) }},
		{name: "no record"},
		{name: "unreadable record", seed: true, unreadable: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, l, store, key := reuseLandSetup(t)
			rec := reuseAskRecord(key, f.base, l.now().Add(-time.Minute))
			if tc.edit != nil {
				tc.edit(&rec)
			}
			if tc.seed {
				storedOnlyPut(t, store, rec)
			}
			if tc.unreadable {
				l.Ahead.readFile = func(string) ([]byte, error) { return nil, errors.New("record unreadable") }
			}
			p, _, err := l.precheckCar(context.Background(), f.work)
			if p == nil {
				t.Fatalf("precheckCar: %v", err)
			}
			c, cleanup, _, err := l.mergeCar(context.Background(), p.g, p.issue, f.work, p.base, p.storedConflict, 0)
			if c == nil {
				t.Fatalf("mergeCar: %v", err)
			}
			defer cleanup()
			c.reuseOnly = true
			rv, err := l.reviewCar(WithLandingID(context.Background(), c.landingID), c)
			if tc.wantHit {
				if err != nil || rv.verdict.Verdict != VerdictApprove {
					t.Fatalf("reviewCar = %q, %v; want the reused approve", rv.verdict.Verdict, err)
				}
			} else if !errors.Is(err, ErrNoStoredVerdict) {
				t.Fatalf("reviewCar = %v; want ErrNoStoredVerdict", err)
			}
			if n := len(f.review.calls); n != 0 {
				t.Errorf("om ran %d time(s) with reuseOnly; want 0", n)
			}
			if tc.seed {
				l.Ahead.readFile = nil
				if !storedOnlyHasRecord(t, f) {
					t.Error("the stored record was deleted; reuseOnly consumes nothing")
				}
			}
		})
	}
}
