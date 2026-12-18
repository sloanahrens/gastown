package cmd

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/storypoints/estimate"
)

// blockedUntilCanceled blocks until the tick cancels the estimate's context.
func blockedUntilCanceled(t *testing.T) func(context.Context, string) (specEstimateOutcome, error) {
	return func(ctx context.Context, _ string) (specEstimateOutcome, error) {
		select {
		case <-ctx.Done():
			return specEstimateOutcome{}, ctx.Err()
		case <-t.Context().Done():
			if ctx.Err() == nil {
				t.Error("the estimate's context was not canceled before the test ended")
			}
			return specEstimateOutcome{}, ctx.Err()
		}
	}
}

// TestSpecStoryPointRunAnswers: busy, never-returning and bare-deadline estimates.
func TestSpecStoryPointRunAnswers(t *testing.T) {
	t.Parallel()
	busy := fmt.Errorf("storypoints/estimate: %w: %w", estimate.ErrEmbedderBusy, context.DeadlineExceeded)
	returns := func(err error) func(context.Context, string) (specEstimateOutcome, error) {
		return func(context.Context, string) (specEstimateOutcome, error) {
			return specEstimateOutcome{}, err
		}
	}
	tests := []struct {
		name      string
		block     bool
		err       error
		after     func(time.Duration) <-chan time.Time
		wantTimed bool
		wantErr   string
		wantWait  time.Duration
	}{
		{"a busy embedder before the timer", false, busy, neverTimer, false, "embedder busy: Ollama did not answer in 20s: " + busy.Error(), 0},
		{"an estimate that never returns", true, nil, firedTimer, true, "", specStoryPointTimeout + specStoryPointGrace},
		{"a bare deadline error", false, context.DeadlineExceeded, neverTimer, true, "", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			estimateFn := returns(tt.err)
			if tt.block {
				estimateFn = blockedUntilCanceled(t)
			}
			var waits []time.Duration
			after := tt.after
			if tt.wantWait > 0 {
				after = func(d time.Duration) <-chan time.Time {
					waits = append(waits, d)
					return firedTimer(d)
				}
			}
			answer := specStoryPointRun(specDispatchEnv{After: after, StoryPointEstimate: estimateFn}, "gt-a")
			if (answer.err == nil) != (tt.wantErr == "") || answer.timedOut != tt.wantTimed || (answer.err != nil && answer.err.Error() != tt.wantErr) {
				t.Fatalf("answer = %+v, want timedOut %v and error %q", answer, tt.wantTimed, tt.wantErr)
			}
			if tt.wantWait > 0 && (len(waits) != 1 || waits[0] != tt.wantWait) {
				t.Fatalf("waits = %v, want one wait of %s", waits, tt.wantWait)
			}
			if tt.wantErr != "" && (!errors.Is(answer.err, estimate.ErrEmbedderBusy) || !errors.Is(answer.err, context.DeadlineExceeded)) {
				t.Errorf("err = %v, want it to match both %v and %v", answer.err, estimate.ErrEmbedderBusy, context.DeadlineExceeded)
			}
		})
	}
}

// TestSpecStoryPointRunGivesTheEstimateItsDeadline: the context deadline is a
// timeout after the call, not before a baseline read before it.
func TestSpecStoryPointRunGivesTheEstimateItsDeadline(t *testing.T) {
	t.Parallel()
	deadlines := make(chan time.Time, 1)
	env := specDispatchEnv{After: neverTimer, StoryPointEstimate: func(ctx context.Context, _ string) (specEstimateOutcome, error) {
		d, _ := ctx.Deadline()
		deadlines <- d
		return specEstimateOutcome{}, nil
	}}
	before := time.Now()
	specStoryPointRun(env, "gt-a")
	var d time.Time
	select {
	case d = <-deadlines:
	default:
		t.Fatal("the estimator never ran")
	}
	if d.Before(before.Add(specStoryPointTimeout)) {
		t.Fatalf("estimate deadline = %v, want at least %s after %v", d, specStoryPointTimeout, before)
	}
}
