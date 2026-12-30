package daemon

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/specdispatch"
)

// The idle-dispatcher rule (gt-wil0h): dispatch.idle holds while the spec
// dispatcher's last attentionDispatchIdleTicks ticks each had a free seat and
// a dispatchable bead and started nothing. Every other rule watches work that
// exists; this one watches work that is not being started, such as a standoff
// that leaves every seat idle with candidates waiting. It reads the tick
// report the ticker already parses, so it makes no bd or git call.
const (
	// attentionDispatchIdleTicks is how many consecutive idle ticks raise the
	// rule: about five minutes at the default 60s interval.
	attentionDispatchIdleTicks = 5
	// attentionDispatchIdleFresh is how old the newest tick may be at the
	// default cadence and still have the streak describe now. Past the bound
	// the ticker is off or failing, and a stale streak would hold the item for
	// good. A ticker that runs slower than the default gets its own cadence's
	// bound instead, which is never shorter than this one (gt-icmdq).
	attentionDispatchIdleFresh = 10 * time.Minute
	// attentionDispatchIdleGapIntervals is how many of the ticker's own intervals
	// two ticks may be apart and still count as consecutive (gt-icmdq).
	attentionDispatchIdleGapIntervals = 5
	// attentionDispatchIdleReasons is how many skip reasons the summary names.
	attentionDispatchIdleReasons = 3
	// attentionDispatchIdleKept bounds the tick observations the tracker keeps:
	// a background sling amends the tick that planned it, which can be several
	// ticks back (gt-pk2q8).
	attentionDispatchIdleKept = 64
)

// The empty-queue rule (gt-8mggr1): dispatch.empty holds while seats have been
// free with nothing to dispatch for attentionDispatchEmptyAfter.
const (
	// attentionDispatchEmptyAfter is how long a free seat may sit with nothing
	// to dispatch before the rule raises.
	attentionDispatchEmptyAfter = 30 * time.Minute
)

// dispatchIdleKey and dispatchEmptyKey are the one item each rule raises.
const (
	dispatchIdleKey  = "dispatch:idle"
	dispatchEmptyKey = "dispatch:empty"
)

// dispatchIdleStatus is the tracker's reading: the run of idle ticks ending at
// the newest tick, and what the newest of them found.
type dispatchIdleStatus struct {
	// Streak is the consecutive idle ticks ending at the newest tick; 0 when
	// that tick was not idle.
	Streak int
	// At is when the newest tick was observed.
	At time.Time
	// EmptySince is when the current empty run began; zero when the newest tick is not empty.
	EmptySince time.Time
	// Fresh is how old At may be and still have the streak describe now: the
	// ticker's own cadence, scaled, so a slow ticker's streak is not read as
	// stale between two of its ticks (gt-icmdq).
	Fresh time.Duration
	// Roster is the newest idle tick's roster, as the tick printed it.
	Roster string
	// Waiting is how many dispatchable beads that tick left undispatched.
	Waiting int
	// Reasons are those beads' skip reasons with their bead counts, most
	// common first.
	Reasons []dispatchIdleReason
}

type dispatchIdleReason struct {
	Reason string
	Beads  int
}

// dispatchIdleObservation is one tick as the rule judged it, kept so that the
// outcome of a sling the tick handed to the background can amend the verdict
// (gt-pk2q8).
type dispatchIdleObservation struct {
	at      time.Time
	report  specDispatchTickReport
	idle    bool
	empty   bool
	roster  string
	waiting int
	reasons []dispatchIdleReason
}

// judge reads the observation's verdict out of its report, which is the input
// an amendment re-reads.
func (o *dispatchIdleObservation) judge() {
	o.idle, o.roster, o.waiting, o.reasons, o.empty = false, "", 0, nil, false
	if o.report.Hold != "" || len(o.report.Dispatched) > 0 || !rosterHasFreeSeat(o.report.Roster) {
		return
	}
	waiting, reasons := dispatchableWaiting(o.report)
	if waiting == 0 {
		o.empty = len(o.report.Errors) == 0 && o.report.DetailsUnread == 0 && !dispatchWorkExists(o.report)
		return
	}
	o.idle, o.roster, o.waiting, o.reasons = true, o.report.Roster, waiting, reasons
}

// dispatchIdleTracker counts idle ticks. The ticker goroutine feeds it, a
// finished background sling amends the tick it was planned by, and the
// heartbeat reads it.
type dispatchIdleTracker struct {
	mu sync.Mutex
	// interval is the ticker's cadence, set where the ticker starts. The
	// consecutive-tick gap scales with it, so a ticker slower than the default
	// still has consecutive ticks (gt-icmdq).
	interval time.Duration
	// observations are the newest ticks, oldest first. base, emptyBase and
	// droppedAt (when the dropped tick ticked) carry the idle run and the empty
	// run's start past the trim edge, so the gap rule sees across it (gt-pk2q8).
	observations []dispatchIdleObservation
	base         int
	droppedAt    time.Time
	emptyBase    time.Time
	// lastAt is when the newest tick was observed. Reset keeps it: the
	// freshness check reads when the ticker last ran, not the idle run.
	lastAt time.Time
	// st is the run ending at the newest observation, recomputed when a tick,
	// a sling outcome or a reset changes the observations (gt-pk2q8).
	st dispatchIdleStatus
}

// setInterval records the cadence the ticker runs at, before its first tick.
func (t *dispatchIdleTracker) setInterval(d time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.interval = d
	t.recompute()
}

// gap is how long the ticker may be quiet between two ticks and still have them
// count as consecutive: attentionDispatchIdleGapIntervals of its own intervals.
// A fixed five minutes would end the streak on every tick of a slower ticker,
// and the idle alarm could never raise at all (gt-icmdq). The caller holds t.mu
// — taking it here would deadlock against Observe and Status.
func (t *dispatchIdleTracker) gap() time.Duration {
	interval := t.interval
	if interval <= 0 {
		interval = defaultSpecDispatchInterval
	}
	return attentionDispatchIdleGapIntervals * interval
}

// fresh is how old the newest tick may be and still describe now. The floor
// holds a ticker at the default cadence to the same bound as before; a slower
// one is held to its own gap, which is longer, or its last tick would read as
// stale for most of every interval (gt-icmdq). The caller holds t.mu.
func (t *dispatchIdleTracker) fresh() time.Duration {
	if g := t.gap(); g > attentionDispatchIdleFresh {
		return g
	}
	return attentionDispatchIdleFresh
}

// Observe records one tick. A tick is idle when the roster shows a free seat, a
// dispatchable bead waited and nothing was dispatched. A held tick decided
// nothing on purpose, and a roster that cannot be read could be hiding a full
// town, so neither counts. A tick arriving more than gap after the last one
// does not extend that run: the ticker was parked, failing or behind in between
// (gt-icmdq). A tick that handed its slings to the background judges as
// dispatched until each sling returns and resolveSling amends it (gt-pk2q8).
func (t *dispatchIdleTracker) Observe(r specDispatchTickReport, at time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	o := dispatchIdleObservation{at: at, report: r}
	o.judge()
	t.observations = append(t.observations, o)
	t.lastAt = at
	t.trim()
	t.recompute()
}

// trim keeps the newest attentionDispatchIdleKept observations, carrying the
// idle run past the dropped edge in base. The caller holds t.mu.
func (t *dispatchIdleTracker) trim() {
	for len(t.observations) > attentionDispatchIdleKept {
		first := t.observations[0]
		t.base = t.runEndingAt(0)
		if !first.empty {
			t.emptyBase = time.Time{}
		} else if t.emptyBase.IsZero() || first.at.Sub(t.droppedAt) > t.gap() {
			t.emptyBase = first.at
		}
		t.droppedAt = first.at
		t.observations = t.observations[1:]
	}
}

// recompute reads the run ending at the newest observation into st. The caller
// holds t.mu.
func (t *dispatchIdleTracker) recompute() {
	st := dispatchIdleStatus{At: t.lastAt}
	if n := len(t.observations); n > 0 {
		st.Streak = t.runEndingAt(n - 1)
		st.EmptySince = t.emptyRunStart()
		if st.Streak > 0 {
			newest := t.observations[n-1]
			st.Roster, st.Waiting = newest.roster, newest.waiting
			st.Reasons = append([]dispatchIdleReason(nil), newest.reasons...)
		}
	}
	t.st = st
}

// emptyRunStart is when the current empty run began; zero when the newest tick is not empty. A tick over gap restarts it. The caller holds t.mu.
func (t *dispatchIdleTracker) emptyRunStart() time.Time {
	if n := len(t.observations); n == 0 || !t.observations[n-1].empty {
		return time.Time{}
	}
	i := len(t.observations) - 1
	for ; i > 0 && t.observations[i-1].empty && t.observations[i].at.Sub(t.observations[i-1].at) <= t.gap(); i-- {
	}
	if i == 0 && !t.emptyBase.IsZero() && t.observations[0].at.Sub(t.droppedAt) <= t.gap() {
		return t.emptyBase
	}
	return t.observations[i].at
}

// resolveSling folds a background sling's outcome into the tick that planned
// it: the bead the tick counted as dispatched leaves that count, and a sling
// that deferred, failed or never started joins the tick's waiting work. A tick
// whose every sling came back without starting is the idle tick the rule
// watches for (gt-pk2q8). A stale observation, already amended or trimmed,
// changes nothing.
func (t *dispatchIdleTracker) resolveSling(seq uint64, bead string, entry specDispatchTickEntry, result specSlingResult) {
	if result == specSlingStarted || seq == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for i := len(t.observations) - 1; i >= 0; i-- {
		o := &t.observations[i]
		if o.report.seq != seq {
			continue
		}
		if !removeDispatchedBead(&o.report, bead) {
			return
		}
		if result == specSlingLost {
			o.report.Failed = append(o.report.Failed, entry)
		} else {
			o.report.Skipped = append(o.report.Skipped, entry)
		}
		o.judge()
		t.recompute()
		return
	}
}

// removeDispatchedBead takes one bead out of a report's dispatched list and
// reports whether it was there: the named bead, or one of them when the job
// named no bead (gt-pk2q8).
func removeDispatchedBead(r *specDispatchTickReport, bead string) bool {
	for i, e := range r.Dispatched {
		if bead != "" && e.Bead != bead {
			continue
		}
		r.Dispatched = append(r.Dispatched[:i], r.Dispatched[i+1:]...)
		return true
	}
	return false
}

// runEndingAt is the idle run ending at observation i: the idle observations
// back to the last one that was not, extended by base when the run reaches the
// oldest kept. A tick more than gap after the one before it starts a new run
// rather than extending the old (gt-icmdq). The caller holds t.mu.
func (t *dispatchIdleTracker) runEndingAt(i int) int {
	run := 0
	for ; i >= 0; i-- {
		o := t.observations[i]
		if !o.idle {
			return run
		}
		run++
		prev := t.droppedAt
		if i > 0 {
			prev = t.observations[i-1].at
		}
		if !prev.IsZero() && o.at.Sub(prev) > t.gap() {
			return run
		}
		if i == 0 {
			return run + t.base
		}
	}
	return run
}

// Reset ends the streak: the ticker did not tick, so the run of idle ticks
// ending at the last observation is over (gt-icmdq). A barrier observation
// ends the run without dropping the ticks before it, which a sling still out
// may yet amend (gt-pk2q8). The newest tick's time stays, which is what the
// freshness check reads.
func (t *dispatchIdleTracker) Reset() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.observations = append(t.observations, dispatchIdleObservation{at: t.lastAt})
	t.trim()
	t.recompute()
}

// Status returns the tracker's current reading, with the freshness bound its
// cadence gives it: the reader cannot judge the streak without both.
func (t *dispatchIdleTracker) Status() dispatchIdleStatus {
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.st
	st.Fresh = t.fresh()
	return st
}

// rosterHasFreeSeat reports whether any seat in the roster has room. An
// unreadable roster has none, so the tick cannot count as idle.
func rosterHasFreeSeat(roster string) bool {
	seats, unreadable := dispatchRosterSeats(roster)
	if unreadable {
		return false
	}
	for _, s := range seats {
		if s.Live < s.Cap {
			return true
		}
	}
	return false
}

// dispatchableWaiting counts the beads a tick could have started and did not,
// and groups them by skip reason. A bead out of reach for a reason a free seat
// does not change (unshaped, held for a person, a container, a bad formula, no
// seat of its class) is not waiting on the dispatcher; lint refusals and
// planning holds are separate lists and never counted. Failed slings count,
// since the bead was dispatchable and the seat stayed idle.
func dispatchableWaiting(r specDispatchTickReport) (int, []dispatchIdleReason) {
	counts := map[string]int{}
	waiting := 0
	for _, e := range append(append([]specDispatchTickEntry(nil), r.Skipped...), r.Failed...) {
		reason := specSkipReason(e)
		if !dispatchableSkip(reason) {
			continue
		}
		waiting++
		counts[dispatchIdleReasonKey(reason)]++
	}
	reasons := make([]dispatchIdleReason, 0, len(counts))
	for k, n := range counts {
		reasons = append(reasons, dispatchIdleReason{Reason: k, Beads: n})
	}
	sort.Slice(reasons, func(i, j int) bool {
		if reasons[i].Beads != reasons[j].Beads {
			return reasons[i].Beads > reasons[j].Beads
		}
		return reasons[i].Reason < reasons[j].Reason
	})
	return waiting, reasons
}

// dispatchWorkExists reports whether a skipped or failed entry names work that existed: seat, rig hold, queue, limit or running sling.
func dispatchWorkExists(r specDispatchTickReport) bool {
	prefixes := [...]string{specdispatch.SkipNoSeat, specdispatch.SkipRigHold, specdispatch.SkipLandingQueue, specdispatch.SkipPerTickLimit, specSlingNotStartedReason}
	for _, e := range append(append([]specDispatchTickEntry(nil), r.Skipped...), r.Failed...) {
		for _, p := range prefixes {
			if strings.HasPrefix(specSkipReason(e), p) {
				return true
			}
		}
	}
	return false
}

// notDispatchableReasons are the skip-reason prefixes of a bead the dispatcher
// is not holding back: it cannot be started until a person or a seat of its
// class changes. They match the reason text spec dispatch writes.
//
// specdispatch.SkipStartupBackoff is not one of them: the rest after a failed
// session start ends by itself, so the bead waits on the dispatcher and the
// rule should name the failure rather than stay quiet.
var notDispatchableReasons = []string{
	// specSlingNotStartedReason is the daemon's own: a planned bead it did not
	// start because a sling for it already runs or an upgrade restart is
	// pending waits on neither the dispatcher nor a person (gt-pk2q8).
	specSlingNotStartedReason,
	specdispatch.SkipUnshaped,
	specdispatch.SkipNotEligible,
	specdispatch.SkipUnknownFormula,
	specdispatch.SkipBadFormulaVars,
	specdispatch.SkipConflictingFormulaLabels,
	specdispatch.SkipBadFormulaLabel,
	specdispatch.SkipHeld + specdispatch.SkipContainer,
	specdispatch.SkipNoSeat,
	specdispatch.SkipRigHold,
	specdispatch.SkipPerTickLimit,
	// A bead the split route held waits on a person or bird to cut it into
	// smaller beads; the split label excludes it from later ticks
	// (gt-5d9k2f.18).
	specdispatch.SkipSplitOver,
	// A candidate an unresolved blocker holds waits on that blocker's
	// resolution, which a free seat does not change; reading it as the
	// dispatcher's standoff would raise the rule over every bead a deferred
	// blocker is holding (gt-ndad8). This is the tick's skip line alone: the
	// peer-hold answer the overlap guard reads carries its own prefix, since a
	// peer's hold is not a line this rule classifies (gt-mz7v7).
	specdispatch.SkipBlocked,
	// A candidate the landing gate holds waits on its rig's landing queue to
	// drain, which a free seat does not change; counting it would read a held
	// rig as the dispatcher's standoff (gt-e08761).
	specdispatch.SkipLandingQueue,
}

func dispatchableSkip(reason string) bool {
	for _, p := range notDispatchableReasons {
		if strings.HasPrefix(reason, p) {
			return false
		}
	}
	return true
}

// beadIDInReason matches a bead id (a 2-3 letter prefix and five characters)
// so the same standoff over different beads reads as one reason.
var beadIDInReason = regexp.MustCompile(`\b[a-z]{2,3}-[a-z0-9]{5}\b`)

// dispatchIdleReasonKey reduces a skip reason to the part that names the
// cause: bead ids become <bead>, and the text after the cause's own colon (an
// error tail, the paths a bead names) is dropped.
func dispatchIdleReasonKey(reason string) string {
	r := beadIDInReason.ReplaceAllString(reason, "<bead>")
	if i := strings.Index(r, " and names "); i >= 0 {
		r = r[:i]
	}
	prefix := ""
	if rest, ok := strings.CutPrefix(r, "held: "); ok {
		prefix, r = "held: ", rest
	}
	if i := strings.Index(r, ": "); i >= 0 {
		r = r[:i]
	}
	return prefix + r
}

// collectDispatchIdle raises dispatch.idle while the tracker's streak has
// reached attentionDispatchIdleTicks. It raises nothing under an operator
// hold, since an idle dispatcher is what the hold asked for, and nothing from
// a streak whose newest tick is older than the ticker's own cadence allows.
func (s *attentionSources) collectDispatchIdle(ctx context.Context) ([]attention.Item, error) {
	if s.dispatchIdle == nil {
		return nil, nil
	}
	if s.dispatchHold != nil && s.dispatchHold() != "" {
		return nil, nil
	}
	st := s.dispatchIdle()
	if st.Streak < attentionDispatchIdleTicks || s.now.Sub(st.At) > st.Fresh {
		return nil, nil
	}
	return []attention.Item{{
		Key:      dispatchIdleKey,
		Kind:     attention.KindDispatchIdle,
		Severity: attention.SeverityHigh,
		Summary:  dispatchIdleSummary(st),
	}}, nil
}

// dispatchIdleSummary names the idle ticks, the roster and the commonest skip
// reasons, so a standoff reads as one.
func dispatchIdleSummary(st dispatchIdleStatus) string {
	named := make([]string, 0, attentionDispatchIdleReasons)
	for i, r := range st.Reasons {
		if i == attentionDispatchIdleReasons {
			break
		}
		named = append(named, fmt.Sprintf("%s x%d", r.Reason, r.Beads))
	}
	return fmt.Sprintf("dispatcher idle for %d ticks: roster %s has a free seat, %d dispatchable bead(s) waiting; top skips: %s",
		st.Streak, st.Roster, st.Waiting, strings.Join(named, "; "))
}

// collectDispatchEmpty raises dispatch.empty while seats have been free and
// the newest tick found nothing to dispatch for attentionDispatchEmptyAfter.
// It raises nothing under an operator hold, with no tracker reader, while the
// newest tick is not empty, or when that tick is older than the status Fresh
// bound.
func (s *attentionSources) collectDispatchEmpty(ctx context.Context) ([]attention.Item, error) {
	if s.dispatchIdle == nil {
		return nil, nil
	}
	if s.dispatchHold != nil && s.dispatchHold() != "" {
		return nil, nil
	}
	st := s.dispatchIdle()
	if st.EmptySince.IsZero() || s.now.Sub(st.At) > st.Fresh || st.At.Sub(st.EmptySince) < attentionDispatchEmptyAfter {
		return nil, nil
	}
	return []attention.Item{{
		Key:      dispatchEmptyKey,
		Kind:     attention.KindDispatchEmpty,
		Severity: attention.SeverityMedium,
		Summary:  dispatchEmptySummary(st),
	}}, nil
}

// dispatchEmptySummary names how long the empty run has lasted.
func dispatchEmptySummary(st dispatchIdleStatus) string {
	return fmt.Sprintf("seats free with nothing to dispatch for %s", st.At.Sub(st.EmptySince).Round(time.Second))
}
