package daemon

import (
	"context"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	agentconfig "github.com/steveyegge/gastown/internal/config"
)

// outboxPollRun is a Daemon.Run under test with the outbox poll's ticker
// injected: the test sends ticks into the select loop through ticks, reads the
// interval Run asked the ticker seam for from asked, and ends Run with stop
// (gt-dyu7re).
type outboxPollRun struct {
	d     *Daemon
	ticks chan time.Time
	asked chan time.Duration
	stops *atomic.Int32
	done  chan error
}

// startOutboxPollRun runs d.Run in a goroutine against a town whose outbox_poll
// patrol is enabled and whose other host-touching startup is stubbed, as the
// census Run test does, and returns once the goroutine has started. The caller
// ends it with stop.
func startOutboxPollRun(t *testing.T) *outboxPollRun {
	t.Helper()
	town := t.TempDir()
	if err := os.MkdirAll(filepath.Join(town, "daemon"), 0o755); err != nil {
		t.Fatal(err)
	}
	d := &Daemon{
		config:       DefaultConfig(town),
		logger:       log.New(io.Discard, "", 0),
		patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{OutboxPoll: &agentconfig.OutboxPollConfig{Enabled: true}}},
	}
	// The rest of Run's startup is out of scope, and each of these does real
	// host work: the heartbeat dispatches and restarts sessions, the sweep
	// touches the tmux socket directory, and the probes reach the network.
	d.disabledPatrols = map[string]bool{
		"landing_infra":    true,
		"reconciler":       true,
		"resource_sampler": true,
		"spec_dispatch":    true,
	}
	d.seams.heartbeatWork = func(*Daemon, *State, bool) {}
	d.seams.cleanupLegacySockets = func(string) (int, int) { return 0, 0 }

	r := &outboxPollRun{
		d:     d,
		ticks: make(chan time.Time),
		asked: make(chan time.Duration, 1),
		stops: new(atomic.Int32),
		done:  make(chan error, 1),
	}
	d.newOutboxPollTicker = func(interval time.Duration) (<-chan time.Time, func()) {
		r.asked <- interval
		return r.ticks, func() { r.stops.Add(1) }
	}
	d.ctx, d.cancel = context.WithCancel(context.Background())
	t.Cleanup(d.cancel)
	go func() { r.done <- d.Run() }()
	return r
}

// stop ends Run through the daemon context and fails unless it returns nil
// within the bound.
func (r *outboxPollRun) stop(t *testing.T) {
	t.Helper()
	r.d.cancel()
	bounded, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	select {
	case err := <-r.done:
		if err != nil {
			t.Fatalf("Run after the daemon context ended = %v, want a clean shutdown", err)
		}
	case <-bounded.Done():
		t.Fatal("Run did not return after the daemon context ended")
	}
}

// TestNoBeadAccessOutboxPollRunAsksForItsTicker pins the call site that gives
// the outbox poll its ticker: Run asks the ticker seam once, for
// defaultOutboxPollInterval, and returns nil when the daemon context ends
// (gt-dyu7re).
func TestNoBeadAccessOutboxPollRunAsksForItsTicker(t *testing.T) {
	t.Parallel()
	r := startOutboxPollRun(t)
	bounded, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	select {
	case got := <-r.asked:
		if got != defaultOutboxPollInterval {
			t.Errorf("Run asked for a ticker of %v, want the %v default", got, defaultOutboxPollInterval)
		}
	case <-bounded.Done():
		t.Fatal("Run never asked for the outbox poll's ticker: the start path does not wire it in")
	}
	r.stop(t)
	if got := len(r.asked); got != 0 {
		t.Errorf("Run asked for the ticker %d more times, want once", got)
	}
}

// TestOutboxPollTickerReadsTheInterval: the ticker runs at the block's interval,
// the default when none is set, and a refused interval starts nothing (gt-779u7t).
func TestOutboxPollTickerReadsTheInterval(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		interval string
		want     time.Duration // zero: the ticker must not start
	}{{"", 10 * time.Minute}, {"5m", 5 * time.Minute}, {"every five minutes", 0}} {
		var logged strings.Builder
		d := outboxPollTestDaemon(t, true, &logged)
		d.patrolConfig.Patrols.OutboxPoll.Interval = tt.interval
		var asked []time.Duration
		d.newOutboxPollTicker = func(every time.Duration) (<-chan time.Time, func()) {
			asked = append(asked, every)
			return make(chan time.Time), func() {}
		}
		channel, _ := d.startOutboxPollTicker()
		if tt.want == 0 {
			if channel != nil || len(asked) != 0 || !strings.Contains(logged.String(), "outbox_poll patrol not started: ") {
				t.Errorf("%q: the ticker asked for %v, log %q; want no ticker and the not-started line", tt.interval, asked, logged.String())
			}
		} else if len(asked) != 1 || asked[0] != tt.want {
			t.Errorf("%q: the ticker asked for %v, want [%v]", tt.interval, asked, tt.want)
		}
	}
}

// TestNoBeadAccessOutboxPollRunDispatches pins Run's dispatch side: a tick Run
// takes from the outbox poll channel starts the poll, so a regression that
// drops the case never reaches the seam (gt-n03cyd).
func TestNoBeadAccessOutboxPollRunDispatches(t *testing.T) {
	t.Parallel()
	r := startOutboxPollRun(t)
	var calls atomic.Int32
	ran := make(chan struct{}, 1)
	r.d.outboxPollTick = func(context.Context) error {
		calls.Add(1)
		ran <- struct{}{}
		return nil
	}
	bounded, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	select {
	case <-r.asked:
	case <-bounded.Done():
		t.Fatal("Run never asked for the outbox poll's ticker: the start path does not wire it in")
	}
	select {
	case r.ticks <- time.Now():
	case <-bounded.Done():
		t.Fatal("Run never took the tick sent on the outbox poll channel")
	}
	select {
	case <-ran:
	case <-bounded.Done():
		t.Fatal("the tick Run took never reached the outbox poll's seam")
	}
	r.stop(t)
	if got := calls.Load(); got != 1 {
		t.Errorf("the seam ran %d times after one tick, want exactly once", got)
	}
}

// TestNoBeadAccessOutboxPollRunStopsItsTicker pins Run's shutdown side: after
// Run returns, the ticker it started is stopped exactly once (gt-8688iv).
func TestNoBeadAccessOutboxPollRunStopsItsTicker(t *testing.T) {
	t.Parallel()
	r := startOutboxPollRun(t)
	bounded, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	select {
	case <-r.asked:
	case <-bounded.Done():
		t.Fatal("Run never asked for the outbox poll's ticker: the start path does not wire it in")
	}
	r.stop(t)
	if got := r.stops.Load(); got != 1 {
		t.Errorf("Run called the outbox poll ticker's stop %d times on its return, want exactly once", got)
	}
}
