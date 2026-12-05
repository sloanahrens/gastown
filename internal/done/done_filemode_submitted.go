package done

import (
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/outbox"
)

// submittedAfterPush returns r as the result of a push that succeeded: status
// done and a submission naming the branch, its head, the target and the seat's
// stamp. Every other field is unchanged except the escalation: the failed-push
// escalation is the one thing it drops, and a seat's text in front of it stays.
// A success after a failed push leaves nothing to escalate.
func submittedAfterPush(r outbox.Result, branch, head, target string, at time.Time) outbox.Result {
	r.Status = outbox.StatusDone
	r.Submission = &outbox.Submission{Branch: branch, Head: head, Target: target, SubmittedAt: at}
	r.Escalation = withoutFailedPush(r.Escalation)
	return r
}

// withoutFailedPush drops the failed-push escalation deferredAfterFailedPush
// writes, keeping the seat's text in front of it, and returns any other as it
// is. That failure text is the last paragraph deferredAfterFailedPush appends,
// so the cut is at the last separator, not the first.
func withoutFailedPush(e *outbox.Escalation) *outbox.Escalation {
	if e == nil || strings.HasPrefix(e.Text, failedPushEscalation) {
		return nil
	}
	if at := strings.LastIndex(e.Text, "\n\n"+failedPushEscalation); at > 0 {
		return &outbox.Escalation{Text: e.Text[:at]}
	}
	return e
}
