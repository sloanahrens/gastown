package daemon

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
)

// A rig's operational state is assembled from two reads, and only the
// expensive one is memoized.
//
// Parked is the rig's record in mayor/rigs.json, read through the config
// kernel - a few small files - so it is evaluated on every call: parking a
// rig takes effect on the next evaluation rather than on the next expiry.
//
// The identity bead is global and synced - what `gt rig dock` writes - and
// reading it costs a bd subprocess, whose entire 60s budget
// (internal/beads.bdSubprocessTimeout) a CPU-starved host spends in full. One
// heartbeat evaluates it per rig from the patrol rig filters and the witness and
// refinery auto-starts, and that repetition per rig per call site is what
// stalled the heartbeat on a saturated host (gt-4nu3). So the bead read is
// memoized, for this long.
//
// Five minutes, not one: the memo is dropped early by the dock stamp that
// `gt rig dock` and `gt rig undock` write (internal/rig.DockStamp), so a dock
// through gt costs one extra read, and the window bounds only a label edited on
// the bead by hand. The cache census counted 7.7 of these reads a minute; nine
// rigs on this window make at most 1.8 (gt-z0dcj). (`gt rig dock` stops the
// rig's witness and refinery itself and drops the rig from the daemon patrol
// config's patrols, so this read is the backstop, not the mechanism.)
const rigOperationalCacheTTL = 5 * time.Minute

// A bead read that fails is memoized for this long instead.
//
// It fails closed either way - the rig is reported not operational and nothing
// is auto-started for it - so retrying sooner cannot start anything earlier:
// the next auto-start decision is the next heartbeat tick. What a retry does
// buy is another full 60s subprocess budget on a host that is already starved,
// which is the cost this bead is about. Holding the failure for a tick bounds
// the worst case at one read per rig per tick instead of one per call site. The
// escalation raised alongside it is what keeps the suppressed rig visible in the
// meantime.
const rigOperationalFailureCacheTTL = 3 * time.Minute

// A bead read that fails is retried once after this pause, before the failure
// is memoized or escalated: a store that does not answer for one read is often
// answering again a moment later. A read that timed out is not retried, because
// it has already spent its subprocess budget (gt-4nu3).
const rigStatusRetryDelay = 2 * time.Second

// rigBeadVerdict is what a rig's identity bead says about the rig's own state.
type rigBeadVerdict int

const (
	// rigBeadActive is a bead carrying no status label: nothing global says the
	// rig is stopped.
	rigBeadActive rigBeadVerdict = iota
	rigBeadDocked
)

// rigStatusAlertKey is the escalation fingerprint for one rig's unverifiable
// status. One key per rig is what keeps a failing host from filing a fresh
// alert on every heartbeat.
func rigStatusAlertKey(rigName string) string {
	return "rig-status:" + rigName
}

// rigStatusFailureCategory names why a rig's identity bead could not be read.
//
// The causes call for different responses - a timeout is a starved host, where
// the cost is the problem and the retry is bounded by the memo above; a missing
// bead is data, where every other surface that reads that bead will fail the
// same way - so the log line has to tell them apart instead of emitting the same
// "(assuming not operational)" for both (gt-4nu3).
func rigStatusFailureCategory(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "lookup timed out"
	case errors.Is(err, beads.ErrNotFound):
		return "rig bead missing"
	case beads.IsStoreUnavailable(err):
		// bd's store_unavailable exit (25): the database behind bd did not answer.
		return "store unavailable: the database behind bd did not answer"
	default:
		return "lookup failed"
	}
}

// rigBeadEntry is one memoized identity-bead read: the verdict it produced, or
// the category of the failure that kept it from producing one.
type rigBeadEntry struct {
	verdict   rigBeadVerdict
	failed    string // failure category when the read could not answer
	expiresAt time.Time
	// dockStamp is the dock stamp observed before this read, zero when it could
	// not be read: a newer one means gt docked or undocked the rig since
	// (internal/rig.DockStamp).
	dockStamp time.Time
	// alertOpen records that this rig's failure has an escalation standing, so
	// a later read that answers clears it rather than leaving the operator with
	// a stale alert for a rig that recovered.
	alertOpen bool
}

// rigDockStamp is a rig's dock stamp as the memo reads it: when gt last docked
// or undocked the rig (internal/rig.DockStamp), and whether that could be read at
// all. A stamp that could not be read vouches for nothing; get says what the memo
// does with it.
type rigDockStamp struct {
	at    time.Time
	known bool
}

// rigBeadStoreResult reports what storing an entry did to the rig's open
// escalation, so the caller raises or clears it outside the lock (both are
// subprocess work).
type rigBeadStoreResult struct {
	open  bool // a failure with no alert standing: raise one
	clear bool // an answering read for a rig whose failure had one
}

// rigOperationalCache memoizes identity-bead reads, and owns the escalation
// bookkeeping that goes with them. Concurrent by design: see the
// Daemon.rigOperational field for the goroutines that share it.
type rigOperationalCache struct {
	mu      sync.Mutex
	entries map[string]rigBeadEntry
	// escalations holds each rig's pending escalation work, in order; a rig is
	// listed only while its worker runs. See enqueueEscalation.
	escalations map[string][]func()
	// stampErrLogged holds, per rig, when its unreadable dock stamp was last
	// logged. See noteStampError.
	stampErrLogged map[string]time.Time
	// onPanic records a panic from escalation work; New sets it.
	onPanic func(r any)
}

// wireRigEscalationPanic records a panic from the escalation cache as the
// patrol:rig_escalations heartbeat step's panic (gt-ck92xj).
func (d *Daemon) wireRigEscalationPanic() {
	d.rigOperational.onPanic = func(r any) { d.noteHeartbeatStepPanic("patrol:rig_escalations", r) }
}

// get returns the memoized read for rigName when it is still fresh: inside the
// window, and not superseded by a dock stamp newer than the one the entry
// recorded.
//
// A stamp that cannot be read now does not cost the memo: the entry is served
// for the rest of its window, so a host that cannot stat the stamp pays the
// window's one read rather than one per call site. Nothing can change a rig's
// dock state without writing that stamp, so the window is the whole staleness
// bound in that case. An entry recorded while the stamp was unreadable holds the
// zero stamp, so the first stamp that reads again is newer and drops it.
func (c *rigOperationalCache) get(rigName string, now time.Time, at rigDockStamp) (rigBeadEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[rigName]
	if !ok || !now.Before(entry.expiresAt) {
		return rigBeadEntry{}, false
	}
	if at.known && at.at.After(entry.dockStamp) {
		return rigBeadEntry{}, false
	}
	return entry, true
}

// noteStampError reports whether rigName's unreadable dock stamp should be
// logged now: once per rig per window, so one tick's call sites do not repeat
// the line, and a stamp that stays unreadable keeps saying so on the
// evaluations where the window turns over.
func (c *rigOperationalCache) noteStampError(rigName string, now time.Time, window time.Duration) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stampErrLogged == nil {
		c.stampErrLogged = make(map[string]time.Time)
	}
	if last, ok := c.stampErrLogged[rigName]; ok && now.Before(last.Add(window)) {
		return false
	}
	c.stampErrLogged[rigName] = now
	return true
}

// store memoizes a bead read for rigName and reports the escalation the caller
// owes. failed is the failure category for a read that could not answer, and
// empty for one that did. at is the stamp observed before the read, which is
// what get compares against.
func (c *rigOperationalCache) store(rigName string, verdict rigBeadVerdict, failed string, ttl time.Duration, now time.Time, at rigDockStamp) rigBeadStoreResult {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]rigBeadEntry)
	}

	// One open alert per rig: a failure that follows a failure keeps the alert
	// it already has, and a read that answers closes it.
	var result rigBeadStoreResult
	alertWasOpen := false
	if previous, ok := c.entries[rigName]; ok {
		alertWasOpen = previous.alertOpen
	}
	switch {
	case alertWasOpen && failed == "":
		result.clear = true
	case !alertWasOpen && failed != "":
		result.open = true
	}

	c.entries[rigName] = rigBeadEntry{
		verdict:   verdict,
		failed:    failed,
		expiresAt: now.Add(ttl),
		dockStamp: at.at,
		alertOpen: failed != "" && (alertWasOpen || result.open),
	}
	return result
}

// escalationQueueDepth bounds how many escalations one rig may have pending.
// Reaching it means the rig is flapping faster than escalations drain, which is
// alert noise rather than a new condition.
const escalationQueueDepth = 8

// enqueueEscalation runs work on rigName's serial queue.
//
// A rig's raise and clear must not overtake each other. A clear that lands after
// a later raise closes the alert for a rig that is still failing, and a raise
// that lands after a clear leaves a healthy rig with an open alert; both calls
// are subprocess work (a raise makes one attempt at gt escalate) that runs off
// the caller's goroutine, so nothing else orders them.
// Work is queued in the order the cache asked for it, which is the order the
// conditions occurred in.
func (c *rigOperationalCache) enqueueEscalation(rigName string, logf func(string, ...interface{}), work func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.escalations == nil {
		c.escalations = make(map[string][]func())
	}
	pending, running := c.escalations[rigName]
	if len(pending) >= escalationQueueDepth {
		// Never silent: the failure itself still has its log line, and the next
		// failure episode raises again once this queue drains.
		logf("rig-status: escalation queue for %s is full (%d pending), dropping an escalation", rigName, escalationQueueDepth)
		return
	}
	c.escalations[rigName] = append(pending, work)
	if !running {
		go c.runEscalations(rigName, logf)
	}
}

// runEscalations is rigName's worker: it runs the rig's pending work in order
// and exits once the queue is empty, so no goroutine outlives the work it was
// started for.
func (c *rigOperationalCache) runEscalations(rigName string, logf func(string, ...interface{})) {
	for {
		c.mu.Lock()
		pending := c.escalations[rigName]
		if len(pending) == 0 {
			delete(c.escalations, rigName)
			c.mu.Unlock()
			return
		}
		work := pending[0]
		c.escalations[rigName] = pending[1:]
		c.mu.Unlock()
		c.runEscalationWork(rigName, logf, work)
	}
}

// runEscalationWork runs one queued escalation. A panic in it fails only that
// escalation: it is recorded through onPanic when set and logged, and the loop
// takes the next one. Unguarded, it would end the goroutine with the rig's queue
// still listed, so no worker would start again and every later escalation for the
// rig would sit queued and never be sent. Only this call is guarded: the queue
// locking around it stays unguarded, so a crash there is a crash and restart
// (gt-ztphl3).
func (c *rigOperationalCache) runEscalationWork(rigName string, logf func(string, ...interface{}), work func()) {
	defer func() {
		if r := recover(); r != nil {
			if c.onPanic != nil {
				c.onPanic(r)
			}
			logf("rig-status: an escalation for %s panicked and was not delivered: %s", rigName, tierSweepScrubCause(fmt.Sprint(r)))
		}
	}()
	work()
}

// waitRigStatusRetry waits out rigStatusRetryDelay before the retry of a failed
// identity-bead read: through rigStatusSleep when a test set one, on the daemon's
// clock otherwise.
func (d *Daemon) waitRigStatusRetry() {
	if d.rigStatusSleep != nil {
		d.rigStatusSleep(rigStatusRetryDelay)
		return
	}
	d.clk().Sleep(rigStatusRetryDelay)
}

// alertRigStatusUnverified escalates a rig whose docked/parked status cannot be
// read. This is the condition that keeps every agent for that rig from being
// auto-started, so it must not be visible only as a warning line in a log
// nobody reads while the rig sits dead (gt-4nu3).
func (d *Daemon) alertRigStatusUnverified(rigName, category string, err error) {
	alert := d.rigStatusAlert
	if alert == nil {
		return // zero-value Daemon (unit tests): no town to escalate into
	}
	message := fmt.Sprintf(
		"Rig %s: cannot verify docked/parked status (%s), so no agents are auto-started for it until a lookup succeeds.\n%v",
		rigName, category, err)
	// Escalate off the heartbeat goroutine: escalateAlert retries gt escalate
	// (each attempt a bd write of its own, up to three of them) against the very
	// host that is starving, and the heartbeat is what this memo exists to keep
	// moving.
	key := rigStatusAlertKey(rigName)
	d.rigOperational.enqueueEscalation(rigName, d.logger.Printf, func() {
		alert(key, "rig-status", message)
	})
}

// clearRigStatusUnverified closes the escalation for a rig whose status is
// readable again, so the alert does not outlive the condition it describes.
//
// The clear is driven by the cache entry that was open, not by "this read
// succeeded": clearing on every healthy read would add a `gt escalate clear`
// subprocess per rig per tick, which is the class of cost this file exists to
// remove. The cost of that choice is an alert raised before a daemon restart:
// the new process has no open entry to close, so that one stays until an
// operator sees the rig working again.
func (d *Daemon) clearRigStatusUnverified(rigName string) {
	clear := d.rigStatusClear
	if clear == nil {
		return
	}
	reason := fmt.Sprintf("rig %s docked/parked status readable again", rigName)
	key := rigStatusAlertKey(rigName)
	d.rigOperational.enqueueEscalation(rigName, d.logger.Printf, func() {
		clear(reason, key)
	})
}
