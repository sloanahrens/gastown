package daemon

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/steveyegge/gastown/internal/resourcesampler"
	"github.com/steveyegge/gastown/internal/workspaceid"
)

// The resource_sampler patrol appends one row per host component every
// interval to <town>/.runtime/metrics/resources/<UTC date>.jsonl, the file the
// metrics snapshot's resources group reads. The sampler measures;
// this patrol only decides when the next tick runs. It also samples the
// control VM on the node container cadence: the daemon pod's /proc is the
// control VM's.
const defaultResourceSamplerInterval = resourcesampler.DefaultInterval

// minResourceSamplerInterval bounds how often a configured interval can sample:
// a shorter one only loads the host with ps.
const minResourceSamplerInterval = 5 * time.Second

// resourceSamplerTimeout bounds one sample, so a stuck ps cannot hold the
// daemon's select loop past it.
const resourceSamplerTimeout = 10 * time.Second

// resourceSamplerInterval is the period between two samples: the configured
// patrols.resource_sampler.interval, clamped up to minResourceSamplerInterval,
// or the sampler's default when the key is absent or does not parse.
func resourceSamplerInterval(config *DaemonPatrolConfig) time.Duration {
	if config != nil && config.Patrols != nil && config.Patrols.ResourceSampler != nil {
		if d, err := time.ParseDuration(config.Patrols.ResourceSampler.Interval); err == nil && d > 0 {
			return max(d, minResourceSamplerInterval)
		}
	}
	return defaultResourceSamplerInterval
}

// resourceTicker is the one call the patrol makes of a sampler, so a test can
// stand a fake in for the host's process list.
type resourceTicker interface {
	Tick(ctx context.Context) ([]resourcesampler.Row, error)
}

// newResourceSamplerFn builds the sampler a patrol ticks. Nil means the host's
// own: the real ps, the daemon's clock and the metrics directory.
type newResourceSamplerFn func(metricsDir string, clock resourcesampler.Clock, interval time.Duration) resourceTicker

// resourceSamplerPatrol paces the samples. The pacing is in memory, not in the
// daemon's persisted last-run record: that record's comparison rounds to the
// minute (patrol_last_run.go), and a sampler ticks faster than that. A restart
// costs one interval before the first sample, which is also when a new sampler
// has no previous tick to measure a CPU delta against.
type resourceSamplerPatrol struct {
	sampler  resourceTicker
	interval time.Duration
	last     time.Time

	runners     *runnerSampler
	runnersBusy atomic.Bool
	runnersLast time.Time

	bdgw     *bdgwRecorder
	bdgwBusy atomic.Bool

	nodeContainers     nodeContainerPrev
	nodeContainersBusy atomic.Bool
	nodeContainersLast time.Time

	// controlVM is the control VM reading of the last row written, the baseline
	// the next row's cpu_pct is measured from; nil before the first row.
	controlVM *resourcesampler.VMReading
}

// tick samples the host once when the last sample is due, and reports whether
// it did. Due is an interval less a tenth of it: the daemon's ticker delivers
// late by a little, and a strict interval would then skip every other sample.
func (p *resourceSamplerPatrol) tick(ctx context.Context, now time.Time) (bool, error) {
	if !p.last.IsZero() && now.Sub(p.last) < p.interval-p.interval/10 {
		return false, nil
	}
	p.last = now
	_, err := p.sampler.Tick(ctx)
	return true, err
}

// triggerResourceSampler runs one due sample. It runs on the sampler's own
// ticker (daemon.go): the general heartbeat is minutes apart, and a row's
// cpu_pct is the delta over the interval since the previous row.
func (d *Daemon) triggerResourceSampler() {
	if d.config == nil || !d.isPatrolActive("resource_sampler") {
		return
	}
	ctx := d.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, resourceSamplerTimeout)
	defer cancel()
	p := d.resourceSampler()
	if _, err := p.tick(ctx, d.clk().Now()); err != nil {
		d.logger.Printf("resource_sampler: %v", err)
	}
	d.triggerRunnerSampler(p, d.clk().Now())
	d.triggerNodeContainerSampler(p, d.clk().Now())
	d.triggerBDGWRecord(p)
}

// resourceSampler returns the patrol, building the sampler on first use.
func (d *Daemon) resourceSampler() *resourceSamplerPatrol {
	interval := resourceSamplerInterval(d.patrol())

	d.resourceSamplerMu.Lock()
	defer d.resourceSamplerMu.Unlock()
	if d.samplerPatrol == nil {
		build := d.newResourceSampler
		if build == nil {
			build = func(metricsDir string, clock resourcesampler.Clock, interval time.Duration) resourceTicker {
				return resourcesampler.New(metricsDir, d.config.TownRoot, resourcesampler.PSLister{}, clock, interval)
			}
		}
		d.samplerPatrol = &resourceSamplerPatrol{
			sampler:  build(filepath.Join(d.config.TownRoot, ".runtime", "metrics"), d.clk(), interval),
			interval: interval,
			runners:  newRunnerSampler(d),
			bdgw:     newBDGWRecorder(d),
		}
	}
	return d.samplerPatrol
}

// sampleNodeContainers hands the kept node readings to appendNodeContainerRows
// and keeps what it returns, so the next sample measures cpu_pct against this
// one.
func (p *resourceSamplerPatrol) sampleNodeContainers(ctx context.Context, d *Daemon) {
	p.nodeContainers = d.appendNodeContainerRows(ctx, p.nodeContainers)
}

// sampleControlVM builds one row from the control VM's proc files and appends it
// to the resource sampler file, keeping the reading as the next row's cpu_pct
// baseline. A nil controlVMRead samples nothing and logs nothing. A failed
// workspace map load, read or append logs one "control vm sample: " line and
// writes no row.
func (p *resourceSamplerPatrol) sampleControlVM(d *Daemon) {
	if d.controlVMRead == nil {
		return
	}
	workspaces, err := workspaceid.Load(d.config.TownRoot)
	if err != nil {
		d.logger.Printf("control vm sample: %v", err)
		return
	}
	now := d.clk().Now()
	row, reading, err := resourcesampler.ControlVMRow(d.controlVMRead, now, p.controlVM, workspaces)
	if err != nil {
		d.logger.Printf("control vm sample: %v", err)
		return
	}
	if err := resourcesampler.AppendRow(filepath.Join(d.config.TownRoot, ".runtime", "metrics"), row, now); err != nil {
		d.logger.Printf("control vm sample: %v", err)
		return
	}
	p.controlVM = &reading
}

// runnerSamplerTimeout bounds one runner tick, so a stuck kubectl cannot hold it.
const runnerSamplerTimeout = 50 * time.Second

// triggerRunnerSampler starts one runner tick, at least 54 seconds apart, never two at once.
func (d *Daemon) triggerRunnerSampler(p *resourceSamplerPatrol, now time.Time) {
	if !p.runnersLast.IsZero() && now.Sub(p.runnersLast) < 54*time.Second {
		return
	}
	if !p.runnersBusy.CompareAndSwap(false, true) {
		return
	}
	p.runnersLast = now
	d.diskMaintenanceSeams().dispatch(func() {
		defer p.runnersBusy.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), runnerSamplerTimeout)
		defer cancel()
		if err := p.runners.tick(ctx); err != nil {
			d.ciCacheTrimLogf("runner sampler tick", "runner sampler: %v", err)
		}
	})
}

// triggerNodeContainerSampler starts one node container sample and one
// control VM sample beside the runner tick: 54 seconds apart, never two at
// once, none without a control cluster.
func (d *Daemon) triggerNodeContainerSampler(p *resourceSamplerPatrol, now time.Time) {
	if _, configured, _ := ciCacheTrimContext(d.patrol()); !configured ||
		(!p.nodeContainersLast.IsZero() && now.Sub(p.nodeContainersLast) < 54*time.Second) {
		return
	}
	if !p.nodeContainersBusy.CompareAndSwap(false, true) {
		return
	}
	p.nodeContainersLast = now
	d.diskMaintenanceSeams().dispatch(func() {
		defer p.nodeContainersBusy.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), runnerSamplerTimeout)
		defer cancel()
		p.sampleNodeContainers(ctx, d)
		p.sampleControlVM(d)
	})
}
