package done

import (
	"time"

	"github.com/steveyegge/gastown/internal/outbox"
)

// submittedAfterPush returns r as the result of a push that succeeded: status
// done and a submission naming the branch, its head, the target and the seat's
// stamp. Every other field is unchanged, so the ticks, findings, escalation and
// notes the seat wrote earlier reach the host in the result it applies.
func submittedAfterPush(r outbox.Result, branch, head, target string, at time.Time) outbox.Result {
	r.Status = outbox.StatusDone
	r.Submission = &outbox.Submission{Branch: branch, Head: head, Target: target, SubmittedAt: at}
	return r
}
