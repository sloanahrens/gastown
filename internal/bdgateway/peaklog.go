package bdgateway

import (
	"context"
	"runtime"
	"time"
)

// MemReading is the Go runtime's memory at one read: the byte counts from
// runtime.MemStats, the GC count and the goroutine count.
type MemReading struct {
	HeapAlloc, HeapInuse, HeapIdle, HeapReleased, StackInuse, Sys uint64
	NumGC                                                         uint64
	Goroutines                                                    int
}

// MemReadingOf converts a runtime.MemStats reading and a goroutine count into
// a MemReading; it calls nothing from the runtime.
func MemReadingOf(m runtime.MemStats, goroutines int) MemReading {
	return MemReading{HeapAlloc: m.HeapAlloc, HeapInuse: m.HeapInuse, HeapIdle: m.HeapIdle,
		HeapReleased: m.HeapReleased, StackInuse: m.StackInuse, Sys: m.Sys,
		NumGC: uint64(m.NumGC), Goroutines: goroutines}
}

// RunPeakLog writes a slots line per busy minute with a mem line and a children
// line beside it, so the cap is tuned from data and the log shows server and child memory; it returns when ctx ends.
func RunPeakLog(ctx context.Context, ticks <-chan time.Time, take func() (peak, inFlight, capacity, refused uint64), mem func() MemReading, children func() (peakKB, sumKB, calls uint64), logf func(format string, args ...any)) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
			// take and children run on every tick, not only a busy one, so an idle minute ends its window here.
			peak, inFlight, capacity, refused := take()
			peakKB, sumKB, calls := children()
			if peak == 0 {
				continue
			}
			logf("slots: peak %d of %d in the last minute, %d in flight now, %d refused since start", peak, capacity, inFlight, refused)
			m := mem()
			logf("mem: heap_alloc %d MiB, heap_inuse %d MiB, heap_idle %d MiB, heap_released %d MiB, stack %d MiB, sys %d MiB, gc %d, goroutines %d",
				m.HeapAlloc>>20, m.HeapInuse>>20, m.HeapIdle>>20, m.HeapReleased>>20, m.StackInuse>>20, m.Sys>>20, m.NumGC, m.Goroutines)
			logf("children: peak %d MiB, sum of the minute's %d calls %d MiB", peakKB>>10, calls, sumKB>>10)
		}
	}
}
