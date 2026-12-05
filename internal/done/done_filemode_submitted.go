package done

import (
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/outbox"
)

// submittedAfterPush returns r as the result of a push that succeeded: status
// done and a submission naming the branch, its head, the target and the seat's
// stamp. Every other field is unchanged except the failed-push escalation,
// which it drops: a success after a failed push leaves nothing to escalate.
func submittedAfterPush(r outbox.Result, branch, head, target string, at time.Time) outbox.Result {
	r.Status = outbox.StatusDone
	r.Submission = &outbox.Submission{Branch: branch, Head: head, Target: target, SubmittedAt: at}
	r.Escalation = withoutFailedPush(r.Escalation)
	return r
}

// withoutFailedPush drops the failed-push escalation deferredAfterFailedPush
// writes, keeping a seat's text in front of it, and returns any other as it is.
func withoutFailedPush(e *outbox.Escalation) *outbox.Escalation {
	if e == nil || strings.HasPrefix(e.Text, failedPushEscalation) {
		return nil
	}
	if seat, _, found := strings.Cut(e.Text, "\n\n"+failedPushEscalation); found && seat != "" {
		return &outbox.Escalation{Text: seat}
	}
	return e
}
