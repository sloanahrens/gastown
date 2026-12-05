package done

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/outbox"
)

// TestSubmittedAfterPushDropsAFailedPushEscalation: a push that succeeds after
// a failed push drops the failure's escalation and keeps every other field.
func TestSubmittedAfterPushDropsAFailedPushEscalation(t *testing.T) {
	pushErr := errors.New("connection reset by peer")
	seat := &outbox.Escalation{Text: "HELP: a missing file"}
	failed := deferredAfterFailedPush(outbox.Result{}, pushErr).Escalation
	seatThenFailed := deferredAfterFailedPush(outbox.Result{Escalation: seat}, pushErr).Escalation
	seatHoldingSeparator := deferredAfterFailedPush(outbox.Result{Escalation: &outbox.Escalation{Text: "saw it\n\n" + failedPushEscalation}}, nil).Escalation
	for name, tc := range map[string]struct{ in, want *outbox.Escalation }{
		"the failed push alone":             {in: failed},
		"a seat text in front":              {in: seatThenFailed, want: seat},
		"a seat text alone":                 {in: seat, want: seat},
		"a seat text holding the separator": {in: seatHoldingSeparator, want: &outbox.Escalation{Text: "saw it\n\n" + failedPushEscalation}},
		"the phrase mid-sentence":           {in: &outbox.Escalation{Text: "saw " + failedPushEscalation + " once"}, want: &outbox.Escalation{Text: "saw " + failedPushEscalation + " once"}},
		"no escalation":                     {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := submittedAfterPush(outbox.Result{Status: outbox.StatusDeferred, Ticked: []int{0}, Escalation: tc.in}, "b", "0123abcd", "main", time.Time{})
			if !reflect.DeepEqual(got.Escalation, tc.want) || got.Status != outbox.StatusDone || got.Submission == nil || !reflect.DeepEqual(got.Ticked, []int{0}) {
				t.Fatalf("result = %+v, want escalation %+v, status done, a submission and the tick kept", got, tc.want)
			}
		})
	}
}

// TestDeferredAfterFailedPushTextStartsWithTheFailedPushEscalation pins the
// text withoutFailedPush recognizes to the one deferredAfterFailedPush writes,
// with and without a push error.
func TestDeferredAfterFailedPushTextStartsWithTheFailedPushEscalation(t *testing.T) {
	for name, pushErr := range map[string]error{"no push error": nil, "a push error": errors.New("connection reset by peer")} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := deferredAfterFailedPush(outbox.Result{}, pushErr)
			if got.Escalation == nil || !strings.HasPrefix(got.Escalation.Text, failedPushEscalation) {
				t.Fatalf("escalation = %+v, want text starting with %q", got.Escalation, failedPushEscalation)
			}
		})
	}
}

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
