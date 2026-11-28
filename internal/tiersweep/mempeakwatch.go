package tiersweep

import "time"

// watchPeak reads once before returning, once per tick and once in stop, and
// reports the largest reading; a failed read makes stop return that first error
// and zero; a failed first read starts no goroutine. stop is called exactly once
// and waits for the watcher. The caller does not close tick: doing so ends sampling.
func watchPeak(read func() (int64, error), tick <-chan time.Time) (stop func() (int64, error)) {
	peak, firstErr := read()
	if firstErr != nil {
		return func() (int64, error) { return 0, firstErr }
	}
	done, stopped := make(chan struct{}), make(chan struct{})
	record := func(value int64, err error) {
		switch {
		case err != nil && firstErr == nil:
			firstErr = err
		case err == nil && value > peak:
			peak = value
		}
	}
	go func() {
		defer close(stopped)
		for {
			select {
			case <-done:
				return
			case _, ok := <-tick:
				if !ok {
					return
				}
			}
			record(read())
		}
	}()
	return func() (int64, error) {
		close(done)
		<-stopped
		record(read())
		if firstErr != nil {
			return 0, firstErr
		}
		return peak, nil
	}
}
