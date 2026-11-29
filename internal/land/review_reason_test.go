package land

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// TestReviewErrorReasonLeavesOutTheReply: an execution error ends with the raw
// reply it saved, and that reply rides its own bead comment. Left in, it is the
// tail elideMiddle keeps while om's own stderr line, the cause, falls in the
// dropped middle; so it is taken out before the cut, and an error with no saved
// reply, or a non-execution error, answers as before (gt-6h06uh).
func TestReviewErrorReasonLeavesOutTheReply(t *testing.T) {
	t.Parallel()
	stderr := "the reviewer backend claude-deepseek-flash exited 1 in 0 seconds"
	filler := strings.Repeat("warning: filler path segment/", 40)
	reply := ": raw reply: " + strings.Repeat("I cannot review this diff because it is too large. ", 80)
	execMsg := func(body string) string { return "om review execution error: exited 2: " + body }
	for _, tc := range []struct {
		name        string
		err         error
		has, hasNot []string
	}{
		{"a wrapped execution error with a long saved reply",
			fmt.Errorf("landing this branch: %w", &omExecutionError{msg: execMsg(stderr) + reply, reply: reply}),
			[]string{"om review execution error", stderr}, []string{"I cannot review this diff", "raw reply"}},
		{"an execution error with no saved reply",
			&omExecutionError{msg: execMsg(filler + stderr)}, []string{"om review execution error", stderr}, nil},
		{"an execution error whose saved reply is not the text's suffix",
			&omExecutionError{msg: execMsg(filler + stderr), reply: reply}, []string{"om review execution error", stderr}, nil},
		{"an error that is not an execution error",
			errors.New("om review did not run: " + filler + stderr), []string{"om review did not run", stderr}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := reviewErrorReason(tc.err)
			if n := len([]rune(got)); n > reviewErrorReasonMax {
				t.Fatalf("reason is %d runes, want at most %d: %q", n, reviewErrorReasonMax, got)
			}
			for _, s := range tc.has {
				if !strings.Contains(got, s) {
					t.Errorf("reason lost %q: %q", s, got)
				}
			}
			for _, s := range tc.hasNot {
				if strings.Contains(got, s) {
					t.Errorf("reason kept %q: %q", s, got)
				}
			}
		})
	}
}
