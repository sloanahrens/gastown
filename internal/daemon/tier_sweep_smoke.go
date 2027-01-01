package daemon

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/sweeprunner"
)

// SweepSmokeRecord is what the daemon's startup smoke launch proved about
// launching the sweeper: the outcome, the first line of the error when it
// failed, when the launch was classified, and the daemon start it belongs to,
// so the verify probe can tell a stale record from this daemon's.
type SweepSmokeRecord struct {
	Time        time.Time `json:"time"`
	DaemonStart time.Time `json:"daemon_start"`
	Outcome     string    `json:"outcome"`
	Detail      string    `json:"detail"`
}

type sweepSmokeRecord = SweepSmokeRecord

// classifySweepSmoke names the outcome a sweep launch reported: busy while a
// sweep Job of the rig holds the claim guard, declined when the capacity
// preflight refused it, failed with the error's first line as Detail, and
// started otherwise. It fills only Outcome and Detail; the caller stamps Time
// and DaemonStart.
func classifySweepSmoke(l tierSweepLaunch) sweepSmokeRecord {
	var busy *sweeprunner.ActiveJob
	if errors.As(l.err, &busy) {
		return sweepSmokeRecord{Outcome: "busy"}
	}
	if l.declined {
		return sweepSmokeRecord{Outcome: "declined"}
	}
	if l.err != nil {
		detail, _, _ := strings.Cut(l.err.Error(), "\n")
		return sweepSmokeRecord{Outcome: "failed", Detail: detail}
	}
	return sweepSmokeRecord{Outcome: "started"}
}

// sweepSmokeLaunch launches the rig's first sweep stage the runner takes and
// reports the outcome without waiting for the run. A sweep marked
// in flight younger than the run budget is reported busy without launching, as
// is a launch the capacity preflight declined while another configured sweep
// rig's mark is young. The stop runs once the launch returns, except
// for a busy launch: it created nothing, and its stop could end the run already
// going.
func (d *Daemon) sweepSmokeLaunch(ctx context.Context, rig string) sweepSmokeRecord {
	now := d.clk().Now()
	// A mark outlives a cycle its daemon died under, and its Job's output claims
	// wait for the resumed cycle; a launch here would remove them
	// first. An unreadable mark is logged and the launch goes on.
	if mark, err := readTierSweepInFlight(d.config.TownRoot, rig); err == nil && tierSweepMarkYoung(mark, now) {
		return sweepSmokeRecord{Time: now, Outcome: "busy", Detail: "a sweep of " + mark.SHA + " is still marked in flight"}
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		d.logger.Printf("tier_sweep: mark not read, launching the smoke: %v", err)
	}
	l, runID := d.sweepSmokeRun(ctx, rig)
	rec := classifySweepSmoke(l)
	removed := false
	if l.stop != nil && rec.Outcome != "busy" {
		l.stop()
		removed = true
	}
	// A launch the capacity preflight declined because another rig's sweep holds
	// the node is that sweep working, not a fault in the smoke.
	if rec.Outcome == "declined" {
		if detail, ok := d.sweepSmokeDeclinedBesideASweep(rig, now); ok {
			rec.Outcome, rec.Detail = "busy", detail
		}
	}
	rec.Time = d.clk().Now()
	// Only a launch that reached the runner has a run to name.
	if runID != "" {
		line := "tier_sweep: start-up launch smoke: " + rig + ": run " + runID + " " + rec.Outcome
		if rec.Detail != "" {
			line += " (" + rec.Detail + ")"
		}
		how := "; run not removed"
		if removed {
			how = "; run removed"
		}
		d.logger.Print(line + how)
		// The step output is the only place a failed launch's own message is
		// kept: the outcome line carries the error's first line alone, which
		// said only "the run did not start".
		if rec.Outcome == "failed" && l.output != "" {
			d.logger.Print("tier_sweep: start-up launch smoke: " + rig + ": run " + runID + " failed; last lines:\n" + lastLines(l.output))
		}
	} else if rec.Outcome == "failed" {
		// No run id to name; a failed outcome still belongs beside the launch lines.
		line := "tier_sweep: start-up launch smoke: " + rig + ": failed"
		if rec.Detail != "" {
			line += " (" + rec.Detail + ")"
		}
		d.logger.Print(line)
	}
	return rec
}

// sweepSmokeDeclinedBesideASweep names a configured sweep rig, other than the
// smoked one, whose young in-flight mark explains a declined launch: its sweep
// holds the node the preflight found short. No young mark, an old
// one, or an unreadable one (logged) leaves the decline standing.
func (d *Daemon) sweepSmokeDeclinedBesideASweep(rig string, now time.Time) (string, bool) {
	for _, r := range tierSweepRigs(d.patrol(), d.getKnownRigs()) {
		// The smoked rig's own mark was read before the launch.
		if r == rig {
			continue
		}
		mark, err := readTierSweepInFlight(d.config.TownRoot, r)
		if err == nil {
			if tierSweepMarkYoung(mark, now) {
				return "a sweep of " + mark.SHA + " is in flight on " + r, true
			}
			continue
		}
		if !errors.Is(err, fs.ErrNotExist) {
			d.logger.Printf("tier_sweep: mark of %s not read, the declined launch stands: %v", r, err)
		}
	}
	return "", false
}

// sweepSmokeRun renders each sweep stage at origin/main and launches the first
// the runner takes off the host, returning the run id it launched ("" when no
// launch was reached). A stage the config keeps on the host has no Spec. A
// failure before the launch is a failed launch that created nothing.
func (d *Daemon) sweepSmokeRun(ctx context.Context, rig string) (tierSweepLaunch, string) {
	sha, err := d.tierSweepLocalMain(rig)
	if err != nil {
		return tierSweepLaunch{exitCode: -1, err: err}, ""
	}
	for _, st := range tierSweepStages(rig) {
		st.tested = sha
		spec, offHost, err := d.tierSweepRunnerSpec(st)
		if err != nil {
			return tierSweepLaunch{exitCode: -1, err: err}, ""
		}
		if offHost {
			launch := d.tierSweepSeams.launch
			if launch == nil {
				launch = d.tierSweepLaunchRunner
			}
			spec = sweepSmokeSpec(spec)
			return launch(ctx, st, spec), spec.RunID
		}
	}
	return tierSweepLaunch{exitCode: -1, err: errors.New("no runner is configured for the rig's sweep")}, ""
}

// sweepSmokeSpec gives the smoke a run of its own: the rendered spec's RunID
// gains a "-smoke" suffix and its OutDir moves to that name beside the sweep's.
// A running sweep's Job is then never this run's Job, so the claim guard refuses
// it as a foreign Job (busy) instead of the smoke adopting that run and taking
// it down.
func sweepSmokeSpec(spec sweeprunner.Spec) sweeprunner.Spec {
	spec.RunID += "-smoke"
	spec.OutDir = filepath.Join(filepath.Dir(spec.OutDir), spec.RunID)
	return spec
}

// sweepSmokeUnderGuard launches the smoke holding tierSweepRunning, the guard a
// cycle single-flights with (tier_sweep.go), and releases it after the launch
// and its stop. A cycle holding the guard is not run beside — both fill the
// rig's one repo claim and sync pod — so the smoke launches nothing and records
// busy, leaving the cycle to the heartbeat's retry.
func (d *Daemon) sweepSmokeUnderGuard(ctx context.Context, rig string) sweepSmokeRecord {
	now := d.clk().Now()
	if !d.tierSweepRunning.CompareAndSwap(false, true) {
		return sweepSmokeRecord{Time: now, Outcome: "busy", Detail: "a sweep cycle holds the guard"}
	}
	// The start a cycle would stamp: the smoke holds the guard the same way.
	d.tierSweepStartedAt.Store(now.UnixNano())
	defer d.tierSweepRunning.Store(false)
	return d.sweepSmokeLaunch(ctx, rig)
}

// sweepSmokeRecordPath is the file the startup smoke launch's record is written
// to under the town root, read by the verify probe.
func sweepSmokeRecordPath(townRoot string) string {
	return filepath.Join(constants.TownRuntimePath(townRoot), "tier-sweep", "launch-smoke.json")
}

// sweepSmokeWaitBound bounds how long waitForSweepSmoke waits for the start-time
// smoke launch; one that does not stop is left behind rather than holding the
// caller.
const sweepSmokeWaitBound = 5 * time.Second

// startSweepSmoke runs the smoke launch in its own goroutine, tracked by
// d.sweepSmoke so waitForSweepSmoke can join it; the launch never holds up the
// start.
func (d *Daemon) startSweepSmoke(daemonStart time.Time) {
	d.sweepSmoke.Add(1)
	go func() {
		defer d.sweepSmoke.Done()
		// Registered after Done, so it runs before Done: the panic record exists
		// before waitForSweepSmoke's Wait returns.
		defer d.recoverPatrolPanic("tier_sweep_smoke")
		d.recordSweepSmokeAtStart(d.ctx, daemonStart)
	}()
}

// waitForSweepSmoke waits for the start-time smoke launch for at most the bound
// and says so when it gives up, following waitForAttention
// (attention_background.go). The launch starts once, at startup, so unlike the
// attention tick there is no late start to refuse.
func (d *Daemon) waitForSweepSmoke() {
	done := make(chan struct{})
	go func() {
		d.sweepSmoke.Wait()
		close(done)
	}()
	if d.sweepSmokeWaitBegun != nil {
		d.sweepSmokeWaitBegun()
	}
	bound := d.sweepSmokeWait
	if bound <= 0 {
		bound = sweepSmokeWaitBound
	}
	timer := time.NewTimer(bound)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		d.logger.Printf("tier_sweep: launch smoke: still running %s after the wait; going on without it", bound)
	}
}

// sweepSmokeDeclineRetryStep is the pause between attempts of a start-up smoke
// launch the capacity preflight declined; sweepSmokeDeclineRetryWindow is how
// long attempts go on, under the five minutes verify waits for the record.
const (
	sweepSmokeDeclineRetryStep   = 15 * time.Second
	sweepSmokeDeclineRetryWindow = 3 * time.Minute
)

// waitSweepSmokeRetry waits one retry step on the daemon's clock, returning
// false at once when ctx has ended so a stopping daemon is not held up.
func (d *Daemon) waitSweepSmokeRetry(ctx context.Context) bool {
	t := d.clk().NewTimer(sweepSmokeDeclineRetryStep)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.Chan():
	}
	// A timer that fired beside an ending context must not launch again.
	select {
	case <-ctx.Done():
		return false
	default:
		return true
	}
}

// recordSweepSmokeAtStart launches the smoke for the first rig when tier_sweep
// is active with a runner, retrying a declined launch each retry step until the
// window passes, and writes the record stamped with the daemon's start once
// with the last outcome; an ending context stops the wait. startSweepSmoke runs
// it in its own goroutine so the start is never held up, logging write errors.
func (d *Daemon) recordSweepSmokeAtStart(ctx context.Context, daemonStart time.Time) {
	if d.patrolOffReason("tier_sweep") != "" || tierSweepRunnerConfig(d.patrol()) == nil {
		return
	}
	rigs := tierSweepRigs(d.patrol(), d.getKnownRigs())
	if len(rigs) == 0 {
		return
	}
	first := d.clk().Now()
	rec := d.sweepSmokeUnderGuard(ctx, rigs[0])
	// The guard is released after each attempt; a cycle taking it makes the next outcome busy.
	for rec.Outcome == "declined" && d.clk().Now().Sub(first) < sweepSmokeDeclineRetryWindow {
		if !d.waitSweepSmokeRetry(ctx) || d.clk().Now().Sub(first) >= sweepSmokeDeclineRetryWindow {
			break
		}
		rec = d.sweepSmokeUnderGuard(ctx, rigs[0])
	}
	rec.DaemonStart = daemonStart
	if err := atomicfile.EnsureDirAndWriteJSON(sweepSmokeRecordPath(d.config.TownRoot), rec); err != nil {
		d.logger.Printf("tier_sweep: launch smoke record not written: %v", err)
	}
}
