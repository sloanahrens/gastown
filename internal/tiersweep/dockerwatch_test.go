package tiersweep

import (
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

// TestWatchDockerEventsSpansJoinAndRecover: three ticks and a stop make four
// reads whose spans join end to end; the read that exits 1 leaves its span to
// the next read and is counted once.
func TestWatchDockerEventsSpansJoinAndRecover(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var spans [][2]int64
		codes, clock := []int{0, 1, 0, 0}, []int64{10, 20, 30, 40}
		read := func(since, until time.Time) int {
			spans = append(spans, [2]int64{since.Unix(), until.Unix()})
			return codes[len(spans)-1]
		}
		now := func() time.Time {
			c := clock[0]
			clock = clock[1:]
			return time.Unix(c, 0)
		}
		tick := make(chan time.Time)
		stop := watchDockerEvents(read, tick, now, time.Unix(0, 0))
		for i := 0; i < 3; i++ {
			tick <- time.Time{}
		}
		failed := stop()
		want := [][2]int64{{0, 10}, {10, 20}, {10, 30}, {30, 40}}
		if failed != 1 || !slices.Equal(spans, want) {
			t.Fatalf("stop() = %d failed reads, spans %v; want 1, %v", failed, spans, want)
		}
	})
}
