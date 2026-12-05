package done

import (
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/outbox"
)

// submittedAfterPush returns r as the result of a push that succeeded: status
// done and a submission naming the branch, its head, the target and the seat's
// stamp. Every other field is unchanged, so the ticks, findings and notes the
// seat wrote earlier reach the host; the failed-push escalation is dropped.
func submittedAfterPush(r outbox.Result, branch, head, target string, at time.Time) outbox.Result {
	r.Status = outbox.StatusDone
	r.Submission = &outbox.Submission{Branch: branch, Head: head, Target: target, SubmittedAt: at}
	r.Escalation = withoutFailedPush(r.Escalation)
	return r
}

// withoutFailedPush drops the failed-push escalation deferredAfterFailedPush
// writes and keeps the seat's text in front of it, cutting at the last separator.
func withoutFailedPush(e *outbox.Escalation) *outbox.Escalation {
	if e == nil || strings.HasPrefix(e.Text, failedPushEscalation) {
		return nil
	}
	if at := strings.LastIndex(e.Text, "\n\n"+failedPushEscalation); at > 0 {
		return &outbox.Escalation{Text: e.Text[:at]}
	}
	return e
}
