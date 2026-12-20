package daemon

import (
	"sync"
	"sync/atomic"
	"time"
)

// peopleEaterFlight keeps the people_eater patrol to one tick at a time and
// lets the daemon's stop wait for a running tick, bounded (gt-1s9tey).
type peopleEaterFlight struct {
	running atomic.Bool
	cycles  sync.WaitGroup
	// waitMu stays read-locked until a Wait's cycles.Wait goroutine returns,
	// so a winning Begin cannot Add while that Wait is still inside Wait.
	waitMu sync.RWMutex
}

// Begin starts a tick unless one runs and reports whether it won; a winning
// Begin owes one End.
func (f *peopleEaterFlight) Begin() bool {
	if !f.running.CompareAndSwap(false, true) {
		return false
	}
	f.waitMu.Lock()
	f.cycles.Add(1)
	f.waitMu.Unlock()
	return true
}

// End finishes the tick a winning Begin started; call it once per winning
// Begin.
func (f *peopleEaterFlight) End() {
	f.cycles.Done()
	f.running.Store(false)
}

// Wait reports whether the running ticks finish before bound passes.
func (f *peopleEaterFlight) Wait(bound time.Duration) bool {
	f.waitMu.RLock()
	done := make(chan struct{})
	go func() {
		f.cycles.Wait()
		f.waitMu.RUnlock()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(bound):
		return false
	}
}
