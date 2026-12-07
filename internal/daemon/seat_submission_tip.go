package daemon

import (
	"strings"

	"github.com/steveyegge/gastown/internal/outbox"
)

// seatTipIsSubmitted reports whether origin's tip shows the seat's submission:
// a valid submission under a done result, a tip read without error, a held
// branch, and a head at or past the reported commit. Every other answer is not
// the seat's submission, so a host rechecks origin only when this is true
// (gt-ng62lt).
func seatTipIsSubmitted(r outbox.Result, tip outbox.OriginTip) bool {
	if r.Submission == nil || outbox.SubmissionProblem(r.Submission, r.Status) != nil {
		return false
	}
	return tip.Err == nil && tip.Held && tip.Head != "" && strings.HasPrefix(tip.Head, r.Submission.Head)
}
