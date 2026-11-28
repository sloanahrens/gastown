package land

import (
	"errors"
	"strings"
	"testing"
)

// TestNoVerdictReplyComment: an om execution error's reply is written on the
// bead whole, named by attempt and head and apart from the rest of the error;
// an error that carried no reply writes nothing; a failed write is logged,
// naming the bead (gt-7qtrif).
func TestNoVerdictReplyComment(t *testing.T) {
	t.Parallel()
	reply := ": raw reply: " + strings.Repeat("the reviewer's prose. ", 20)
	const head, want = "0123456789abcdef0123456789abcdef01234567", "om review attempt 2 left no verdict [head 01234567]"
	for _, tc := range []struct {
		name  string
		err   error
		fails bool
		want  bool
	}{
		{"a reply longer than the recorded reason", &omExecutionError{msg: "om review execution error: exited 2: stderr tail", reply: reply}, false, true},
		{"an execution error with no reply", &omExecutionError{msg: "om review execution error: exited 2"}, false, false},
		{"another error", errors.New("om review timed out"), false, false},
		{"a write that fails", &omExecutionError{msg: "om review execution error", reply: ": raw reply: x"}, true, false},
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
			if tc.want && comments[0].Text != want+reply {
				t.Errorf("comment = %q, want %q", comments[0].Text, want+reply)
			}
		})
	}
}
