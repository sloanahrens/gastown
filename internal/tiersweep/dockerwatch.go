package tiersweep

import "time"

// watchDockerEvents reads the engine's events on every tick and once more in
// stop. Each read covers the span from the last read that succeeded to now, so
// the spans join end to end; a read that exits nonzero leaves its span to the
// next read. stop waits for the watcher and returns how many reads failed. The
// caller does not close tick: a closed tick would fire reads without end.
func watchDockerEvents(read func(since, until time.Time) int, tick <-chan time.Time, now func() time.Time, start time.Time) (stop func() int) {
	last, failed := start, 0
	readSpan := func() {
		if until := now(); read(last, until) != 0 {
			failed++
		} else {
			last = until
		}
	}
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-done:
				return
			case <-tick:
				readSpan()
			}
		}
	}()
	return func() int {
		close(done)
		<-stopped
		readSpan()
		return failed
	}
}
