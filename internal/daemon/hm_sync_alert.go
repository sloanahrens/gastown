package daemon

// hm_sync_alert is the attention half of the hm-sync plugin, not of a patrol (gt-z6qre.16):
// after every sync it reads `hm status --json`, asks the hmsync evaluator
// whether any configured source is stale or failing, and raises or clears hmsync:stale (its open flag is keyed by that alert).
// Without it a sync that has been failing for days is one log line per interval
// that nobody reads.
//
// A status the plugin cannot read raises the same alert with the unreadable
// detail instead of leaving the last readable verdict standing: an unreadable
// index is an unknown, and an unknown is never healthy.
//
// The open flag lives in memory, keyed by the health check rather than rebuilt from
// the open escalations at boot: a restart forgets it and re-raises an open
// alert once, which costs a repeat rather than a silence.

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/steveyegge/gastown/internal/hmsync"
)

const (
	// hmSyncAlertSource is the source the stale-sources alert carries: the
	// health check that read the status.
	hmSyncAlertSource = "hm_sync"

	// hmSyncHealthyReason is what a clear records, so the operator reading the
	// closed escalation sees the health check's verdict rather than an empty reason.
	hmSyncHealthyReason = "hm sync healthy"

	// hmSyncStatusTimeout bounds one status read. It reads an index the sync
	// just wrote, so a read still running after a minute is stuck.
	hmSyncStatusTimeout = time.Minute

	// hmSyncStatusArg and hmSyncStatusJSON are the arguments that make the
	// command report its sources instead of syncing them.
	hmSyncStatusArg  = "status"
	hmSyncStatusJSON = "--json"

	// hmSyncProblemsNamed and hmSyncProblemMaxRunes bound an unhealthy alert's
	// problems: how many it names and how long each may be.
	hmSyncProblemsNamed   = 3
	hmSyncProblemMaxRunes = 200
)

// hmSyncAlertState is what the health check knows of hmsync:stale. The zero value is
// unknown, which is the state after a boot.
type hmSyncAlertState int

const (
	// hmSyncAlertUnknown: an alert an earlier run raised may still be open, and
	// the health check does not read that back.
	hmSyncAlertUnknown hmSyncAlertState = iota
	// hmSyncAlertClosed: the health check last saw the alert cleared or never raised.
	hmSyncAlertClosed
	// hmSyncAlertOpen: the health check raised the alert and has not cleared it.
	hmSyncAlertOpen
)

// hmSyncAlerts is the health check's memory of whether hmsync:stale is open, and the
// two functions that carry it. A test replaces the functions with recorders;
// the nil ones are the daemon's alert helpers, resolved per call so a Daemon
// built as a literal needs no wiring.
type hmSyncAlerts struct {
	mu    sync.Mutex
	state hmSyncAlertState
	// raise delivers the alert; nil is d.escalateAlertErr.
	raise func(key, source, message string) error
	// clearFn closes it; nil is d.clearAlertsErr.
	clearFn func(reason string, keys ...string) error
}

// current returns what the health check knows of the alert.
func (a *hmSyncAlerts) current() hmSyncAlertState {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.state
}

// mark records what the health check now knows of the alert.
func (a *hmSyncAlerts) mark(state hmSyncAlertState) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.state = state
}

// raiseHMSyncAlert delivers the stale-sources alert. The caller branches on the
// outcome: an alert recorded as raised when it never arrived closes the retry
// that would have delivered it.
func (d *Daemon) raiseHMSyncAlert(message string) error {
	raise := d.hmSyncAlerts.raise
	if raise == nil {
		raise = d.escalateAlertErr
	}
	return raise(hmsync.AlertKey, hmSyncAlertSource, message)
}

// clearHMSyncAlert closes the stale-sources alert under the same key it was
// raised with, and only that key.
func (d *Daemon) clearHMSyncAlert() error {
	clearFn := d.hmSyncAlerts.clearFn
	if clearFn == nil {
		clearFn = d.clearAlertsErr
	}
	return clearFn(hmSyncHealthyReason, hmsync.AlertKey)
}

// checkHMSyncHealth reads the status once and applies the alert change it calls
// for. It runs after every sync attempt, a failed one included: the sync that
// just failed is exactly when the sources are most likely stale.
func (d *Daemon) checkHMSyncHealth() {
	verdict, unreadable := d.hmSyncVerdict()
	if unreadable && !verdict.Raise {
		// The alert is already open, so nothing changes, but its detail is now
		// an older reading and the operator should see why it stopped updating.
		d.logger.Printf("hm_sync: %s stays open: %s", hmsync.AlertKey, verdict.Detail)
	}
	d.applyHMSyncVerdict(verdict)
}

// hmSyncVerdict runs `hm status --json` through the health check's run seam and
// returns the change the evaluator calls for, with whether the status was
// unreadable at all. A run that fails or output that does not parse raises
// unless the alert is already open, so an unreadable status is reported once
// rather than every interval. A non-zero run naming a down source is clean; one
// naming none is unhealthy, and its alert names the problems the report lists.
func (d *Daemon) hmSyncVerdict() (hmsync.Verdict, bool) {
	state := d.hmSyncAlerts.current()

	ctx, cancel := d.hmSyncStatusContext()
	defer cancel()

	command := hmSyncCommand()
	out, err := d.hmSyncSeamsOf().run(ctx, command, hmSyncStatusArg, hmSyncStatusJSON)
	if err != nil && d.shuttingDown() {
		// The daemon is stopping, so the run was cut short, not failed. Raising
		// now would report a status the health check never read.
		return hmsync.Verdict{}, false
	}
	sources, perr := hmsync.ParseStatus(out)
	if perr == nil && (err == nil || hmSyncHasDownSource(sources)) {
		return hmSyncEvaluate(sources, state), false
	}
	if perr == nil {
		// The report reads and names no down source: hm exited non-zero for a
		// problem it lists, which is the status, not an unreadable one.
		return hmsync.Verdict{
			Raise:  state != hmSyncAlertOpen,
			Detail: hmSyncUnhealthyDetail(hmsync.Problems(out), err),
		}, false
	}
	if err == nil {
		err = perr
	}
	// The detail names the failure and never the command's output, which can
	// hold a path only the operator owns.
	return hmsync.Verdict{
		Raise:  state != hmSyncAlertOpen,
		Detail: fmt.Sprintf("hm status unreadable: %v", err),
	}, true
}

// hmSyncUnhealthyDetail names the first problems of a readable report whose run
// exited non-zero, each flattened onto one line and cut; with none it names the
// run's error.
func hmSyncUnhealthyDetail(problems []string, err error) string {
	var named []string
	for _, p := range problems {
		r := []rune(strings.Join(strings.Fields(p), " "))
		if len(r) == 0 || len(named) == hmSyncProblemsNamed {
			continue
		}
		named = append(named, string(r[:min(len(r), hmSyncProblemMaxRunes)]))
	}
	if len(named) == 0 {
		return fmt.Sprintf("hm status unhealthy: %v", err)
	}
	return "hm status unhealthy: " + strings.Join(named, "; ")
}

// hmSyncHasDownSource reports whether a configured source is stale or failing.
func hmSyncHasDownSource(sources []hmsync.Source) bool {
	for _, s := range sources {
		if s.Configured && (s.Stale || s.Failing) {
			return true
		}
	}
	return false
}

// hmSyncEvaluate applies the evaluator to a readable status. The evaluator
// clears only an alert the caller knows is open, so after a boot a healthy read
// would never close an alert an earlier run left open. Unknown therefore clears
// on any healthy read: a clear with nothing open is a no-op.
func hmSyncEvaluate(sources []hmsync.Source, state hmSyncAlertState) hmsync.Verdict {
	if state != hmSyncAlertUnknown {
		return hmsync.Evaluate(sources, state == hmSyncAlertOpen)
	}
	v := hmsync.Evaluate(sources, false)
	if !v.Raise {
		v.Clear = true
	}
	return v
}

// applyHMSyncVerdict raises and clears the alert the verdict calls for, and
// records only the change that landed. A raise the notifier refused leaves the
// alert closed, so the next pass raises it again rather than treating a silence
// as an open alert; a clear that failed leaves it open for the same reason.
func (d *Daemon) applyHMSyncVerdict(v hmsync.Verdict) {
	switch {
	case v.Raise:
		if err := d.raiseHMSyncAlert(v.Detail); err != nil {
			d.logger.Printf("hm_sync: alert %s was not delivered: %v", hmsync.AlertKey, err)
			return
		}
		d.hmSyncAlerts.mark(hmSyncAlertOpen)
		d.logger.Printf("hm_sync: raised %s: %s", hmsync.AlertKey, v.Detail)
	case v.Clear:
		if err := d.clearHMSyncAlert(); err != nil {
			d.logger.Printf("hm_sync: alert %s was not cleared: %v", hmsync.AlertKey, err)
			return // not known closed, and the next pass clears it again
		}
		d.hmSyncAlerts.mark(hmSyncAlertClosed)
		d.logger.Printf("hm_sync: cleared %s: %s", hmsync.AlertKey, v.Detail)
	}
}

// hmSyncStatusContext bounds one status read and stops it when the daemon shuts
// down. The caller must cancel it: that is what releases the timer.
func (d *Daemon) hmSyncStatusContext() (context.Context, context.CancelFunc) {
	ctx := d.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(ctx, hmSyncStatusTimeout)
}
