package daemon

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/steveyegge/gastown/internal/land"
)

// gateRunThrottleTimeout bounds the runner throttle read on the landing path.
const gateRunThrottleTimeout = 5 * time.Second

// gateRunLogFailure is the last failed append to the gate-run log, kept for the
// gate-run-log attention item: a failure sets it, the next success clears it. Every
// rig's landing worker records through one, so it is guarded. It is ONE
// daemon-wide slot: a success from any rig clears a failure another rig recorded,
// and a daemon restart drops it while the log may still be broken, so the item is an
// alarm that the log failed lately, not a durable record of it.
type gateRunLogFailure struct {
	mu  sync.Mutex
	msg string
}

// record notes the outcome of one append: nil clears the failure, an error replaces it.
func (g *gateRunLogFailure) record(err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.msg = ""
	if err != nil {
		g.msg = err.Error()
	}
}

// last is the last failure's text, empty when the last append succeeded.
func (g *gateRunLogFailure) last() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.msg
}

// NewGateRunRecorder returns the landing worker's gate run recorder, which fills the row's runner throttle counters and pressure stall totals and appends it, writing -1 for each when its read fails, passes its deadline, or the row's Runner is one it does not know. report, when set, is told the outcome of each append. onPanic, when set, is handed a panic in either read (nil is allowed; the daemon passes the hook from gateRunPanicHook, which records patrol:gate_run_recorder). A panic is recovered and read as a failed read, so the run is still appended with -1 totals.
func NewGateRunRecorder(exec func(context.Context, ...string) (string, error), townRoot string, logf func(string, ...any), report func(error), onPanic func(r any)) func(land.GateRun) {
	return newGateRunRecorder(exec, townRoot, logf, gateRunThrottleTimeout, report, onPanic)
}

// gateRunPanicHook is the onPanic the landing worker hands NewGateRunRecorder: a panic
// recovered from the runner throttle or pressure read is recorded under patrol:gate_run_recorder,
// the step the heartbeat-step-panic item names.
func (d *Daemon) gateRunPanicHook() func(r any) {
	return func(r any) { d.noteHeartbeatStepPanic("patrol:gate_run_recorder", r) }
}

// gateRunnerPodLabels maps a row's Runner label to the pod label of the runner that ran the job; a runner not in it has no pod this recorder reads.
var gateRunnerPodLabels = map[string]string{"ci-base": ciCacheGateRunner.podLabel(), "ci-aux": ciCacheAuxRunner.podLabel()}

// newGateRunRecorder is NewGateRunRecorder with the read deadline injected. onPanic, when set, is handed a panic in the throttle or pressure read (nil is allowed), which is recovered and read as a failed read, so the run is still appended with -1 counters. A failed read and a failed append are each logged, and neither blocks the caller.
func newGateRunRecorder(exec func(context.Context, ...string) (string, error), townRoot string, logf func(string, ...any), throttleTimeout time.Duration, report func(error), onPanic func(r any)) func(land.GateRun) {
	if logf == nil {
		logf = log.Printf
	}
	return func(run land.GateRun) {
		label, known := gateRunnerPodLabels[run.Runner]
		if !known {
			logf("gate run recorder: no runner is known for %q", run.Runner)
			run.RunnerPeriods, run.RunnerThrottled, run.RunnerThrottledUsec, run.RunnerUsageUsec = -1, -1, -1, -1
		} else {
			run.RunnerPeriods, run.RunnerThrottled, run.RunnerThrottledUsec, run.RunnerUsageUsec = runnerCounters(exec, logf, throttleTimeout, onPanic, label)
		}
		run.RunnerCPUSomeUsec, run.RunnerCPUFullUsec, run.RunnerMemorySomeUsec, run.RunnerMemoryFullUsec = -1, -1, -1, -1
		if run.RunnerPeriods >= 0 { // -1 means the throttle read failed or was not taken; a parsed nr_periods is never negative
			run.RunnerCPUSomeUsec, run.RunnerCPUFullUsec, run.RunnerMemorySomeUsec, run.RunnerMemoryFullUsec = runnerPressure(exec, logf, throttleTimeout, onPanic, label)
		}
		err := land.AppendGateRun(townRoot, run)
		if err != nil {
			logf("gate run recorder: appending the run for %s: %v", run.Bead, err)
		}
		if report != nil {
			report(err)
		}
	}
}

// runnerCounters reads the runner throttle under throttleTimeout, returning -1
// for each counter when the read fails or outlives the bound: -1 marks a reading
// not taken and never reads as a real zero. The read runs beside the bound, so a
// reader that ignores the context is abandoned, not waited on.
func runnerCounters(exec func(context.Context, ...string) (string, error), logf func(string, ...any), throttleTimeout time.Duration, onPanic func(r any), podLabel string) (periods, throttled, throttledUsec, usageUsec int64) {
	ctx, cancel := context.WithTimeout(context.Background(), throttleTimeout)
	defer cancel()
	type reading struct {
		t   RunnerThrottle
		err error
	}
	read := make(chan reading, 1) // buffered: an abandoned read can still end
	go func() {
		completed := false
		// The answer needs the panic value, which only recover yields, so one defer
		// does both: it answers the caller first, then hands the panic to onPanic.
		// The caller logs the failure, so the panic is logged once.
		defer func() {
			r := recover()
			if completed || r == nil {
				return
			}
			read <- reading{err: fmt.Errorf("panic: %v", r)}
			if onPanic != nil {
				onPanic(r)
			}
		}()
		t, err := ReadRunnerThrottle(ctx, exec, podLabel)
		read <- reading{t, err}
		completed = true
	}()
	select {
	case r := <-read:
		if r.err != nil {
			logf("gate run recorder: reading the runner throttle: %v", r.err)
			return -1, -1, -1, -1
		}
		return r.t.Periods, r.t.Throttled, r.t.ThrottledUsec, r.t.UsageUsec
	case <-ctx.Done():
		logf("gate run recorder: the runner throttle read abandoned at its %s bound: %v", throttleTimeout, ctx.Err())
		return -1, -1, -1, -1
	}
}

// runnerPressure reads the runner's four pressure stall totals under its own bound, answering -1 in each when the read fails, overruns the bound or panics.
func runnerPressure(exec func(context.Context, ...string) (string, error), logf func(string, ...any), timeout time.Duration, onPanic func(r any), podLabel string) (cpuSome, cpuFull, memorySome, memoryFull int64) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	type reading struct {
		p   RunnerPressure
		err error
	}
	read := make(chan reading, 1) // buffered: an abandoned read can still end
	go func() {
		defer func() { // answer the caller first, then hand the panic to onPanic; the caller logs it once
			if r := recover(); r != nil {
				read <- reading{err: fmt.Errorf("panic: %v", r)}
				if onPanic != nil {
					onPanic(r)
				}
			}
		}()
		p, err := ReadRunnerPressure(ctx, exec, podLabel)
		read <- reading{p, err}
	}()
	select {
	case r := <-read:
		if r.err != nil {
			logf("gate run recorder: reading the runner pressure: %v", r.err)
			return -1, -1, -1, -1
		}
		if r.p.UnknownLines > 0 {
			logf("gate run recorder: runner pressure: %d unknown line(s)", r.p.UnknownLines)
		}
		return r.p.CPUSome, r.p.CPUFull, r.p.MemorySome, r.p.MemoryFull
	case <-ctx.Done():
		logf("gate run recorder: reading the runner pressure: %v", ctx.Err())
		return -1, -1, -1, -1
	}
}
