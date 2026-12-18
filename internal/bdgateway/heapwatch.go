package bdgateway

import (
	"context"
	"time"
)

// RunHeapWatch calls writeProfile on the tick where the heap in use first reads
// over threshold after a reading at or under it; a failed write is logged once.
// It returns when ctx ends or ticks is closed.
func RunHeapWatch(ctx context.Context, ticks <-chan time.Time, heapInUse func() uint64, threshold uint64, writeProfile func() error, logf func(format string, args ...any)) {
	over := false
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-ticks:
			if !ok {
				return
			}
			reading := heapInUse()
			rising := reading > threshold && !over
			over = reading > threshold
			if !rising {
				continue
			}
			if err := writeProfile(); err != nil {
				logf("heap watch: profile write failed at %d bytes in use over the %d threshold: %v", reading, threshold, err)
			}
		}
	}
}
