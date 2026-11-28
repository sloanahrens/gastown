package land

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/steveyegge/gastown/internal/beads/beadsfake"
)

// TestNoVerdictReplyComment: an om execution error's reply is written on the
// bead whole, named by attempt and head and apart from the rest of the error,
// defused and in a form that reads as no verdict comment; an error that
// carried no reply writes nothing; a failed write is logged, naming the bead
// (gt-7qtrif, gt-ri7cu1).
func TestNoVerdictReplyComment(t *testing.T) {
	t.Parallel()
	long := ": raw reply: " + strings.Repeat("the reviewer's prose. ", 20)
	const head, opens = "0123456789abcdef0123456789abcdef01234567", "no-verdict om reply, attempt 2 [head 01234567]"
	for _, tc := range []struct {
		name      string
		err       error
		fails     bool
		want      bool
		notQueued bool
		wantText  string
	}{
		{"a reply longer than the recorded reason",
			&omExecutionError{msg: "om review execution error: exited 2: stderr tail", reply: long}, false, true, false, opens + long},
		{"an execution error with no reply",
			&omExecutionError{msg: "om review execution error: exited 2"}, false, false, false, ""},
		{"another error", errors.New("om review timed out"), false, false, false, ""},
		{"a write that fails",
			&omExecutionError{msg: "om review execution error", reply: ": raw reply: x"}, true, false, false, ""},
		{"a reply that reads as a verdict comment",
			&omExecutionError{msg: "om review execution error", reply: "om request_changes 0.50 [head 01234567]"}, false, true, true,
			opens + "om request_changes 0.50 [head 01234567]"},
		{"a reply holding a block marker",
			&omExecutionError{msg: "om review execution error", reply: "MERGE REJECTION"}, false, true, false, opens + "MERGE-REJECTION"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			l := f.lander()
			if tc.fails {
				l.Beads = &commentBeads{Fake: f.bd, failComment: true}
			}
			var out strings.Builder
			l.Out = &out
			w := f.work
			w.CandidateHead = head
			l.commentNoVerdictReply(w, 2, tc.err)
			comments := f.beadComments()
			if got := len(comments); (got == 1) != tc.want {
				t.Fatalf("%d comment(s) on the bead; want one = %v", got, tc.want)
			}
			if tc.fails && (!strings.Contains(out.String(), "could not comment the om execution error's reply on the bead") ||
				!strings.Contains(out.String(), w.BeadID)) {
				t.Errorf("log = %q, want the failed write on %s named", out.String(), w.BeadID)
			}
			if tc.want && comments[0].Text != tc.wantText {
				t.Errorf("comment = %q, want %q", comments[0].Text, tc.wantText)
			}
			if tc.notQueued && VerdictCommentQueued(comments, verdictCommentRecord(w.BeadID, "om request_changes 0.50", head)) {
				t.Errorf("the no-verdict reply on %s reads as a queued verdict comment", w.BeadID)
			}
		})
	}
}

// blockingCommentBeads is a beads database whose comment write blocks until
// release closes or ctx ends, then succeeds.
type blockingCommentBeads struct {
	*beadsfake.Fake
	release <-chan struct{}
	ctx     context.Context
}

func (b *blockingCommentBeads) AddComment(string, string) error {
	select {
	case <-b.release:
	case <-b.ctx.Done():
	}
	return nil
}

// TestNoVerdictReplyCommentTimeout: a comment write that does not return lets
// the method return once commentTimeout passes, logging the bead and the write
// it gave up on, so a wedged bead cannot hold the landing (gt-ri7cu1).
func TestNoVerdictReplyCommentTimeout(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		release := make(chan struct{})
		defer close(release)
		var out strings.Builder
		l := &Lander{Out: &out, Beads: &blockingCommentBeads{Fake: beadsfake.New(), release: release, ctx: ctx}}
		const head = "0123456789abcdef0123456789abcdef01234567"
		l.commentNoVerdictReply(Work{BeadID: "gt-abc", CandidateHead: head}, 2,
			&omExecutionError{msg: "om review execution error", reply: ": raw reply: x"})
		synctest.Wait()
		for _, want := range []string{"gt-abc", "the om execution error's reply", "did not finish"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("log = %q, want %q", out.String(), want)
			}
		}
	})
}
