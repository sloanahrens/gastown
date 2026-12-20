package daemon

import (
	"sync"
	"sync/atomic"
	"time"
)

// peopleEaterFlight admits one people_eater tick at a time; the daemon's stop
// waits on it, bounded (gt-1s9tey). It starts no goroutine.
type peopleEaterFlight struct {
	running atomic.Bool
	mu      sync.Mutex
	done    chan struct{}
}

// Begin starts a tick unless one runs and reports whether it won. End must be
// called exactly once for each Begin that returned true.
func (f *peopleEaterFlight) Begin() bool {
	if !f.running.CompareAndSwap(false, true) {
		return false
	}
	f.mu.Lock()
	f.done = make(chan struct{})
	f.mu.Unlock()
	return true
}

// End closes the running tick's done channel, then clears running.
func (f *peopleEaterFlight) End() {
	f.mu.Lock()
	close(f.done)
	f.mu.Unlock()
	f.running.Store(false)
}

// Drained reports whether the running tick ends before bound passes; with no
// tick it returns true at once.
func (f *peopleEaterFlight) Drained(bound time.Duration) bool {
	f.mu.Lock()
	done := f.done
	f.mu.Unlock()
	if done == nil {
		return true
	}
	select {
	case <-done:
		return true
	case <-time.After(bound):
		return false
	}
}
