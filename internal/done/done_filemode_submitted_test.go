package done

import (
	"reflect"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/outbox"
)

// TestNoBeadAccessSubmittedKeepsTheOutbox: the result of a successful push is a
// landing the host validates — status done, the branch, head and target, the
// seat's stamp — and it keeps every field the seat had already written, its
// ticked boxes among them, an earlier submission included.
func TestNoBeadAccessSubmittedKeepsTheOutbox(t *testing.T) {
	t.Parallel()
	const bead = "gt-iuoyko"
	branch, head, target := "polecat/rictus/gt-iuoyko", "0123abcd", "main"
	at := time.Date(2026, time.November, 30, 16, 30, 0, 0, time.UTC)
	title, acceptance := "the task", "- [x] first\n- [ ] second\n- [x] third"
	for name, tc := range map[string]struct{ in outbox.Result }{
		"a fresh result": {},
		"the seat's fields survive": {in: outbox.Result{
			Status:     outbox.StatusDeferred,
			Title:      &title,
			Acceptance: &acceptance,
			Ticked:     []int{0, 2},
			Findings:   []string{"a defect outside the task"},
			Escalation: &outbox.Escalation{Text: "HELP: a missing file"},
			Submission: &outbox.Submission{Branch: "an/earlier/attempt", Head: "89abcdef", Target: "main"},
			Notes:      "the notes the seat wrote",
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := submittedAfterPush(tc.in, branch, head, target, at)
			want := tc.in
			want.Status = outbox.StatusDone
			want.Submission = &outbox.Submission{Branch: branch, Head: head, Target: target, SubmittedAt: at}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("submittedAfterPush = %+v, want %+v", got, want)
			}
			valid, err := outbox.Validate(outbox.Encode(bead, got), []byte(got.Notes), bead)
			if err != nil {
				t.Fatalf("the submitted result does not validate: %v", err)
			}
			if !reflect.DeepEqual(valid, want) {
				t.Fatalf("the validated result = %+v, want %+v", valid, want)
			}
		})
	}
}
