package daemon

import (
	"context"
	"errors"
	"io"
	"log"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"

	"github.com/steveyegge/gastown/internal/resourcesampler"
)

func TestResourceSamplerDefaultsOn(t *testing.T) {
	t.Parallel()
	if !IsPatrolEnabled(nil, "resource_sampler") ||
		!IsPatrolEnabled(&DaemonPatrolConfig{Patrols: &PatrolsConfig{}}, "resource_sampler") {
		t.Error("resource_sampler must run when the daemon config does not mention it")
	}
	off := &DaemonPatrolConfig{Patrols: &PatrolsConfig{ResourceSampler: &PatrolConfig{Enabled: false}}}
	if IsPatrolEnabled(off, "resource_sampler") {
		t.Error("an explicit enabled=false must turn resource_sampler off")
	}
}

func TestResourceSamplerInterval(t *testing.T) {
	t.Parallel()
	if got := resourceSamplerInterval(nil); got != 30*time.Second {
		t.Errorf("default interval = %v, want 30s", got)
	}
	cfg := &DaemonPatrolConfig{Patrols: &PatrolsConfig{ResourceSampler: &PatrolConfig{Enabled: true, Interval: "10s"}}}
	if got := resourceSamplerInterval(cfg); got != 10*time.Second {
		t.Errorf("configured interval = %v, want 10s", got)
	}
	cfg.Patrols.ResourceSampler.Interval = "soon"
	if got := resourceSamplerInterval(cfg); got != 30*time.Second {
		t.Errorf("invalid interval = %v, want the 30s default", got)
	}
}

// fakeResourceTicker stands in for the host's process list and counts ticks.
type fakeResourceTicker struct {
	ticks int
	err   error
}

func (f *fakeResourceTicker) Tick(context.Context) ([]resourcesampler.Row, error) {
	f.ticks++
	return nil, f.err
}

// samplerSpec is what the daemon handed the seam when it built the sampler.
type samplerSpec struct {
	dir      string
	interval time.Duration
}

// newSamplerDaemon is a daemon whose sampler is fake and whose clock a test
// moves by hand.
func newSamplerDaemon(t *testing.T, town string, clock clockwork.Clock, config *DaemonPatrolConfig) (*Daemon, *fakeResourceTicker, *samplerSpec) {
	t.Helper()
	fake := &fakeResourceTicker{}
	spec := &samplerSpec{}
	d := &Daemon{
		config:       &Config{TownRoot: town},
		patrolConfig: config,
		logger:       log.New(io.Discard, "", 0),
		clock:        clock,
	}
	d.newResourceSampler = func(metricsDir string, _ resourcesampler.Clock, interval time.Duration) resourceTicker {
		spec.dir, spec.interval = metricsDir, interval
		return fake
	}
	return d, fake, spec
}

// The patrol samples once per interval and reads nothing in between, whatever
// the trigger's cadence is.
func TestTriggerResourceSamplerTicksOncePerInterval(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	clock := clockwork.NewFakeClockAt(time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC))
	config := &DaemonPatrolConfig{Patrols: &PatrolsConfig{ResourceSampler: &PatrolConfig{Enabled: true, Interval: "30s"}}}
	d, fake, spec := newSamplerDaemon(t, town, clock, config)

	d.triggerResourceSampler() // first tick: samples
	d.triggerResourceSampler() // no time has passed
	clock.Advance(26 * time.Second)
	d.triggerResourceSampler()
	if fake.ticks != 1 {
		t.Fatalf("ticks inside the first interval = %d, want 1", fake.ticks)
	}
	clock.Advance(time.Second)
	d.triggerResourceSampler()
	if fake.ticks != 2 {
		t.Errorf("ticks at 27s = %d, want 2: due is an interval less a tenth", fake.ticks)
	}
	if want := filepath.Join(town, ".runtime", "metrics"); spec.dir != want {
		t.Errorf("sampler metrics dir = %q, want %q", spec.dir, want)
	}
	if spec.interval != 30*time.Second {
		t.Errorf("sampler interval = %v, want 30s", spec.interval)
	}
}

// A due trigger starts one runner tick; a switched-off patrol starts none.
func TestTriggerResourceSamplerStartsTheRunnerTick(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		enabled bool
		want    int
	}{
		{"patrol on dispatches one runner tick", true, 1},
		{"patrol off dispatches none", false, 0},
	} {
		config := &DaemonPatrolConfig{Patrols: &PatrolsConfig{ResourceSampler: &PatrolConfig{Enabled: tc.enabled}}}
		d, _, _ := newSamplerDaemon(t, t.TempDir(), clockwork.NewFakeClockAt(time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)), config)
		var dispatched int
		d.diskMaint.dispatch = func(func()) { dispatched++ }
		d.triggerResourceSampler()
		if dispatched != tc.want {
			t.Errorf("%s: runner ticks dispatched = %d, want %d", tc.name, dispatched, tc.want)
		}
	}
}

// A switched-off patrol neither builds a sampler nor ticks one.
func TestTriggerResourceSamplerOffTicksNothing(t *testing.T) {
	t.Parallel()
	clock := clockwork.NewFakeClockAt(time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC))
	config := &DaemonPatrolConfig{Patrols: &PatrolsConfig{ResourceSampler: &PatrolConfig{Enabled: false}}}
	d, fake, _ := newSamplerDaemon(t, t.TempDir(), clock, config)

	d.triggerResourceSampler()
	clock.Advance(time.Minute)
	d.triggerResourceSampler()
	if fake.ticks != 0 {
		t.Errorf("a disabled patrol ticked %d times", fake.ticks)
	}
	if d.samplerPatrol != nil {
		t.Error("a disabled patrol built a sampler")
	}
}

// A failed tick is logged and counted as the interval's sample: the next check
// inside the interval stays quiet instead of retrying every trigger.
func TestTriggerResourceSamplerLogsAFailedTickOnce(t *testing.T) {
	t.Parallel()
	clock := clockwork.NewFakeClockAt(time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC))
	config := &DaemonPatrolConfig{Patrols: &PatrolsConfig{ResourceSampler: &PatrolConfig{Enabled: true}}}
	d, fake, _ := newSamplerDaemon(t, t.TempDir(), clock, config)
	fake.err = context.Canceled

	var logs strings.Builder
	d.logger = log.New(&logs, "", 0)
	d.triggerResourceSampler()
	d.triggerResourceSampler()
	if fake.ticks != 1 {
		t.Errorf("ticks = %d, want 1", fake.ticks)
	}
	if got := logs.String(); !strings.Contains(got, "resource_sampler: ") {
		t.Errorf("log = %q, want the sampler error", got)
	}
}

// A ticker that delivers late still gets its sample: a strict interval would
// skip every other one when each delivery lands just short of the interval.
func TestTriggerResourceSamplerSamplesOnALateTicker(t *testing.T) {
	t.Parallel()
	clock := clockwork.NewFakeClockAt(time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC))
	config := &DaemonPatrolConfig{Patrols: &PatrolsConfig{ResourceSampler: &PatrolConfig{Enabled: true, Interval: "30s"}}}
	d, fake, _ := newSamplerDaemon(t, t.TempDir(), clock, config)

	d.triggerResourceSampler()
	clock.Advance(29*time.Second + 500*time.Millisecond)
	d.triggerResourceSampler()
	if fake.ticks != 2 {
		t.Errorf("ticks after a late 29.5s delivery = %d, want 2", fake.ticks)
	}
}

// A failed sample is reported and the next interval still samples.
func TestTriggerResourceSamplerRetriesAfterAFailedTick(t *testing.T) {
	t.Parallel()
	clock := clockwork.NewFakeClockAt(time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC))
	config := &DaemonPatrolConfig{Patrols: &PatrolsConfig{ResourceSampler: &PatrolConfig{Enabled: true, Interval: "30s"}}}
	d, fake, _ := newSamplerDaemon(t, t.TempDir(), clock, config)
	fake.err = errors.New("ps failed")

	d.triggerResourceSampler()
	fake.err = nil
	clock.Advance(30 * time.Second)
	d.triggerResourceSampler()
	if fake.ticks != 2 {
		t.Errorf("ticks after a failed sample and one interval = %d, want 2", fake.ticks)
	}
}

// The configured interval is clamped up to the minimum, so a tiny value cannot
// load the host with ps.
func TestResourceSamplerIntervalHasAFloor(t *testing.T) {
	t.Parallel()
	cfg := &DaemonPatrolConfig{Patrols: &PatrolsConfig{ResourceSampler: &PatrolConfig{Enabled: true, Interval: "1s"}}}
	if got := resourceSamplerInterval(cfg); got != minResourceSamplerInterval {
		t.Errorf("interval 1s = %v, want the %v floor", got, minResourceSamplerInterval)
	}
}

// A runner tick starts at most once a minute, and never while the last one runs.
func TestTriggerRunnerSampler(t *testing.T) {
	t.Parallel()
	first := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	newDaemon := func(t *testing.T) (*Daemon, *resourceSamplerPatrol, *[]func()) {
		d, _, _ := newSamplerDaemon(t, t.TempDir(), clockwork.NewFakeClockAt(first), &DaemonPatrolConfig{Patrols: &PatrolsConfig{ResourceSampler: &PatrolConfig{Enabled: true}}})
		var dispatched []func()
		d.diskMaint.dispatch = func(fn func()) { dispatched = append(dispatched, fn) }
		return d, d.resourceSampler(), &dispatched
	}
	t.Run("spaced by 54 seconds", func(t *testing.T) {
		t.Parallel()
		d, p, dispatched := newDaemon(t)
		d.triggerRunnerSampler(p, first)
		d.triggerRunnerSampler(p, first.Add(10*time.Second))
		if len(*dispatched) != 1 {
			t.Fatalf("ticks at 0s and 10s = %d, want 1", len(*dispatched))
		}
		(*dispatched)[0]()
		d.triggerRunnerSampler(p, first.Add(54*time.Second))
		if len(*dispatched) != 2 {
			t.Errorf("ticks by 54s = %d, want 2", len(*dispatched))
		}
	})
	t.Run("never two at once", func(t *testing.T) {
		t.Parallel()
		d, p, dispatched := newDaemon(t)
		d.triggerRunnerSampler(p, first)
		d.triggerRunnerSampler(p, first.Add(54*time.Second))
		if len(*dispatched) != 1 {
			t.Errorf("ticks while the first runs = %d, want 1", len(*dispatched))
		}
	})
}

// The patrol keeps each node's container readings between samples, so two
// calls through its method measure cpu_pct on the second.
func TestPatrolSampleNodeContainersKeepsReadings(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 24, 13, 30, 0, 0, time.UTC)
	t1 := t0.Add(time.Minute)
	summaries := []string{
		containerStatsSummary("node-a", t0.Format(time.RFC3339), 1_000_000_000, 0),
		containerStatsSummary("node-a", t1.Format(time.RFC3339), 31_000_000_000, 15_000_000_000),
	}
	calls := 0
	cli := newFakeCLIFor(func(c cliCall) cliReply {
		if cacheTrimVerb(c.args) == "get nodes -o name" {
			return cliReply{stdout: "node/node-a\n"}
		}
		reply := cliReply{stdout: summaries[min(calls, 1)]}
		calls++
		return reply
	})
	d := nodeDiskDaemon(t, cli, nodeDiskPatrol(ciCacheTestContext))
	d.clock = clockwork.NewFakeClockAt(t0)
	p := d.resourceSampler()
	metrics := filepath.Join(d.config.TownRoot, ".runtime", "metrics")
	p.sampleNodeContainers(context.Background(), d)
	d.clock = clockwork.NewFakeClockAt(t1)
	p.sampleNodeContainers(context.Background(), d)
	rows := sandboxSamplerDayRows(t, metrics, t1)
	if len(rows) != 4 {
		t.Fatalf("rows = %d, want 4: one per container per sample", len(rows))
	}
	for i, want := range []float64{50, 25} {
		if got := rows[2+i].CPUPct; got == nil || *got != want {
			t.Errorf("second call row %d cpu_pct = %v, want %v", i, got, want)
		}
	}
}

// A node container sample starts on the runner tick's cadence: due starts it,
// nothing while it runs or inside the cadence. Each start queues two dispatches.
func TestTriggerNodeContainerSamplerCadence(t *testing.T) {
	t.Parallel()
	clock := clockwork.NewFakeClockAt(time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC))
	d := nodeDiskDaemon(t, newFakeCLIFor(func(cliCall) cliReply { return cliReply{} }), nodeDiskPatrol(ciCacheTestContext))
	d.patrolConfig.Patrols.ResourceSampler = &PatrolConfig{Enabled: true}
	d.clock = clock
	d.newResourceSampler = func(string, resourcesampler.Clock, time.Duration) resourceTicker { return &fakeResourceTicker{} }
	var queued []func()
	d.diskMaint.dispatch = func(fn func()) { queued = append(queued, fn) }
	run := func() {
		for _, fn := range queued {
			fn()
		}
		queued = nil
	}
	check := func(label string, want int) {
		if len(queued) != want {
			t.Errorf("%s: dispatches = %d, want %d", label, len(queued), want)
		}
	}
	d.triggerResourceSampler()
	check("t0: both start", 2)
	clock.Advance(60 * time.Second)
	d.triggerResourceSampler()
	check("60s: none start while the node sample runs", 2)
	run()
	clock.Advance(10 * time.Second)
	d.triggerResourceSampler()
	check("70s: both start once nothing runs", 2)
	run()
	clock.Advance(10 * time.Second)
	d.triggerResourceSampler()
	check("80s: none start inside the cadence", 0)
}

// TestTickWhileOffT6 is the resource_sampler row: a tick samples only with the patrol on.
func TestTickWhileOffT6(t *testing.T) {
	t.Parallel()
	for on := range 2 { // 0: the patrol off, 1: on
		d, fake, _ := newSamplerDaemon(t, t.TempDir(), clockwork.NewFakeClockAt(time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)), &DaemonPatrolConfig{Patrols: &PatrolsConfig{ResourceSampler: &PatrolConfig{Enabled: on == 1}}})
		d.diskMaint.dispatch = func(func()) {}
		d.triggerResourceSampler()
		if fake.ticks != on {
			t.Errorf("patrol on=%d: samples read = %d, want %d", on, fake.ticks, on)
		}
	}
}
