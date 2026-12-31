package landworker

import (
	"context"
	"testing"
)

// TestPollPendingCallsScheduledPollOnce: a pending read calls ScheduledPoll
// once, and a worker with no ScheduledPoll reads past it without a call.
func TestPollPendingCallsScheduledPollOnce(t *testing.T) {
	t.Parallel()
	calls := 0
	w := &Worker{Rig: "gastown", ScheduledPoll: func(context.Context) { calls++ }}
	w.pollPending(context.Background())
	if calls != 1 {
		t.Fatalf("ScheduledPoll ran %d times in one pending read, want 1", calls)
	}
	(&Worker{Rig: "gastown"}).pollPending(context.Background())
}
