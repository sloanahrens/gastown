package land

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
)

// readBackFailsRepo fails only the post-merge read-back, so the target has
// already moved when the batch asks where its merge is.
type readBackFailsRepo struct{ Repo }

func (r readBackFailsRepo) VerifyPushedCommitReachableFromPushTarget(remote, branch, commit string) error {
	return errors.New("git fetch: read-back failed")
}

// TestLandBatchReadBackThenLand: a batch whose merge succeeded but whose
// read-back failed names the read-back error on every member, records nothing,
// and a later Land of each finishes it from the target with one record, its own
// merge commit, no further merge and no rejection.
func TestLandBatchReadBackThenLand(t *testing.T) {
	t.Parallel()
	bw := newBatchWorld(t)
	bw.l.Candidate = &fakeCandidate{res: CandidateResult{State: CandidatePassed, Context: "ci / gate (push)"}}
	w1, w2 := addTwoWorks(t, bw)
	bw.f.merger.fn = func(req MergeRequest) error {
		bw.f.setMain(req.Head)
		return nil
	}
	open := bw.l.openRepo
	bw.l.openRepo = func(dir string) Repo { return readBackFailsRepo{Repo: open(dir)} }

	out, err := bw.l.LandBatch(context.Background(), []Work{w1, w2})
	var infra *InfraError
	if !errors.As(err, &infra) || infra.Stage != "read-back" || !errors.Is(err, ErrReadBack) {
		t.Fatalf("LandBatch = %v; want the read-back *InfraError", err)
	}
	if len(out) != 2 || out[0].Work.BeadID != w1.BeadID || out[1].Work.BeadID != w2.BeadID {
		t.Fatalf("outcomes = %+v; want one per member in order", out)
	}
	for _, o := range out {
		if o.Left || o.Result.LandedCommit != "" || o.Err != err {
			t.Errorf("outcome %s = %+v; want the read-back error and nothing landed", o.Work.BeadID, o)
		}
		b := bw.bead(t, o.Work.BeadID)
		if b.Status != "hooked" || !beads.HasLabel(b, LabelReadyToLand) || strings.Contains(b.Notes, LandingNoteMarker) {
			t.Errorf("bead %s changed on a failed read-back: status=%s labels=%v", o.Work.BeadID, b.Status, b.Labels)
		}
	}
	top := bw.f.merger.calls[0].Head
	if got := bw.f.originMain(); got != top || len(bw.f.landingLines()) != 0 {
		t.Fatalf("main = %s, landings = %q; want %s and no record", got, bw.f.landingLines(), top)
	}
	m1 := bw.f.parents(top)[0]
	want := map[string]string{w1.BeadID: m1, w2.BeadID: top}
	msgs, err := bw.f.git.Open(bw.f.origin).CommitMessages(bw.f.base, top)
	if err != nil {
		t.Fatalf("CommitMessages: %v", err)
	}
	wantTop := fmt.Sprintf("land: %s (%s) onto %s (%s)\n\nWork: %s\nBatch-Below: %s", w2.Branch, shortSHA(w2.Head), w2.Target, shortSHA(m1), w2.BeadID, w1.BeadID)
	for _, m := range msgs {
		if (m.SHA == top && m.Message != wantTop) || (m.SHA == m1 && strings.Contains(m.Message, "Batch-Below:")) {
			t.Errorf("merge message %s = %q; want top %q and no Batch-Below on the first member", shortSHA(m.SHA), m.Message, wantTop)
		}
	}
	wantBatch := map[string][]string{w1.BeadID: nil, w2.BeadID: {w1.BeadID, w2.BeadID}}

	bw.l.openRepo = open
	for _, w := range []Work{w1, w2} {
		res, err := bw.l.Land(context.Background(), w)
		if err != nil {
			t.Fatalf("Land(%s) = %v; want the landing finished from the target", w.BeadID, err)
		}
		if res.LandedCommit != want[w.BeadID] || !slices.Equal(res.BatchBeads, wantBatch[w.BeadID]) {
			t.Errorf("Land(%s) landed %s, batch %v; want its own merge commit %s and batch %v", w.BeadID, res.LandedCommit, res.BatchBeads, want[w.BeadID], wantBatch[w.BeadID])
		}
		b := bw.bead(t, w.BeadID)
		if b.Status != "closed" || strings.Count(b.Notes, LandingNoteMarker) != 1 || RejectionBlocks(b.Notes) != 0 ||
			beads.HasLabel(b, LabelNeedsOverseer) || beads.HasLabel(b, LabelRework) {
			t.Errorf("bead %s after Land: status=%s labels=%v notes=%q; want one closed, unrejected record", w.BeadID, b.Status, b.Labels, b.Notes)
		}
	}
	lines := bw.f.landingLines()
	if len(lines) != 2 {
		t.Fatalf("landings file holds %d records; want one per member", len(lines))
	}
	for _, line := range lines {
		var rec LandingRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("decoding landing record: %v", err)
		}
		if rec.LandedCommit != want[rec.BeadID] || !slices.Equal(rec.BatchBeads, wantBatch[rec.BeadID]) {
			t.Errorf("record for %s names %s, batch %v; want %s and %v", rec.BeadID, rec.LandedCommit, rec.BatchBeads, want[rec.BeadID], wantBatch[rec.BeadID])
		}
	}
	if len(bw.f.merger.calls) != 1 || bw.f.originMain() != top {
		t.Errorf("merges = %d, main = %s; want no merge past the batch and main at %s", len(bw.f.merger.calls), bw.f.originMain(), top)
	}
}

// TestLandBatchForgedStatusRejectsTheTop: a forged status at the merge rejects
// the top member for a person and leaves the other members Left and untouched.
func TestLandBatchForgedStatusRejectsTheTop(t *testing.T) {
	t.Parallel()
	bw := newBatchWorld(t)
	cand := &fakeCandidate{res: CandidateResult{State: CandidatePassed, Context: "ci / gate (push)"}}
	bw.l.Candidate = cand
	w1, w2 := addTwoWorks(t, bw)
	const reason = `the ci / gate (push) status on the candidate abc1234 was posted by user "mallory"`
	bw.f.merger.fn = func(MergeRequest) error { return &ForgedStatusError{Reason: reason} }
	before := bw.bead(t, w1.BeadID)

	out, err := bw.l.LandBatch(context.Background(), []Work{w1, w2})
	var rej *Rejection
	if !errors.As(err, &rej) || rej.Kind != RejectForgedStatus || rej.Rework || rej.Reason != reason || rej.RecordErr != nil {
		t.Fatalf("LandBatch = %T %v; want a forged-status rejection of the top", err, err)
	}
	if len(out) != 2 || out[0].Work.BeadID != w1.BeadID || out[1].Work.BeadID != w2.BeadID {
		t.Fatalf("outcomes = %+v; want one per work in order", out)
	}
	if out[1].Left || out[1].Err != err || out[1].Result.LandedCommit != "" {
		t.Errorf("top outcome = %+v; want the rejection error and nothing landed", out[1])
	}
	if !out[0].Left || out[0].Err != nil || out[0].Result.LandedCommit != "" {
		t.Errorf("other outcome = %+v; want Left with nothing written", out[0])
	}
	if after := bw.bead(t, w1.BeadID); after.Status != before.Status || !slices.Equal(after.Labels, before.Labels) || after.Notes != before.Notes {
		t.Errorf("%s changed: status %s->%s labels %v->%v", w1.BeadID, before.Status, after.Status, before.Labels, after.Labels)
	}
	if b := bw.bead(t, w2.BeadID); b.Status != "open" || b.Assignee != "" || !beads.HasLabel(b, LabelNeedsOverseer) ||
		beads.HasLabel(b, LabelRework) || beads.HasLabel(b, LabelReadyToLand) || RejectionBlocks(b.Notes) != 1 ||
		!strings.Contains(b.Notes, "forged_status") {
		t.Errorf("%s after rejection: status=%s assignee=%q labels=%v notes=%q; want one forged-status rejection for a person",
			w2.BeadID, b.Status, b.Assignee, b.Labels, b.Notes)
	}
	if got := bw.f.originMain(); got != bw.f.base || len(bw.f.landingLines()) != 0 {
		t.Errorf("main = %s, landings = %q; want %s and no record", got, bw.f.landingLines(), bw.f.base)
	}
	if len(cand.discarded) != 1 || len(bw.f.merger.calls) != 1 {
		t.Errorf("discarded = %v, merges = %d; want the candidate discarded once after one merge attempt", cand.discarded, len(bw.f.merger.calls))
	}
}

// TestLandBatchReadBackSingleLanding: a branch commit's Batch-Below gives a
// recovered single landing no member list, and a failed read records nothing.
func TestLandBatchReadBackSingleLanding(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		message  string
		mergeMsg string
		failLog  bool
		want     []string
	}{
		{name: "branch commit carrying Batch-Below", message: "feat: gt-one\n\nBatch-Below: gt-other"},
		{name: "merge commit with empty Batch-Below", message: "feat: gt-one", mergeMsg: "Batch-Below: \t", want: []string{"gt-one"}},
		{name: "merge message read fails", message: "feat: gt-one", failLog: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bw := newBatchWorld(t)
			bw.l.Candidate = &fakeCandidate{res: CandidateResult{State: CandidatePassed, Context: "ci / gate (push)"}}
			w := bw.addWork(t, "gt-one", "polecat/one/gt-one+x1", bw.f.base, map[string]string{"g1.txt": "one\n"}, false)
			w.Head = bw.f.git.Commit(t, bw.f.origin, w.Branch, tc.message, map[string]string{"g2.txt": "two\n"})
			if err := bw.store.Put(reuseAskRecord(bw.key(t, w), bw.f.base, bw.l.now().Add(-time.Minute))); err != nil {
				t.Fatal(err)
			}
			bw.f.merger.fn = func(req MergeRequest) error {
				bw.f.setMain(req.Head)
				return errors.New("the pass ended after the merge, before the record")
			}
			if _, err := bw.l.Land(context.Background(), w); err == nil {
				t.Fatal("the first pass returned a landing it never recorded")
			}
			bw.f.merger.fn = nil
			if tc.mergeMsg != "" {
				bw.f.git.SetRef(t, bw.f.origin, "refs/heads/main", bw.f.base)
				bw.f.git.Commit(t, bw.f.origin, "main",
					landMergeMarker(w)+shortSHA(w.Head)+")\n\nWork: "+w.BeadID+"\n"+tc.mergeMsg,
					map[string]string{"g1.txt": "one\n", "g2.txt": "two\n"})
			}
			if tc.failLog {
				open := bw.l.openRepo
				bw.l.openRepo = func(dir string) Repo { return unreadableRange{Repo: open(dir), err: errors.New("git log failed")} }
			}
			res, err := bw.l.Land(context.Background(), w)
			if tc.failLog {
				var infra *InfraError
				if !errors.As(err, &infra) || infra.Stage != "read the landing's message" || res.LandedCommit != "" || len(bw.f.landingLines()) != 0 || bw.bead(t, w.BeadID).Status == "closed" {
					t.Fatalf("Land = %+v, %T %v, landings=%q; want an *InfraError at the message read and no record", res, err, err, bw.f.landingLines())
				}
				return
			}
			lines := bw.f.landingLines()
			if err != nil || !slices.Equal(res.BatchBeads, tc.want) || len(lines) != 1 {
				t.Fatalf("Land = %+v, %v, landings=%q; want batch %v and one recovered record", res, err, lines, tc.want)
			}
			var rec LandingRecord
			if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
				t.Fatalf("decoding record: %v", err)
			}
			if !slices.Equal(rec.BatchBeads, tc.want) {
				t.Errorf("record BatchBeads = %v; want %v", rec.BatchBeads, tc.want)
			}
		})
	}
}
