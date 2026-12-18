package cmd

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/storypoints/estimate"
)

// blockedUntilCanceled never answers on its own; the tick's cancel ends it.
func blockedUntilCanceled(ctx context.Context, _ string) (specEstimateOutcome, error) {
	<-ctx.Done()
	return specEstimateOutcome{}, ctx.Err()
}

// TestSpecStoryPointRunNamesABusyEmbedder: ErrEmbedderBusy reads as the busy embedder.
func TestSpecStoryPointRunNamesABusyEmbedder(t *testing.T) {
	t.Parallel()
	env := specDispatchEnv{After: neverTimer, StoryPointEstimate: func(context.Context, string) (specEstimateOutcome, error) {
		return specEstimateOutcome{}, fmt.Errorf("storypoints/estimate: %w", estimate.ErrEmbedderBusy)
	}}
	answer := specStoryPointRun(env, "gt-a")
	if want := "embedder busy: Ollama did not answer in 20s"; answer.err == nil || answer.err.Error() != want {
		t.Fatalf("err = %v, want %q", answer.err, want)
	}
}

// TestSpecStoryPointRunTimesOutAnEstimateThatNeverReturns: no answer by the timer
// is the timeout, and the timer waits the grace past the deadline.
func TestSpecStoryPointRunTimesOutAnEstimateThatNeverReturns(t *testing.T) {
	t.Parallel()
	var waits []time.Duration
	env := specDispatchEnv{StoryPointEstimate: blockedUntilCanceled, After: func(d time.Duration) <-chan time.Time {
		waits = append(waits, d)
		return firedTimer(d)
	}}
	answer := specStoryPointRun(env, "gt-a")

	if want := specStoryPointTimeout + specStoryPointGrace; !answer.timedOut || answer.err != nil || len(waits) != 1 || waits[0] != want {
		t.Fatalf("answer = %+v, waits = %v, want the timeout after one wait of %s", answer, waits, want)
	}
}

// TestSpecStoryPointRunGivesTheEstimateItsDeadline: the context ends a timeout
// after the call, bounded below by a clock baseline taken before it.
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
	if d := <-deadlines; d.Before(before.Add(specStoryPointTimeout)) {
		t.Fatalf("estimate deadline = %v, want at least %s after %v", d, specStoryPointTimeout, before)
	}
}
