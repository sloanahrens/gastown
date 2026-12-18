package bdgateway

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// driveHeapWatch buffers one tick per reading and runs the watch on this goroutine.
// The reader cancels the watch on the last reading, so the call returns after every
// tick, and the context bound stops a watch that never returns.
func driveHeapWatch(t *testing.T, readings []uint64, writeErr func(call int) error) (writes []int, logs []string) {
	ctx, cancel := context.WithTimeout(t.Context(), peakLogBound)
	defer cancel()
	ticks := make(chan time.Time, len(readings))
	for i := range readings {
		ticks <- time.Unix(int64(i), 0)
	}
	reads := 0
	heapInUse := func() uint64 {
		reads++
		if reads == len(readings) {
			cancel()
		}
		return readings[reads-1]
	}
	writeProfile := func() error {
		writes = append(writes, reads-1)
		return writeErr(len(writes))
	}
	logf := func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	RunHeapWatch(ctx, ticks, heapInUse, 100, writeProfile, logf)
	if reads != len(readings) {
		t.Fatalf("the watch read the heap %d times for %d ticks", reads, len(readings))
	}
	return writes, logs
}

// TestHeapWatch: the writer is called on the reading that first rises over the
// threshold of 100, not while the heap stays over, and again after a reading at
// or under it followed by one over it.
func TestHeapWatch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		readings []uint64
		want     []int
	}{
		{"never over writes nothing", []uint64{10, 50, 100}, nil},
		{"one rise writes once", []uint64{50, 150, 160, 170}, []int{1}},
		{"at the threshold is not over", []uint64{100, 100, 101}, []int{2}},
		{"a fall and a rise again writes again", []uint64{150, 50, 150}, []int{0, 2}},
		{"each rise writes once", []uint64{150, 160, 40, 170, 30, 180}, []int{0, 3, 5}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			writes, logs := driveHeapWatch(t, tc.readings, func(int) error { return nil })
			if !slices.Equal(writes, tc.want) || len(logs) != 0 {
				t.Errorf("writer calls at readings %v, want %v; log lines %q, want none", writes, tc.want, logs)
			}
		})
	}
}

// TestHeapWatchWriteFails: a failed write is logged once, in one line naming the
// error, and the next crossing still calls the writer.
func TestHeapWatchWriteFails(t *testing.T) {
	t.Parallel()
	writes, logs := driveHeapWatch(t, []uint64{150, 50, 150}, func(call int) error {
		if call == 1 {
			return errors.New("disk full")
		}
		return nil
	})
	if want := []int{0, 2}; !slices.Equal(writes, want) {
		t.Errorf("writer calls at readings %v, want %v: a failed write must not stop the next crossing", writes, want)
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "disk full") || strings.Contains(logs[0], "\n") {
		t.Errorf("log lines = %q, want one line naming the write error", logs)
	}
}

// TestHeapWatchClosedTicks: once the ticks channel is closed after two buffered
// ticks, the watch reads the heap twice and returns rather than spinning on the
// closed channel. The bound fails the test if the watch is still running.
func TestHeapWatchClosedTicks(t *testing.T) {
	t.Parallel()
	bound, cancelBound := context.WithTimeout(t.Context(), peakLogBound)
	defer cancelBound()
	runCtx, cancelRun := context.WithCancel(t.Context())
	defer cancelRun()
	ticks := make(chan time.Time, 2)
	ticks <- time.Time{}
	ticks <- time.Time{}
	close(ticks)
	reads := 0
	heapInUse := func() uint64 {
		reads++
		return 0
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		RunHeapWatch(runCtx, ticks, heapInUse, 100, func() error { return nil }, func(string, ...any) {})
	}()
	select {
	case <-done:
	case <-bound.Done():
		t.Fatal("RunHeapWatch did not return after its ticks channel closed")
	}
	if reads != 2 {
		t.Errorf("the watch read the heap %d times for two ticks, want 2", reads)
	}
}
