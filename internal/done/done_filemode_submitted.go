package done

import (
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/outbox"
)

// submittedAfterPush returns r as the result of a push that succeeded: status
// done and a submission naming the branch, its head, the target, the seat's
// stamp and the gate text the seat's own check stored. The failed-push
// escalation is the one thing it drops, and a seat's own text in front of it
// stays. Every other field is unchanged.
func submittedAfterPush(r outbox.Result, branch, head, target string, at time.Time, gate string) outbox.Result {
	r.Status = outbox.StatusDone
	r.Submission = &outbox.Submission{Branch: branch, Head: head, Target: target, SubmittedAt: at, Gate: gate}
	r.Escalation = withoutFailedPush(r.Escalation)
	return r
}

// withoutFailedPush drops the failed-push escalation and keeps the seat's text ahead of it.
func withoutFailedPush(e *outbox.Escalation) *outbox.Escalation {
	if e == nil || strings.HasPrefix(e.Text, failedPushEscalation) {
		return nil
	}
	if at := strings.LastIndex(e.Text, "\n\n"+failedPushEscalation); at > 0 {
		return &outbox.Escalation{Text: e.Text[:at]}
	}
	return e
}
