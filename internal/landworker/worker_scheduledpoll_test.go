package landworker

import (
	"context"
	"testing"
	"time"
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
	// A nil ScheduledPoll is skipped: the pass still finishes and stamps its end.
	now := time.Date(2026, 12, 31, 1, 0, 0, 0, time.UTC)
	nilPoll := &Worker{Rig: "gastown", Now: func() time.Time { return now }}
	nilPoll.pollPending(context.Background())
	if !nilPoll.lastPollEnd.Equal(now) {
		t.Fatalf("lastPollEnd %v after a nil ScheduledPoll, want the pass end %v", nilPoll.lastPollEnd, now)
	}
	if calls != 1 {
		t.Fatalf("ScheduledPoll ran %d times after a nil-poll pass on another worker, want still 1", calls)
	}
}
