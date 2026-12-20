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
}

func (f *peopleEaterFlight) Begin() bool {
	if !f.running.CompareAndSwap(false, true) {
		return false
	}
	f.cycles.Add(1)
	return true
}

func (f *peopleEaterFlight) End() {
	f.cycles.Done()
	f.running.Store(false)
}

// Wait reports whether the running ticks finish before bound passes.
func (f *peopleEaterFlight) Wait(bound time.Duration) bool {
	done := make(chan struct{})
	go func() {
		f.cycles.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(bound):
		return false
	}
}
