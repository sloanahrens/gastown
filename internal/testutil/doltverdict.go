package testutil

import "sync"

// doltVerdict is the first failure the shared test Dolt server produced in this
// test process. Later tests read it and fail at once, instead of each waiting
// out its own timeouts against a server already known to be down.
type doltVerdict struct {
	mu  sync.Mutex
	err error
}

// sharedDoltVerdict is the process's one verdict.
var sharedDoltVerdict doltVerdict

// record keeps err when no error is kept yet. A nil error, or any error after
// the first, changes nothing.
func (v *doltVerdict) record(err error) {
	if err == nil {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.err == nil {
		v.err = err
	}
}

// current returns the first kept error, or nil when none has been recorded.
func (v *doltVerdict) current() error {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.err
}
