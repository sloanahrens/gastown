package bdgateway

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"
)

// peakLogBound bounds every wait in these tests: the goroutine must take a tick
// or answer its context well inside it, so a missed tick fails here rather than
// hanging the suite.
const peakLogBound = 5 * time.Second

// memZero is the mem line for a zero reading.
const memZero = "mem: heap_alloc 0 MiB, heap_inuse 0 MiB, heap_idle 0 MiB, heap_released 0 MiB, stack 0 MiB, sys 0 MiB, gc 0, goroutines 0"

// TestRunPeakLogWritesOnlyBusyMinutes: a tick whose window peak is above zero
// writes its slots line and then its mem line; a tick with a zero peak writes
// neither, and its window is still taken so the next busy tick reports only its
// own peak.
func TestRunPeakLogWritesOnlyBusyMinutes(t *testing.T) {
	t.Parallel()
	bound, cancelBound := context.WithTimeout(t.Context(), peakLogBound)
	defer cancelBound()
	runCtx, cancelRun := context.WithCancel(t.Context())
	defer cancelRun()
	ticks, lines, done := make(chan time.Time), make(chan string, 4), make(chan struct{})
	// Each reading is peak, in flight, capacity and refused, one per tick.
	readings := [][4]uint64{{3, 1, 8, 2}, {0, 0, 8, 2}, {5, 2, 8, 3}}
	takes := 0
	take := func() (peak, inFlight, capacity, refused uint64) {
		r := readings[takes]
		takes++
		return r[0], r[1], r[2], r[3]
	}
	mem := func() MemReading { return MemReading{} }
	logf := func(format string, args ...any) { lines <- fmt.Sprintf(format, args...) }
	go func() {
		defer close(done)
		RunPeakLog(runCtx, ticks, take, mem, logf)
	}()
	tick := func() {
		select {
		case ticks <- time.Time{}:
		case <-bound.Done():
			t.Fatalf("RunPeakLog did not take tick %d within the test's bound", takes)
		}
	}
	next := func() string {
		select {
		case line := <-lines:
			return line
		case <-bound.Done():
			t.Fatalf("RunPeakLog wrote no line for tick %d within the test's bound", takes)
		}
		return ""
	}

	tick()
	if got, want := next(), "slots: peak 3 of 8 in the last minute, 1 in flight now, 2 refused since start"; got != want {
		t.Errorf("the busy tick's line = %q, want %q", got, want)
	}
	if got := next(); got != memZero {
		t.Errorf("the busy tick's mem line = %q, want %q", got, memZero)
	}
	// The idle tick writes nothing: the next line the test reads is the third
	// reading's, and no line can overtake it since the loop finishes a tick
	// before it takes the next one.
	tick()
	tick()
	if got, want := next(), "slots: peak 5 of 8 in the last minute, 2 in flight now, 3 refused since start"; got != want {
		t.Errorf("the line after the idle tick = %q, want the next busy tick's %q", got, want)
	}
	if got := next(); got != memZero {
		t.Errorf("the next busy tick's mem line = %q, want %q", got, memZero)
	}
	cancelRun()
	select {
	case <-done:
	case <-bound.Done():
		t.Fatal("RunPeakLog did not return after its context ended")
	}
	if takes != len(readings) {
		t.Errorf("take ran %d times for %d ticks, want once per tick", takes, len(readings))
	}
	select {
	case line := <-lines:
		t.Errorf("RunPeakLog wrote %q for a tick with a zero peak, want no line", line)
	default:
	}
}

// runOneTick returns the lines RunPeakLog writes for one tick. The tick is
// preloaded and the run is canceled from take, so the loop returns on its next
// select with no goroutine or wait.
func runOneTick(take func() (uint64, uint64, uint64, uint64), mem func() MemReading) []string {
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ticks := make(chan time.Time, 1)
	ticks <- time.Time{}
	var got []string
	logf := func(format string, args ...any) { got = append(got, fmt.Sprintf(format, args...)) }
	RunPeakLog(runCtx, ticks, func() (uint64, uint64, uint64, uint64) {
		defer cancel()
		return take()
	}, mem, logf)
	return got
}

// TestRunPeakLogBusyTickWritesSlotsThenMemLine: a busy tick writes the slots line
// and then the mem line, each memory figure in whole MiB (1.5 MiB reads as 1).
func TestRunPeakLogBusyTickWritesSlotsThenMemLine(t *testing.T) {
	t.Parallel()
	reading := MemReading{HeapAlloc: 5<<20 + 1<<19, HeapInuse: 2 << 20, HeapIdle: 1 << 20, HeapReleased: 1<<20 - 1, StackInuse: 3<<20 + 1, Sys: 9 << 20, NumGC: 7, Goroutines: 12}
	got := runOneTick(func() (uint64, uint64, uint64, uint64) { return 3, 1, 8, 2 }, func() MemReading { return reading })
	want := []string{"slots: peak 3 of 8 in the last minute, 1 in flight now, 2 refused since start",
		"mem: heap_alloc 5 MiB, heap_inuse 2 MiB, heap_idle 1 MiB, heap_released 0 MiB, stack 3 MiB, sys 9 MiB, gc 7, goroutines 12"}
	if !slices.Equal(got, want) {
		t.Errorf("the busy tick wrote %q, want the slots line then the mem line %q", got, want)
	}
}

// TestRunPeakLogIdleTickWritesNoLineAndReadsNoMemory: a tick with a zero peak
// writes neither line and does not call the memory reading.
func TestRunPeakLogIdleTickWritesNoLineAndReadsNoMemory(t *testing.T) {
	t.Parallel()
	reads := 0
	got := runOneTick(func() (uint64, uint64, uint64, uint64) { return 0, 0, 8, 0 },
		func() MemReading { reads++; return MemReading{} })
	if len(got) != 0 || reads != 0 {
		t.Errorf("an idle tick wrote %q and read memory %d times, want no line and no read", got, reads)
	}
}

// TestRunPeakLogStopsWithItsContext: with no tick ever sent, an ending context
// returns the goroutine rather than leaving it waiting on the ticks channel.
func TestRunPeakLogStopsWithItsContext(t *testing.T) {
	t.Parallel()
	bound, cancelBound := context.WithTimeout(t.Context(), peakLogBound)
	defer cancelBound()
	runCtx, cancelRun := context.WithCancel(t.Context())
	defer cancelRun()
	done := make(chan struct{})
	go func() {
		defer close(done)
		RunPeakLog(runCtx, make(chan time.Time),
			func() (uint64, uint64, uint64, uint64) { return 0, 0, 0, 0 },
			func() MemReading { return MemReading{} },
			func(string, ...any) {})
	}()
	cancelRun()
	select {
	case <-done:
	case <-bound.Done():
		t.Fatal("RunPeakLog did not return after its context ended")
	}
}
