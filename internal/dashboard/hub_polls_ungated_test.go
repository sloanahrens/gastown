package dashboard

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// Poll health is the poll an /api/state request waits for, so it takes no
// pollGate slot: with every slot held it runs and returns, and its timing is
// recorded in State.Polls (gt-8j4bci). The slots stay held for the whole test,
// so wantSignal's guard is the bound a gated pollHealth would overrun.
func TestPollHealthRunsWithEveryPollGateSlotHeld(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 24, 19, 20, 0, 0, time.UTC)
	h := NewHub(Config{
		Now:    func() time.Time { return now },
		Health: func() Health { return Health{Line: "all green", Verdict: "green", ReadAt: now} },
	})
	for i := 0; i < maxParallelPolls; i++ {
		h.pollGate <- struct{}{}
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		h.runPoll(context.Background(), h.pollHealth)
	}()
	wantSignal(t, done, "runPoll did not return pollHealth while every pollGate slot was held")

	state := h.State()
	if state.Health.Line != "all green" {
		t.Fatalf("Health.Line = %q, want the fake reader's line", state.Health.Line)
	}
	timing, ok := state.Polls["pollHealth"]
	if !ok {
		t.Fatalf("Polls = %+v, want an entry keyed pollHealth", state.Polls)
	}
	if timing.WaitMS != 0 || timing.RunMS != 0 {
		t.Errorf("PollTiming = %+v, want a zero wait and run on the stopped clock", timing)
	}
	if got := len(h.pollGate); got != maxParallelPolls {
		t.Errorf("pollGate holds %d slots, want %d: pollHealth takes none", got, maxParallelPolls)
	}
}

// A pollHealth whose context has ended does not run, even though it takes no
// gate slot (gt-8j4bci).
func TestPollHealthDoesNotRunAfterContextEnds(t *testing.T) {
	t.Parallel()

	var reads atomic.Int32
	h := NewHub(Config{Health: func() Health {
		reads.Add(1)
		return Health{}
	}})
	for i := 0; i < maxParallelPolls; i++ {
		h.pollGate <- struct{}{}
	}
	ctx, stop := context.WithCancel(context.Background())
	stop()

	h.runPoll(ctx, h.pollHealth)

	if got := reads.Load(); got != 0 {
		t.Fatalf("pollHealth read health %d times after its context ended, want 0", got)
	}
	if _, ok := h.State().Polls["pollHealth"]; ok {
		t.Fatalf("Polls = %+v, want no pollHealth entry for a poll that never ran", h.State().Polls)
	}
}
