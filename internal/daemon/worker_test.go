package daemon

import (
	"context"
	"errors"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// TestRigWorkerPoolConcurrencyLimit verifies that the pool never runs more than
// the configured number of rigs simultaneously: the first maxWorkers rigs hold
// their slots until all of them are in, and no rig beyond them may start.
func TestRigWorkerPoolConcurrencyLimit(t *testing.T) {
	t.Parallel()
	const (
		numRigs    = 20
		maxWorkers = 5
	)

	pool := newRigWorkerPool(maxWorkers, 10*time.Second, nil)

	var active, peak, ran atomic.Int64
	full := make(chan struct{})
	var fullOnce sync.Once
	release := make(chan struct{})

	rigs := make([]string, numRigs)
	for i := range rigs {
		rigs[i] = "rig"
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		pool.runPerRig(context.Background(), rigs, func(ctx context.Context, rigName string) error {
			cur := active.Add(1)
			for {
				p := peak.Load()
				if cur <= p || peak.CompareAndSwap(p, cur) {
					break
				}
			}
			if cur == maxWorkers {
				fullOnce.Do(func() { close(full) })
			}
			<-release // hold the slot until the pool is full
			active.Add(-1)
			ran.Add(1)
			return nil
		})
	}()

	<-full
	close(release)
	<-done

	if got := peak.Load(); got != maxWorkers {
		t.Errorf("peak concurrency %d, want exactly the limit %d", got, maxWorkers)
	}
	if got := ran.Load(); got != numRigs {
		t.Errorf("ran %d rigs, want %d", got, numRigs)
	}
}

// TestRigWorkerPoolContextTimeout verifies that per-rig context timeouts fire:
// rigs that never finish are each cancelled, and runPerRig returns.
func TestRigWorkerPoolContextTimeout(t *testing.T) {
	t.Parallel()
	const numRigs = 5

	pool := newRigWorkerPool(numRigs, 50*time.Millisecond, nil)

	var cancelled atomic.Int64
	rigs := make([]string, numRigs)
	for i := range rigs {
		rigs[i] = "rig"
	}

	pool.runPerRig(context.Background(), rigs, func(ctx context.Context, _ string) error {
		<-ctx.Done() // never finishes on its own
		cancelled.Add(1)
		return ctx.Err()
	})

	if got := cancelled.Load(); got != numRigs {
		t.Errorf("cancelled %d rigs, want all %d by their timeout", got, numRigs)
	}
}

// TestRigWorkerPoolSlowRigDoesNotBlockOthers verifies that one slow rig does not
// prevent the remaining rigs from completing: the slow rig waits for the fast
// ones, which a pool that ran it first and alone would never let happen
// before its own timeout.
func TestRigWorkerPoolSlowRigDoesNotBlockOthers(t *testing.T) {
	t.Parallel()
	const slowRig = "slow-rig"

	pool := newRigWorkerPool(10, time.Minute, nil)

	var fastDone atomic.Int64
	allFast := make(chan struct{})
	var slowSawFast atomic.Bool

	rigs := []string{slowRig, "fast-1", "fast-2", "fast-3", "fast-4"}
	pool.runPerRig(context.Background(), rigs, func(ctx context.Context, rigName string) error {
		if rigName == slowRig {
			select {
			case <-allFast:
				slowSawFast.Store(true)
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if fastDone.Add(1) == 4 {
			close(allFast)
		}
		return nil
	})

	if got := fastDone.Load(); got != 4 {
		t.Errorf("expected 4 fast rigs to complete, got %d", got)
	}
	if !slowSawFast.Load() {
		t.Error("the fast rigs did not finish while the slow rig was still running")
	}
}

// TestRigWorkerPoolOnPanic: the daemon's wiring records a pool panic once, under patrol:rig_worker_pool.
func TestRigWorkerPoolOnPanic(t *testing.T) {
	t.Parallel()
	d := &Daemon{
		logger:  log.New(&lockedBuffer{}, "", 0),
		rigPool: newRigWorkerPool(1, time.Second, nil),
	}
	d.wireRigPoolPanic()
	d.rigPool.onPanic("pool boom")

	if recs := d.heartbeatPanics.since(time.Time{}); len(recs) != 1 || recs[0].step != "patrol:rig_worker_pool" || recs[0].value != "pool boom" {
		t.Fatalf("%s: records = %+v, want one patrol:rig_worker_pool record holding %q", t.Name(), recs, "pool boom")
	}
}

// TestPatrolGuardRigWorkerPool: a panic in one rig's fn is recovered and handed to
// onPanic once, while the other rig's fn still runs and runPerRig returns (gt-u78x2k).
func TestPatrolGuardRigWorkerPool(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		pool := newRigWorkerPool(2, time.Second, nil)
		var recovered []any // written before runPerRig's wg.Wait returns, so read unlocked
		pool.onPanic = func(r any) { recovered = append(recovered, r) }
		var healthyRan atomic.Int64
		pool.runPerRig(context.Background(), []string{"boom-rig", "ok-rig"}, func(_ context.Context, rigName string) error {
			if rigName == "boom-rig" {
				panic("rig boom")
			}
			healthyRan.Add(1)
			return nil
		})
		if len(recovered) != 1 || recovered[0] != "rig boom" {
			t.Fatalf("%s: onPanic got %v, want one call with %q", t.Name(), recovered, "rig boom")
		}
		if got := healthyRan.Load(); got != 1 {
			t.Errorf("%s: healthy rig ran %d times, want 1", t.Name(), got)
		}
	})
}

// TestPatrolGuardRigWorkerPoolCounts: a panic in a rig's fn counts as that rig's error in the
// summary line and is logged once; a panic and an error in different rigs count as two (gt-wjqtpr).
func TestPatrolGuardRigWorkerPoolCounts(t *testing.T) {
	t.Parallel()
	t.Run("panicking rig counted once", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var buf lockedBuffer
			var ran atomic.Int64
			// One slot: ok-rig runs only if the panicking rig released its slot.
			pool := newRigWorkerPool(1, time.Second, log.New(&buf, "", 0))
			pool.runPerRig(context.Background(), []string{"boom-rig", "ok-rig"}, func(_ context.Context, rigName string) error {
				if rigName == "boom-rig" {
					panic("rig boom")
				}
				ran.Add(1)
				return nil
			})
			if out := buf.String(); !strings.Contains(out, "1/2 rig(s) had errors") || strings.Count(out, "panicked: rig boom") != 1 || ran.Load() != 1 {
				t.Fatalf("%s: log = %q, ok-rig ran %d times; want summary 1/2, one panic line, ok-rig once", t.Name(), out, ran.Load())
			}
		})
	})
	t.Run("panic and error count as two", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var buf lockedBuffer
			pool := newRigWorkerPool(2, time.Second, log.New(&buf, "", 0))
			pool.runPerRig(context.Background(), []string{"boom-rig", "err-rig"}, func(_ context.Context, rigName string) error {
				if rigName == "boom-rig" {
					panic("rig boom")
				}
				return errors.New("rig failed")
			})
			if out := buf.String(); !strings.Contains(out, "2/2 rig(s) had errors") {
				t.Fatalf("%s: log = %q, want summary 2/2", t.Name(), out)
			}
		})
	})
}
