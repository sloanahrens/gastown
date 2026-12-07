package daemon

import (
	"errors"
	"testing"

	"github.com/steveyegge/gastown/internal/outbox"
)

// TestSeatTipIsSubmitted (gt-ng62lt): the answer is true only for a valid done
// submission whose held tip starts at the reported head; every other condition
// is one false row.
func TestSeatTipIsSubmitted(t *testing.T) {
	t.Parallel()
	const head, otherHead = "abc1234def5678", "fff9999abc1111"
	sub := &outbox.Submission{Branch: "polecat/cheedo/gt-ng62lt", Head: head, Target: "main"}
	done := outbox.Result{Status: outbox.StatusDone, Submission: sub}
	cases := []struct {
		name string
		r    outbox.Result
		tip  outbox.OriginTip
		want bool
	}{
		{"held tip at the reported head", done, outbox.OriginTip{Head: head + "0000", Held: true}, true},
		{"no submission", outbox.Result{Status: outbox.StatusDone}, outbox.OriginTip{Head: head + "0000", Held: true}, false},
		{"invalid submission", outbox.Result{Status: outbox.StatusDeferred, Submission: sub}, outbox.OriginTip{Head: head + "0000", Held: true}, false},
		{"read error", done, outbox.OriginTip{Head: head + "0000", Held: true, Err: errors.New("origin unreachable")}, false},
		{"absent branch", done, outbox.OriginTip{}, false},
		{"empty head", done, outbox.OriginTip{Held: true}, false},
		{"another commit", done, outbox.OriginTip{Head: otherHead, Held: true}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := seatTipIsSubmitted(tc.r, tc.tip); got != tc.want {
				t.Errorf("seatTipIsSubmitted() = %v, want %v", got, tc.want)
			}
		})
	}
}
