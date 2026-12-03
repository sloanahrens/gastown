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

// firstOrRecord returns the kept cause, or, when none is kept, keeps err and
// returns it as the first cause. Keeping and choosing the winner are one step
// under the mutex, so every concurrent caller reports the one cause kept. A nil
// err keeps nothing and reports the kept cause, or nil when none is kept.
func (v *doltVerdict) firstOrRecord(err error) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.err != nil {
		return v.err
	}
	v.err = err
	return err
}

// record keeps err when no error is kept yet. A nil error, or any error after
// the first, changes nothing.
func (v *doltVerdict) record(err error) { _ = v.firstOrRecord(err) }

// current returns the first kept error, or nil when none has been recorded.
func (v *doltVerdict) current() error {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.err
}
