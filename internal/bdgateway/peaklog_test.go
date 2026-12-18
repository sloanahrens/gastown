package bdgateway

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
)

// peakLogBound bounds every wait in these tests: the goroutine must take a tick
// or answer its context well inside it, so a missed tick fails here rather than
// hanging the suite.
const peakLogBound = 5 * time.Second

// TestRunPeakLogWritesOnlyBusyMinutes: busy ticks write slots, mem and children lines; idle ticks write none but still take both windows and call no mem reading.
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
	childCalls := 0
	reading := MemReading{HeapAlloc: 5<<20 + 1<<19, HeapInuse: 2 << 20, HeapIdle: 1 << 20, HeapReleased: 1<<20 - 1, StackInuse: 3<<20 + 1, Sys: 9 << 20, NumGC: 7, Goroutines: 12}
	wantMem := "mem: heap_alloc 5 MiB, heap_inuse 2 MiB, heap_idle 1 MiB, heap_released 0 MiB, stack 3 MiB, sys 9 MiB, gc 7, goroutines 12"
	memCalls := 0
	logf := func(format string, args ...any) { lines <- fmt.Sprintf(format, args...) }
	go func() {
		defer close(done)
		RunPeakLog(runCtx, ticks, take, func() MemReading { memCalls++; return reading }, func() (uint64, uint64, uint64) { childCalls++; return 0, 0, 0 }, logf)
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
	if got := next(); got != wantMem {
		t.Errorf("the busy tick's mem line = %q, want %q", got, wantMem)
	}
	next() // the busy tick's children line, asserted in TestRunPeakLogChildrenLine
	// The idle tick writes nothing: the next line the test reads is the third
	// reading's, and no line can overtake it since the loop finishes a tick
	// before it takes the next one.
	tick()
	tick()
	if got, want := next(), "slots: peak 5 of 8 in the last minute, 2 in flight now, 3 refused since start"; got != want {
		t.Errorf("the line after the idle tick = %q, want the next busy tick's %q", got, want)
	}
	if got := next(); got != wantMem {
		t.Errorf("the next busy tick's mem line = %q, want %q", got, wantMem)
	}
	next() // the next busy tick's children line
	cancelRun()
	select {
	case <-done:
	case <-bound.Done():
		t.Fatal("RunPeakLog did not return after its context ended")
	}
	if takes != len(readings) || childCalls != len(readings) {
		t.Errorf("take ran %d and children ran %d times for %d ticks, want once per tick", takes, childCalls, len(readings))
	}
	if memCalls != 2 {
		t.Errorf("the memory reading ran %d times for %d ticks, want 2 (busy ticks only)", memCalls, len(readings))
	}
	select {
	case line := <-lines:
		t.Errorf("RunPeakLog wrote %q for a tick with a zero peak, want no line", line)
	default:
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
			func() (uint64, uint64, uint64) { return 0, 0, 0 },
			func(string, ...any) {})
	}()
	cancelRun()
	select {
	case <-done:
	case <-bound.Done():
		t.Fatal("RunPeakLog did not return after its context ended")
	}
}

// TestRunPeakLogChildrenLine: a busy tick's children line follows its mem line, reporting peak and sum in MiB truncated under 1 MiB.
func TestRunPeakLogChildrenLine(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name                 string
		peakKB, sumKB, calls uint64
		want                 string
	}{
		{"peak and sum in MiB", 1536, 4098, 2, "children: peak 1 MiB, sum of the minute's 2 calls 4 MiB"},
		{"window under 1 MiB", 1023, 900, 1, "children: peak 0 MiB, sum of the minute's 1 calls 0 MiB"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), peakLogBound)
			defer cancel()
			ticks, lines := make(chan time.Time), make(chan string, 3)
			go RunPeakLog(ctx, ticks,
				func() (uint64, uint64, uint64, uint64) { return 1, 0, 8, 0 },
				func() MemReading { return MemReading{} },
				func() (uint64, uint64, uint64) { return tt.peakKB, tt.sumKB, tt.calls },
				func(format string, args ...any) { lines <- fmt.Sprintf(format, args...) })
			select {
			case ticks <- time.Time{}:
			case <-ctx.Done():
				t.Fatal("RunPeakLog did not take the tick within the test's bound")
			}
			for i := 0; i < 3; i++ {
				select {
				case line := <-lines:
					if i == 1 && !strings.HasPrefix(line, "mem: ") {
						t.Errorf("the second line = %q, want the mem line before the children line", line)
					}
					if i == 2 && line != tt.want {
						t.Errorf("the children line = %q, want %q", line, tt.want)
					}
				case <-ctx.Done():
					t.Fatalf("RunPeakLog wrote %d lines, want 3 within the test's bound", i)
				}
			}
		})
	}
}

// TestMemReadingOf: each runtime.MemStats field lands in its own MemReading
// field and the goroutine count passes through as an int.
func TestMemReadingOf(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		m          runtime.MemStats
		goroutines int
		want       MemReading
	}{
		{"distinct fields", runtime.MemStats{HeapAlloc: 1, HeapInuse: 2, HeapIdle: 3, HeapReleased: 4, StackInuse: 5, Sys: 6, NumGC: 7}, 8,
			MemReading{HeapAlloc: 1, HeapInuse: 2, HeapIdle: 3, HeapReleased: 4, StackInuse: 5, Sys: 6, NumGC: 7, Goroutines: 8}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := MemReadingOf(tt.m, tt.goroutines); got != tt.want {
				t.Errorf("MemReadingOf(%+v, %d) = %+v, want %+v", tt.m, tt.goroutines, got, tt.want)
			}
		})
	}
}
