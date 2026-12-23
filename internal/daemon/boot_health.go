package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jonboulle/clockwork"
)

// bootProbe is one named check that a piece of infrastructure is answering.
// Check returns nil once the thing answers. An error, a panic, or a run that
// outlasts the health's timeout all count as not answering.
type bootProbe struct {
	Name  string
	Check func(ctx context.Context) error
}

// bootHealth says which probes are not answering yet. It latches: after one
// call in which every probe answered, Unhealthy returns "" for the life of the
// value and runs no probe again, so an outage after boot is not treated as
// boot. The probe set is the caller's, and an empty set is healthy at once. A
// pod has no container engine, so its caller builds the set without a Docker
// probe.
type bootHealth struct {
	probes  []bootProbe
	timeout time.Duration

	// clock times each probe's wait. newBootHealth sets the real clock; a test
	// sets a fake one, so the test decides when a probe times out.
	clock clockwork.Clock

	// onPanic reports a panic in the helper to the gate's daemon; nil records nothing.
	onPanic func(r any)
	// logf logs a panic in the helper; nil logs nothing.
	logf func(format string, v ...any)

	// running[i] is set while probe i's last run is still inside its Check. A
	// probe that never returns keeps its flag, so a later call counts it as not
	// answering instead of starting another goroutine for it.
	running []atomic.Bool

	mu      sync.Mutex
	healthy bool
}

// newBootHealth returns a bootHealth over probes, each given timeout to answer.
// The timeout must be positive: the caller sets it, and a zero or negative one
// would race each probe against the timer.
func newBootHealth(probes []bootProbe, timeout time.Duration) (*bootHealth, error) {
	if timeout <= 0 {
		return nil, errors.New("boot health: timeout must be positive")
	}
	return &bootHealth{
		probes:  probes,
		timeout: timeout,
		clock:   clockwork.NewRealClock(),
		running: make([]atomic.Bool, len(probes)),
	}, nil
}

// wireBootHealthPanic records a boot health panic as a patrol:boot_health step panic on d.
func (d *Daemon) wireBootHealthPanic() {
	hb, ok := d.bootGate.health.(*bootHealth)
	if !ok {
		d.logger.Printf("boot health: the gate's health is not a *bootHealth, so the panic hook is not wired")
		return
	}
	hb.logf = d.logger.Printf
	hb.onPanic = func(r any) { d.noteHeartbeatStepPanic("patrol:boot_health", r) }
}

// Unhealthy returns "" once every probe has answered. Otherwise it returns
// "waiting for " followed by the names of the probes that have not, sorted and
// comma-joined. The probes run in parallel, so one call waits at most one
// timeout. The lock is held across the probes, so concurrent callers see one
// sequence: waiting answers, then "" for good, never "" followed by a waiting
// answer.
func (b *bootHealth) Unhealthy(ctx context.Context) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.healthy {
		return ""
	}
	answering := make([]bool, len(b.probes))
	var wg sync.WaitGroup
	for i := range b.probes {
		wg.Add(1)
		go func() {
			// Registered after wg.Done, so it runs first: a panic is recovered and reported
			// before the waiter is released. answering[i] stays false, so the boot gate fails closed.
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					if b.logf != nil {
						b.logf("boot health: the wait on probe %s panicked and reads as not answering: %s", b.probes[i].Name, tierSweepScrubCause(fmt.Sprint(r)))
					}
					if b.onPanic != nil {
						b.onPanic(r)
					}
				}
			}()
			answering[i] = b.answers(ctx, i)
		}()
	}
	wg.Wait()
	var waiting []string
	for i, p := range b.probes {
		if !answering[i] {
			waiting = append(waiting, p.Name)
		}
	}
	if len(waiting) == 0 {
		b.healthy = true
		return ""
	}
	slices.Sort(waiting)
	return "waiting for " + strings.Join(waiting, ", ")
}

// answers runs probe i and reports whether it answered within the timeout. The
// probe runs in its own goroutine, and at most one goroutine runs a given probe:
// while a hung run is still inside its Check, answers returns false at once and
// starts nothing. The channel is buffered, so the goroutine exits when the probe
// does, even after the caller has stopped waiting. The probe gets ctx, and one
// that honors it returns early; the timeout bounds the rest.
func (b *bootHealth) answers(ctx context.Context, i int) bool {
	if !b.running[i].CompareAndSwap(false, true) {
		return false
	}
	done := make(chan bool, 1)
	go func() {
		answered := false
		defer func() {
			// A panic leaves answered false: a probe that panics is not answering.
			if r := recover(); r != nil {
				answered = false
				b.reportProbePanic(i, r)
			}
			b.running[i].Store(false)
			done <- answered
		}()
		answered = b.probes[i].Check(ctx) == nil
	}()
	timer := b.clock.NewTimer(b.timeout)
	defer timer.Stop()
	select {
	case ok := <-done:
		return ok
	case <-timer.Chan():
		return false
	}
}

// reportProbePanic logs and reports probe i's panic. A panicking hook must not skip the result.
func (b *bootHealth) reportProbePanic(i int, r any) {
	defer func() { _ = recover() }()
	if b.logf != nil {
		b.logf("boot health: probe %s panicked and reads as not answering: %s", b.probes[i].Name, tierSweepScrubCause(fmt.Sprint(r)))
	}
	if b.onPanic != nil {
		b.onPanic(r)
	}
}
