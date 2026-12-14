package daemon

import (
	"context"
	"log"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/land"
)

// attentionDrained reports, through a channel, that the attention group has finished.
func attentionDrained(d *Daemon) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		d.attention.wg.Wait()
		close(done)
	}()
	return done
}

// A heartbeat step that starts the attention tick returns at once, although
// the tick blocks until the daemon context ends (gt-zszj0).
func TestAttentionStepDoesNotHoldTheHeartbeat(t *testing.T) {
	t.Parallel()
	d, _ := signalTestDaemon(t)
	started := make(chan struct{})
	d.attention.tick = func() {
		close(started)
		blockUntil(t, "the daemon context to be canceled", d.ctx.Done())
	}

	returned := make(chan struct{})
	go func() {
		d.startAttention()
		close(returned)
	}()
	within(t, time.Second, "the attention step", returned)
	reached(t, "the attention tick", started)

	d.cancel()
	within(t, 5*time.Second, "the canceled tick", attentionDrained(d))
}

// Two heartbeats while the first tick runs start one tick and log the skip
// once; when it ends the next heartbeat starts a new one.
func TestAttentionStepIsSingleFlight(t *testing.T) {
	t.Parallel()
	d, logs := signalTestDaemon(t)
	var ticks atomic.Int32
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	d.attention.tick = func() {
		ticks.Add(1)
		started <- struct{}{}
		blockUntil(t, "the release", release)
	}

	d.startAttention()
	reached(t, "the first attention tick", started)
	d.startAttention()
	if got := ticks.Load(); got != 1 {
		t.Fatalf("ticks started = %d while the first was running, want 1", got)
	}
	if n := strings.Count(logs.String(), "attention: previous tick still running, skipping"); n != 1 {
		t.Errorf("skip line logged %d times, want 1:\n%s", n, logs)
	}

	close(release)
	within(t, 5*time.Second, "the first tick", attentionDrained(d))
	d.startAttention()
	reached(t, "the second attention tick", started)
	if got := ticks.Load(); got != 2 {
		t.Errorf("ticks after the first ended = %d, want 2", got)
	}
	within(t, 5*time.Second, "the second tick", attentionDrained(d))
}

// A panicking tick is logged, the flag is cleared and the next heartbeat
// starts a tick.
func TestAttentionStepRecoversAPanic(t *testing.T) {
	t.Parallel()
	d, logs := signalTestDaemon(t)
	var ticks atomic.Int32
	d.attention.tick = func() {
		if ticks.Add(1) == 1 {
			panic("collector exploded")
		}
	}

	d.startAttention()
	within(t, 5*time.Second, "the panicking tick", attentionDrained(d))
	if !strings.Contains(logs.String(), "attention: tick panicked: collector exploded") {
		t.Errorf("the panic was not logged:\n%s", logs)
	}
	d.startAttention()
	within(t, 5*time.Second, "the next tick", attentionDrained(d))
	if got := ticks.Load(); got != 2 {
		t.Errorf("ticks = %d, want 2: the flag stayed set after the panic", got)
	}
}

// Shutdown cancels the context, then waits for a running tick for at most the
// bound: a tick that stops on the cancel costs nothing, one that does not is
// named and left behind.
func TestShutdownWaitsForAttentionAtMostFiveSeconds(t *testing.T) {
	t.Parallel()
	t.Run("a tick that stops on the cancel", func(t *testing.T) {
		t.Parallel()
		d, logs := signalTestDaemon(t)
		d.attention.wait = time.Hour
		started := make(chan struct{})
		d.attention.tick = func() {
			close(started)
			blockUntil(t, "the daemon context to be canceled", d.ctx.Done())
		}
		d.startAttention()
		reached(t, "the attention tick", started)

		done := make(chan error, 1)
		go func() { done <- d.shutdown(&State{Running: true}) }()
		if err := within(t, 5*time.Second, "shutdown", done); err != nil {
			t.Fatalf("shutdown: %v", err)
		}
		if strings.Contains(logs.String(), "tick still running") {
			t.Errorf("a tick that stopped on the cancel was reported as left behind:\n%s", logs)
		}
	})
	t.Run("a tick that ignores the cancel", func(t *testing.T) {
		t.Parallel()
		d, logs := signalTestDaemon(t)
		d.attention.wait = 30 * time.Millisecond
		started := make(chan struct{})
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		d.attention.tick = func() {
			close(started)
			blockUntil(t, "the release", release)
		}
		d.startAttention()
		reached(t, "the attention tick", started)

		done := make(chan error, 1)
		go func() { done <- d.shutdown(&State{Running: true}) }()
		if err := within(t, 5*time.Second, "shutdown", done); err != nil {
			t.Fatalf("shutdown: %v", err)
		}
		if !strings.Contains(logs.String(), "attention: tick still running 30ms after the cancel") {
			t.Errorf("the abandoned tick was not named:\n%s", logs)
		}
	})
}

// The real tick, run by the background step, ends when the daemon context is
// canceled: its budget is a child of that context (gt-zszj0 composes with
// gt-lbqgz).
func TestAttentionTickStopsOnTheDaemonContext(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	f.d.ctx, f.d.cancel = ctx, cancel

	reading := make(chan struct{})
	f.src.escalations = func(ctx context.Context) ([]*beads.Issue, error) {
		close(reading)
		blockUntil(t, "the tick context to end", ctx.Done())
		return nil, ctx.Err()
	}
	f.d.attention.tick = func() {
		f.d.writeAttentionWith(time.Hour, func(time.Time) *attentionSources { return f.src })
	}

	f.d.startAttention()
	reached(t, "the tick's read", reading)
	f.d.cancel()
	within(t, 5*time.Second, "the tick after the cancel", attentionDrained(f.d))
}

// A heartbeat that outlived the cancel (the abandoned heartbeat of gt-lbqgz)
// starts no tick, so nothing runs against a canceled context and no state is
// written after shutdown.
func TestAttentionStepStartsNothingAfterTheCancel(t *testing.T) {
	t.Parallel()
	d, logs := signalTestDaemon(t)
	var ticks atomic.Int32
	d.attention.tick = func() { ticks.Add(1) }
	d.cancel()

	d.startAttention()
	within(t, signalWait, "the attention group", attentionDrained(d))

	if got := ticks.Load(); got != 0 {
		t.Errorf("%s: %d ticks ran after the cancel, want 0", t.Name(), got)
	}
	if !strings.Contains(logs.String(), "attention: not started, the daemon is stopping") {
		t.Errorf("%s: the refusal was not logged:\n%s", t.Name(), logs)
	}
}

// Once shutdown has begun to wait for the tick, no tick starts, so a late
// start cannot Add to the group while the wait is under way.
func TestAttentionStepStartsNothingOnceShutdownWaits(t *testing.T) {
	t.Parallel()
	d, _ := signalTestDaemon(t)
	var ticks atomic.Int32
	d.attention.tick = func() { ticks.Add(1) }

	d.waitForAttention()
	d.startAttention()
	within(t, signalWait, "the attention group", attentionDrained(d))

	if got := ticks.Load(); got != 0 {
		t.Errorf("%s: %d ticks started after the shutdown wait began, want 0", t.Name(), got)
	}
}

// Starts racing the shutdown wait leave every started tick finished when the
// wait ends (run under -race).
func TestAttentionStepStartRacingShutdownWait(t *testing.T) {
	t.Parallel()
	d, _ := signalTestDaemon(t)
	d.attention.tick = func() {}

	starts := make(chan struct{})
	go func() {
		defer close(starts)
		for range 200 {
			d.startAttention()
		}
	}()
	d.waitForAttention()
	within(t, signalWait, "the starter", starts)
	within(t, signalWait, "the attention group", attentionDrained(d))
}

// A shutdown that gives up on a tick names the step the tick was in, and the
// present line alone when none is recorded (gt-ri1avy).
func TestShutdownGiveUpNamesTheStepOfTheTick(t *testing.T) {
	t.Parallel()
	// hold is a tick's read: it reaches its step, then holds until release.
	hold := func(ready func(), release <-chan struct{}) {
		ready()
		blockUntil(t, "the release", release)
	}
	tests := []struct {
		name, suffix string
		earlier      bool // run a tick to its end first, leaving its step behind
		tick         func(f *attentionFixture, ready func(), release <-chan struct{})
	}{
		{
			name: "a collector names its kind", suffix: " (in " + string(attention.KindEscalation) + ")",
			tick: func(f *attentionFixture, ready func(), release <-chan struct{}) {
				f.src.escalations = func(context.Context) ([]*beads.Issue, error) { hold(ready, release); return nil, nil }
				f.d.writeAttentionWith(time.Hour, func(time.Time) *attentionSources { return f.src })
			},
		},
		{
			name: "the risk audit names itself", suffix: " (in risk audit)",
			tick: func(f *attentionFixture, ready func(), release <-chan struct{}) {
				f.src.findingIssue = func(context.Context, string) (*beads.Issue, error) { return nil, nil }
				f.src.riskAppend = func(context.Context, string, string, string) error { return nil }
				f.src.riskLandings = func(string, time.Time) ([]land.LandingRecord, error) { hold(ready, release); return nil, nil }
				f.d.writeAttentionWith(time.Hour, func(time.Time) *attentionSources { return f.src })
			},
		},
		{
			name: "a tick past its collectors names them", suffix: " (in after the collectors)",
			tick: func(f *attentionFixture, ready func(), release <-chan struct{}) {
				f.d.attentionTick(context.Background(), f.src, attention.State{}, attention.Acks{}, attentionTimingEpoch)
				hold(ready, release)
			},
		},
		{
			name:    "a new tick names no step the last one left",
			earlier: true,
			tick:    func(f *attentionFixture, ready func(), release <-chan struct{}) { hold(ready, release) },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newAttentionFixture(t, attentionTimingEpoch)
			logs := &lockedBuffer{}
			f.d.logger = log.New(logs, "", 0)
			f.d.attention.wait = 30 * time.Millisecond
			release, started := make(chan struct{}), make(chan struct{})
			t.Cleanup(func() { close(release); within(t, signalWait, "the abandoned tick", attentionDrained(f.d)) })
			if tt.earlier {
				f.d.attention.tick = func() {
					f.d.attentionTick(context.Background(), f.src, attention.State{}, attention.Acks{}, attentionTimingEpoch)
				}
				f.d.startAttention()
				within(t, signalWait, "the earlier tick", attentionDrained(f.d))
			}
			f.d.attention.tick = func() { tt.tick(f, func() { close(started) }, release) }
			f.d.startAttention()
			reached(t, "the tick", started)
			f.d.waitForAttention()
			want := "attention: tick still running 30ms after the cancel; shutting down without it" + tt.suffix + "\n"
			if !strings.Contains(logs.String(), want) {
				t.Errorf("give-up line missing %q:\n%s", want, logs)
			}
		})
	}
}
