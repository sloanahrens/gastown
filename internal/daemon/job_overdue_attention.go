package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/config"
)

// JobReading is one maintenance job as the job-overdue collector reads it: the
// few fields of a jobs.Job the collector judges. internal/jobs imports this
// package, so the daemon cannot call jobs.List itself: the code that starts the
// daemon sets JobListSource from it and maps each job to a reading.
type JobReading struct {
	Name    string
	State   string
	Outcome string
	// LastRun is the job's last completion, the zero time when none is recorded.
	LastRun time.Time
	// Due is the recorded next-due time of the job's newest run, never a
	// cadence-derived one; the zero time when none is recorded (gt-clk042).
	Due     time.Time
	Cadence time.Duration
	// Grace is the slack the job's overdue check allows past its cadence, zero
	// when none is known.
	Grace time.Duration
}

// These are the states and the outcome internal/jobs spells, named here for
// the reason JobReading exists.
const (
	jobStateOverdue   = "overdue"
	jobStateNeverRun  = "never_run"
	jobStateNoCadence = "no_cadence"
	jobStateUnknown   = "unknown"
	jobOutcomeFailed  = "failed"
)

// jobOverdueListKey is the one item a list that cannot be read raises, so the
// queue never reads a broken read as a list with no overdue jobs (gt-1ytq9f).
const jobOverdueListKey = "job-overdue:list"

// jobOverdueWakePrefix is attention's wake key prefix, so the daemon that
// builds the key and the rule that reads it cannot drift (gt-liofkr).
const jobOverdueWakePrefix = attention.JobOverdueWakePrefix

// jobOverdueWakeJobs is the named table of maintenance jobs whose lapsed
// cadence the town cannot wait for: each raises the wake key once it has
// missed two cadences, so the overseer restarts it or finds what stopped it
// (gt-obe5qp). duty:backup is the reconciler's nightly backup duty row, which
// takes over the wake from the retired dolt_backup row (gt-tovu8m). The jobs
// list folds duty:backup and duty:town_state into nightly_backups when it holds
// both, so the wake reads nightly_backups then; duty:backup still names the
// wake when the record holds only the backup duty and nothing folds.
var jobOverdueWakeJobs = map[string]bool{
	"dolt_gc":         true,
	"duty:backup":     true,
	"nightly_backups": true,
}

// JobOverdueDutyGCPrefix names a per-database gc duty row; internal/jobs pins
// it so its rows and the daemon's wake key cannot drift (gt-n3cwnr).
const JobOverdueDutyGCPrefix = "duty:" + config.ReconcilerDutyGC + ":"

// specDispatchJobName is the job list's row for the spec dispatcher patrol.
const specDispatchJobName = "spec_dispatch"

// landingWorkerJobName is the job list's row for the landing worker.
const landingWorkerJobName = "landing_worker"

// updatePatrolJobName is the job list's row for the update patrol.
const updatePatrolJobName = "update"

// tierSweepJobName is the job list's row for the tier sweep patrol.
const tierSweepJobName = "tier_sweep"

// jobOverdueHoldGrace is how long the spec dispatcher may take to record a run
// before its lapsed cadence reads as overdue, counted from the town hold that
// lifted and from the daemon that started: the last run ages by the hold or the
// restart. It matches the least grace of internal/jobs (gt-87ot1n).
const jobOverdueHoldGrace = 10 * time.Minute

// JobListSource lists the town's maintenance jobs at now. It is nil until the
// daemon's start code sets it; the collector then raises nothing.
var JobListSource func(townRoot string, now time.Time) ([]JobReading, error)

// jobListFrom binds the daemon's town root into list, so the collector reads
// the jobs of the town the daemon runs in. A nil list stays nil: the collector
// then raises nothing.
func (d *Daemon) jobListFrom(list func(townRoot string, now time.Time) ([]JobReading, error)) func(time.Time) ([]JobReading, error) {
	if list == nil {
		return nil
	}
	root := d.config.TownRoot
	return func(now time.Time) ([]JobReading, error) { return list(root, now) }
}

// collectJobOverdue raises one item per job jobOverdueRaises admits; its key
// (jobOverdueKey) names the job, so one job has one item however many ticks it
// stays overdue or failed, and a job both overdue and failed raises one item,
// not two. The item clears on the tick after the job runs again and its
// outcome is no longer failed.
// A list that cannot be read raises one item keyed jobOverdueListKey naming
// the failure, and no error, so the item clears on the next tick the list
// reads. A job patrolOff reports off raises nothing: it is switched off, not
// overdue (gt-9r7i8p). A spec_dispatch reading that has not failed raises
// nothing while an operator hold parks its ticker: the hold stops the tick on
// purpose, so the job's lapsed cadence is the hold and not a fault
// (gt-h3s6hc), and for jobOverdueHoldGrace after the hold lifts (gt-87ot1n) or
// after the daemon starts (gt-mgdb77). A tier_sweep reading raises nothing
// while a configured sweep rig has a young in-flight mark: the cycle records
// its run when it ends, so a cycle longer than the cadence is its own work, not
// a fault (gt-yqd94y). An update reading raises nothing while the update
// patrol's latest decision is a fresh nothing due (updateNothingDueFresh): an
// idle town has nothing to roll (gt-bvr0cq). With no source wired it raises nothing.
// A landing_worker reading that has not failed is quiet under landing.hold (gt-7zmvjo).
func (s *attentionSources) collectJobOverdue(context.Context) ([]attention.Item, error) {
	if s.jobList == nil {
		return nil, nil
	}
	readings, err := s.jobList(s.now)
	if err != nil {
		return []attention.Item{{
			Key:      jobOverdueListKey,
			Kind:     attention.KindJobOverdue,
			Severity: attention.SeverityLow,
			Summary:  "maintenance job list cannot be read: " + err.Error(),
		}}, nil
	}
	var out []attention.Item
	for _, r := range readings {
		if s.patrolOff != nil && s.patrolOff(r.Name) {
			continue
		}
		if jobOverdueHeldDispatch(r, s.dispatchHold) {
			continue
		}
		if jobOverdueHeldLanding(r, s.landingHold) {
			continue
		}
		if jobOverdueUpdateIdle(r, s.updateIdle, s.now) {
			continue
		}
		if jobOverdueHeldDispatchAfterGrace(r, s.dispatchHeldAt, s.now) {
			continue
		}
		if jobOverdueSpecDispatchAfterStart(r, s.daemonStartedAt, s.now) {
			continue
		}
		if jobOverdueTickerAfterStart(r, s.daemonStartedAt, s.now) {
			continue
		}
		if s.jobOverdueTierSweepInFlight(r) {
			continue
		}
		if !jobOverdueRaises(r) {
			continue
		}
		out = append(out, attention.Item{
			Key:      jobOverdueKey(r, s.now),
			Kind:     attention.KindJobOverdue,
			Severity: attention.SeverityLow,
			Summary:  jobOverdueSummary(r, s.now),
		})
	}
	return out, nil
}

// jobOverdueRaises reports whether one reading raises an item: the job is
// overdue, or its newest outcome failed whatever its state (gt-utf4tf). The
// rest are named skips: no_cadence, never_run (a patrol the town has disabled
// stays here), and unknown with no failed outcome.
func jobOverdueRaises(r JobReading) bool {
	if r.Outcome == jobOutcomeFailed {
		return true
	}
	switch r.State {
	case jobStateOverdue:
		return true
	case jobStateNeverRun, jobStateNoCadence, jobStateUnknown:
		return false
	}
	return false
}

// jobOverdueHeldDispatch reports whether one reading is the spec dispatcher's
// while an operator hold parks the ticker. A held tick returns before it
// records a run, so the job's last run ages past its cadence with nothing
// having gone wrong: the hold asked for the quiet, so the job is not overdue
// (gt-h3s6hc). A failed reading still raises, and a nil hold or an empty hold
// reason is no hold.
func jobOverdueHeldDispatch(r JobReading, hold func() string) bool {
	if r.Name != specDispatchJobName || r.Outcome == jobOutcomeFailed {
		return false
	}
	return hold != nil && hold() != ""
}

// jobOverdueHeldLanding is the landing worker's reading while landing.hold stands:
// its lapsed cadence is the hold, not a fault (gt-7zmvjo). A failed reading still raises.
func jobOverdueHeldLanding(r JobReading, hold func() string) bool {
	return r.Name == landingWorkerJobName && r.Outcome != jobOutcomeFailed && hold != nil && hold() != ""
}

// jobOverdueUpdateIdle reports whether one reading is the update patrol's while
// its nothing-due decision is fresh at now (gt-bvr0cq). A failed reading raises.
func jobOverdueUpdateIdle(r JobReading, idle func(time.Time) bool, now time.Time) bool {
	return r.Name == updatePatrolJobName && r.Outcome != jobOutcomeFailed && idle != nil && idle(now)
}

// jobOverdueHeldDispatchAfterGrace reports whether one reading is the spec
// dispatcher's, its last run is from before the town hold, and now is still
// inside jobOverdueHoldGrace after the hold lifted: the last run ages by the
// whole length of the hold, so this tail is the hold, not a fault (gt-87ot1n).
// A failed reading still raises, a nil or zero held time skips nothing, and a
// run recorded after the lift is judged as today.
func jobOverdueHeldDispatchAfterGrace(r JobReading, heldAt func() time.Time, now time.Time) bool {
	if r.Name != specDispatchJobName || r.Outcome == jobOutcomeFailed || heldAt == nil {
		return false
	}
	held := heldAt()
	if held.IsZero() || !r.LastRun.Before(held) {
		return false
	}
	return !now.After(held.Add(jobOverdueHoldGrace))
}

// jobOverdueSpecDispatchAfterStart reports whether one reading is the spec
// dispatcher's, its last run is from before the daemon started, and now is
// still inside jobOverdueHoldGrace after that start: the new daemon has not had
// time to record a run, so its lapsed cadence is the restart, not a fault
// (gt-mgdb77). A failed reading still raises, a nil or zero start skips
// nothing, and a run recorded after the start is judged as today. Each restart
// opens the grace again, so this rule alone does not report a dispatcher that
// stays dead across restarts closer together than jobOverdueHoldGrace.
func jobOverdueSpecDispatchAfterStart(r JobReading, startedAt func() time.Time, now time.Time) bool {
	if r.Name != specDispatchJobName || r.Outcome == jobOutcomeFailed || startedAt == nil {
		return false
	}
	start := startedAt()
	if start.IsZero() || !r.LastRun.Before(start) {
		return false
	}
	return !now.After(start.Add(jobOverdueHoldGrace))
}

// jobOverdueTickerJobs are the plain tickers whose first run waits one cadence (gt-65583t).
var jobOverdueTickerJobs = map[string]bool{
	"image_pins": true, "deepseek_balance": true, "people_eater": true, "findings_filer": true,
	"outbox_poll": true, "sandbox_sampler": true, "landing_infra": true, "cloud_check": true,
	"doctor_dog": true,
}

// jobOverdueTickerAfterStart raises nothing for a table ticker job last run before
// the start until its first run is late, the rule of TickerQuietAfterStart (gt-65583t).
// The collector only: the jobs list and pane read no start, so they still read overdue.
func jobOverdueTickerAfterStart(r JobReading, startedAt func() time.Time, now time.Time) bool {
	if startedAt == nil {
		return false
	}
	return TickerQuietAfterStart(r.Name, r.LastRun, r.Outcome == jobOutcomeFailed, r.Cadence, r.Grace, startedAt(), now)
}

// TickerQuietAfterStart reports whether a table ticker job's lapsed cadence is the
// daemon's start, not a fault: a recorded last run before a known start is quiet until
// one cadence after start, capped at two cadences after the last run, plus grace (gt-0923hn).
func TickerQuietAfterStart(name string, lastRun time.Time, failed bool, cadence, grace time.Duration, start, now time.Time) bool {
	if !jobOverdueTickerJobs[name] || failed || start.IsZero() || lastRun.IsZero() || !lastRun.Before(start) {
		return false
	}
	bound := start.Add(cadence)
	if capped := lastRun.Add(2 * cadence); capped.Before(bound) {
		bound = capped
	}
	return !now.After(bound.Add(grace))
}

// jobOverdueTierSweepInFlight reports whether one reading is the tier sweep's
// and a configured sweep rig has a young in-flight mark: the cycle records its
// run when it ends, so a cycle longer than the cadence reads overdue while it
// is doing its own work (gt-yqd94y). A failed reading still raises; no mark, an
// old mark, or an unreadable mark (logged) skips nothing, and so do a nil
// reader and no configured rigs. The young test is the sweep's own
// tierSweepMarkYoung, so a mark the sweep would resume is a cycle still running.
func (s *attentionSources) jobOverdueTierSweepInFlight(r JobReading) bool {
	if r.Name != tierSweepJobName || r.Outcome == jobOutcomeFailed ||
		s.tierSweepInFlight == nil || s.tierSweepRigs == nil {
		return false
	}
	for _, rig := range s.tierSweepRigs() {
		mark, err := s.tierSweepInFlight(rig)
		if err == nil {
			if tierSweepMarkYoung(mark, s.now) {
				return true
			}
			continue
		}
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if s.d != nil && s.d.logger != nil {
			s.d.logger.Printf("job-overdue: tier_sweep: in-flight mark of %s not read, its lapsed cadence stands: %v", rig, err)
		}
	}
	return false
}

// jobOverdueSummary is the item's text: a newest failed run says so and when
// it ran; an overdue job names its last run age and its cadence, unless it
// recorded a next-due time, which it names as the missed deadline (gt-clk042),
// or with no run recorded it names the cadence alone (gt-03w0mb).
func jobOverdueSummary(r JobReading, now time.Time) string {
	if r.Outcome == jobOutcomeFailed {
		if r.LastRun.IsZero() {
			return fmt.Sprintf("maintenance job %s failed: no run time recorded", r.Name)
		}
		return fmt.Sprintf("maintenance job %s failed: last run %s ago", r.Name, parkedAge(now.Sub(r.LastRun)))
	}
	if r.LastRun.IsZero() {
		return fmt.Sprintf("maintenance job %s is overdue: no run recorded, cadence %s", r.Name, r.Cadence)
	}
	if !r.Due.IsZero() {
		return fmt.Sprintf("maintenance job %s is overdue: the next run was due %s ago (last run %s ago)",
			r.Name, parkedAge(now.Sub(r.Due)), parkedAge(now.Sub(r.LastRun)))
	}
	return fmt.Sprintf("maintenance job %s is overdue: last run %s ago, cadence %s",
		r.Name, parkedAge(now.Sub(r.LastRun)), r.Cadence)
}

// jobOverdueKey is the item key one overdue job raises. An overdue
// per-database gc duty wakes on its state alone: a duty row's cadence is its
// limit, so the two-cadence rule would delay the alarm by days (gt-n3cwnr). A
// job in jobOverdueWakeJobs raises the wake key once now is more than twice
// its cadence past its last run; every other job, and a wake job short of
// that, raises the info key. A cadence that says nothing (zero or negative)
// proves no missed cadence, so it stays the info key.
func jobOverdueKey(r JobReading, now time.Time) string {
	if strings.HasPrefix(r.Name, JobOverdueDutyGCPrefix) && r.State == jobStateOverdue {
		return jobOverdueWakePrefix + r.Name
	}
	if jobOverdueWakeJobs[r.Name] && r.Cadence > 0 && now.Sub(r.LastRun) > 2*r.Cadence {
		return jobOverdueWakePrefix + r.Name
	}
	return "job-overdue:" + r.Name
}

// jobOverdueItem picks the job-overdue items out of the kind's previous items,
// so a failed collector keeps only its own (collectAttention).
func jobOverdueItem(it attention.Item) bool {
	return it.Kind == attention.KindJobOverdue
}
