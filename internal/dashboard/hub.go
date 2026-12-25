package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
)

const (
	loadHistory = 360 // samples kept: an hour at the default 10s

	// maxParallelPolls is how many polls may run at once. The workers all start
	// their tickers in the same instant, so the polls of one period fire together
	// and each starts its own bd reads (gt-aezsy6). pollHealth and pollSummary
	// are exempt and take no slot (gt-8j4bci, gt-97bdqv).
	maxParallelPolls = 3
)

// The lists the state frame leaves out, each sent as its own event, with the
// queue's totals beside its capped rows so a reader that counts rows still gets
// the true counts. The lists are the bulk of the frame and change at most about
// once a minute, so each goes out only when its bytes changed (gt-6ecd0).
const (
	evTrendRecent  = "trend.recent"
	evQueueReady   = "queue.ready"
	evQueueBlocked = "queue.blocked"
	evQueueTotals  = "queue.totals"
)

// Hub polls the readers while a page is open and fans their results out.
type Hub struct {
	cfg Config

	mu       sync.Mutex
	state    State
	ring     []Entry
	seq      int64
	subs     map[*Sub]struct{}
	gating   map[string]bool // beads the landing worker is gating right now
	polecats []Polecat
	seatsAt  time.Time            // when the last seat read ended, successful or failed
	jevGood  map[string]time.Time // battery -> when its line last read good

	// seatsGaveUp is when a /api/state wait for a seat read ran out its bound with
	// no seat read ending in it, so a request within SummaryEvery does not wait again.
	seatsGaveUp time.Time

	// cloudAt is the last cloud read and cloudMissing whether that machine had
	// no cloud patrol and no app power line, which is what re-reads one at the
	// slow interval only.
	cloudAt      *time.Time
	cloudMissing bool

	// listSent is the bytes each list event last carried, by event name, so a
	// poll sends a list again only when it changed (gt-6ecd0).
	listSent map[string][]byte

	// lastState is the state frame that last encoded, which a page that
	// connects while the state will not encode starts from (gt-hndxa).
	lastState []byte

	// alerts decides what needs the operator's attention, and prev is the
	// snapshot it compares the next one against.
	alerts *Alerter
	prev   State
	// keptAlerts is the alerts the hub started with, one per id. A raised alert
	// whose key matches one and whose time is inside alertCooldown of it repeats
	// a condition the page already holds, so it is dropped (gt-c7gw4x).
	keptAlerts []Alert
	// queueItems is the attention queue's items as the last poll read them,
	// which classify the panel's rows when it next publishes, and queueFailed
	// whether that read could be made at all (gt-tv5v2). queueKnown says those
	// items are a reading — the last poll read the queue and the read succeeded.
	// It is false before the first successful read, after a failed one, and while
	// no items reader is configured, so a pair computed from an unread queue is
	// unknown, never absent (gt-clorl0).
	queueItems  []attention.Item
	queueFailed bool
	queueKnown  bool

	// wake releases every parked worker when a page connects after an idle
	// spell, so the first page does not wait out a whole interval for fresh
	// data. Closing the channel a worker is parked on is what releases all of
	// them; a shared channel of tokens released whichever workers happened to
	// be parked and left the rest to their ticker (gt-faml5).
	wakeMu sync.Mutex
	wake   chan struct{}

	detailMu    sync.Mutex
	detailCache map[string]detailEntry
	detailGate  detailGate // bead-detail reads join Run's lifecycle (gt-fekq1)

	// pollGate holds one slot per poll that is running, so at most
	// maxParallelPolls run at once (see runPoll).
	pollGate chan struct{}
	// pollers is each poller Run started, by its runPoll name and interval; guarded by mu.
	pollers map[string]time.Duration

	// costProviders builds the Cost panel's provider rows, in order. Nil is the
	// default list (BuildCostProviders); a test injects its own list here.
	costProviders []costProviderBuilder

	// costRows is the Cost panel's rows as last built, nil once a cost input has
	// changed since (the spend, the plan, the charts or the Jev value clear it).
	// costKey is what the rows were built under. The rows are rebuilt when either
	// is out of date, so State() does not rebuild them on every call.
	costRows []CostProvider
	costKey  costRowsKey

	// after starts the bound on a /api/state wait and returns its channel and a
	// stop. NewHub sets a time.Timer; a test replaces it with a timer it controls.
	after func(time.Duration) (fire <-chan time.Time, stop func())

	// logf writes the hub's own warning lines. NewHub sets warnf; a test sets it
	// to capture the line rather than swap stderr.
	logf func(format string, args ...any)
}

// apiStateBound is how long /api/state waits for a health read when no page is
// watching. At the default HealthEvery (5s), the next health poll falls inside it
// even when the wake is lost.
const apiStateBound = 6 * time.Second

// apiSeatsBound bounds /api/state's wait for a fresh seat read.
const apiSeatsBound = 30 * time.Second

// Sub is one open page.
type Sub struct {
	C      chan []byte // framed SSE events; closed when the hub drops the page
	closed bool
}

// NewHub builds a hub. Call Run to start it.
func NewHub(cfg Config) *Hub {
	cfg.defaults()
	return &Hub{
		cfg:      cfg,
		state:    State{SpendReason: cfg.SpendReason},
		subs:     map[*Sub]struct{}{},
		gating:   map[string]bool{},
		jevGood:  map[string]time.Time{},
		listSent: map[string][]byte{},
		wake:     make(chan struct{}),
		pollGate: make(chan struct{}, maxParallelPolls),
		pollers:  map[string]time.Duration{},
		alerts:   NewAlerter(cfg.Now),
		logf:     warnf,
		after: func(d time.Duration) (<-chan time.Time, func()) {
			t := time.NewTimer(d)
			return t.C, func() { t.Stop() }
		},
	}
}

// Run starts the workers and blocks until ctx ends and every poll and bead-detail
// read in flight has returned. Once ctx ends, new detail reads are refused with a
// retryable error until Run is called again. It may be called again on the same
// hub once it has returned: the in-place restart stops the hub before exec and
// starts it again if exec fails.
func (h *Hub) Run(ctx context.Context) {
	h.loadKeptEvents()
	var wg sync.WaitGroup
	h.detailGate.open()
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-ctx.Done()
		h.detailGate.closeAndDrain()
	}()
	start := func(every time.Duration, fn func()) {
		if fn == nil {
			return
		}
		h.notePoller(fn, every)
		wake := h.wakeChan()
		wg.Add(1)
		go func() {
			defer wg.Done()
			t := time.NewTicker(every)
			defer t.Stop()
			h.workFrom(ctx, t.C, wake, every, fn)
		}()
	}
	if h.cfg.Feed != nil {
		start(h.cfg.FeedEvery, h.pollFeed)
	}
	if h.cfg.Summary != nil {
		start(h.cfg.SummaryEvery, h.pollSummary)
	}
	if h.cfg.Health != nil {
		start(h.cfg.HealthEvery, h.pollHealth)
	}
	if h.cfg.Machine != nil {
		start(h.cfg.MachineEvery, h.pollMachine)
	}
	if h.cfg.Cloud != nil {
		start(h.cfg.CloudEvery, h.pollCloud)
	}
	if h.cfg.Mango != nil {
		start(h.cfg.MangoEvery, h.pollMango)
	}
	if h.cfg.Executive != nil {
		start(h.cfg.ExecutiveEvery, h.pollExecutive)
	}
	if h.cfg.Disk != nil {
		start(h.cfg.DiskEvery, h.pollDisk)
	}
	if h.cfg.Spend != nil || h.cfg.SpendHours != nil {
		start(h.cfg.SpendEvery, h.pollSpend)
	}
	if h.cfg.JevSpend != nil {
		start(h.cfg.JevSpendEvery, h.pollJevSpend)
	}
	if h.cfg.JevScorecard != nil {
		start(h.cfg.JevScorecardEvery, h.pollJevScorecard)
	}
	if h.cfg.Jobs != nil {
		start(h.cfg.JobsEvery, h.pollJobs)
	}
	if h.cfg.Dolt != nil {
		start(h.cfg.DoltEvery, h.pollDolt)
	}
	if h.cfg.Birds != nil {
		start(h.cfg.BirdsEvery, h.pollBirds)
	}
	if h.cfg.OM != nil {
		start(h.cfg.OMEvery, h.pollOM)
	}
	if h.cfg.Update != nil {
		start(h.cfg.UpdateEvery, h.pollUpdate)
	}
	if h.cfg.SystemUpdates != nil {
		start(h.cfg.SystemUpdatesEvery, h.pollSystemUpdates)
	}
	if h.cfg.Forgejo != nil {
		start(h.cfg.ForgejoEvery, h.pollForgejo)
	}
	if h.cfg.News != nil {
		start(h.cfg.NewsEvery, h.pollNews)
	}
	if h.cfg.Deploys != nil {
		start(h.cfg.DeploysEvery, h.pollDeploys)
	}
	if h.cfg.Questions != nil {
		start(h.cfg.QuestionsEvery, h.pollQuestions)
	}
	if h.cfg.Overseer != nil {
		start(h.cfg.OverseerEvery, h.pollOverseer)
	}
	if h.cfg.Usage != nil {
		start(h.cfg.UsageEvery, h.pollUsage)
	}
	if h.cfg.ClaudePlan != nil {
		start(h.cfg.ClaudePlanEvery, h.pollClaudePlan)
	}
	if h.cfg.Rework != nil {
		start(h.cfg.ReworkEvery, h.pollRework)
	}
	if h.cfg.Escalation != nil {
		start(h.cfg.EscalationEvery, h.pollEscalation)
	}
	if h.cfg.Followups != nil {
		start(h.cfg.FollowupsEvery, h.pollFollowups)
	}
	if h.cfg.Dispatch != nil {
		start(h.cfg.DispatchEvery, h.pollDispatch)
	}
	if h.cfg.Attention != nil {
		start(h.cfg.AttentionEvery, h.PollAttention)
	}
	if h.cfg.Models != nil {
		start(h.cfg.ModelsEvery, h.pollModels)
	}
	if h.cfg.Hold != nil {
		start(h.cfg.HoldEvery, h.pollHold)
	}
	if h.cfg.Queue != nil {
		start(h.cfg.QueueEvery, h.pollQueue)
	}
	if h.cfg.Trend != nil {
		start(h.cfg.TrendEvery, h.pollTrend)
	}
	wg.Wait()
}

// work runs fn every interval, but only while a page is watching. A page that
// connects wakes the worker, which runs fn at once if its last run is a whole
// interval old. Once ctx ends no further fn starts and the one running is
// waited out, so Run returning means every poll, and every child process a poll
// started, has finished (gt-9rwye).
//
// A tick is the interval itself, so it runs fn whenever a page is open. Asking
// due there too compared the wall clock against the last run, which the tick
// lands on within scheduler jitter: roughly every other tick fell a hair short
// of a whole interval and was thrown away, halving every reader's real rate
// (gt-faml5, measured live on the 10s machine worker).
func (h *Hub) work(ctx context.Context, ticks <-chan time.Time, every time.Duration, fn func()) {
	h.workFrom(ctx, ticks, h.wakeChan(), every, fn)
}

// workFrom is work, parked first on wake. Run takes wake before it starts the
// worker's goroutine: a connect that follows closes it, so the wake is kept even
// when the goroutine has not reached its select yet. A wake taken inside the
// goroutine can be the channel a connect swapped out, and is lost. The next wake
// is taken as the current one is consumed, before the run, so a connect during a
// run closes the channel the next wait parks on.
func (h *Hub) workFrom(ctx context.Context, ticks <-chan time.Time, wake <-chan struct{}, every time.Duration, fn func()) {
	var last time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
			if h.viewers() == 0 {
				continue
			}
			if ctx.Err() != nil { // select picks at random when both are ready
				return
			}
			last = h.cfg.Now()
			h.runPoll(ctx, fn)
		case <-wake:
			wake = h.wakeChan()
			if ctx.Err() != nil {
				return
			}
			if h.due(&last, every) {
				h.runPoll(ctx, fn)
			}
		}
	}
}

// runPoll runs fn once a slot of pollGate is free, and gives the slot back when
// fn returns. pollHealth and pollSummary take no slot: they are the polls an
// /api/state request waits for, so they must not queue behind the other polls
// (gt-8j4bci, gt-97bdqv). A poll whose ctx ends before it runs does not run, so
// Run returning still means no poll is left waiting on the gate. Each run that
// starts records how long it waited for the slot and how long fn ran, under the
// poll's name in State.Polls (gt-uywol3).
func (h *Hub) runPoll(ctx context.Context, fn func()) {
	waitStart := h.cfg.Now()
	name := pollName(fn)
	if name != "pollHealth" && name != "pollSummary" {
		select {
		case <-ctx.Done():
			return
		case h.pollGate <- struct{}{}:
		}
		defer func() { <-h.pollGate }()
	}
	if ctx.Err() != nil { // select picks at random when both are ready
		return
	}
	start := h.cfg.Now()
	fn()
	h.recordPoll(name, waitStart, start, h.cfg.Now())
}

// recordPoll keeps a poll's last run in State.Polls. It publishes a fresh map
// rather than adding to the one in place: State hands out a copy of the hub's
// state read without its lock held, so a reader holding an earlier copy must
// never see the next poll's write.
func (h *Hub) recordPoll(name string, waitStart, start, end time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	polls := make(map[string]PollTiming, len(h.state.Polls)+1)
	for k, v := range h.state.Polls {
		polls[k] = v
	}
	polls[name] = PollTiming{
		At:     end,
		WaitMS: start.Sub(waitStart).Milliseconds(),
		RunMS:  end.Sub(start).Milliseconds(),
	}
	h.state.Polls = polls
}

// notePoller records that Run started fn's poller at interval every, under its runPoll name.
func (h *Hub) notePoller(fn func(), every time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pollers[pollName(fn)] = every
}

// unreadPolls is the sorted started pollers with no run in polls, nil if none.
func (h *Hub) unreadPolls(polls map[string]PollTiming) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var unread []string
	for name := range h.pollers {
		if _, ran := polls[name]; !ran {
			unread = append(unread, name)
		}
	}
	sort.Strings(unread)
	return unread
}

// oldPolls is the sorted started pollers whose last run ended more than twice their interval before start, nil if none.
// A poll that never ran is not old.
func (h *Hub) oldPolls(polls map[string]PollTiming, start time.Time) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var old []string
	for name, every := range h.pollers {
		if timing, ran := polls[name]; ran && start.Sub(timing.At) > 2*every {
			old = append(old, name)
		}
	}
	sort.Strings(old)
	return old
}

// pollName is the name a poll is recorded under in State.Polls: the method name
// of fn, with its package, receiver and the method value's "-fm" suffix
// trimmed, so (*Hub).pollHealth records as "pollHealth" (gt-uywol3).
func pollName(fn func()) string {
	f := runtime.FuncForPC(reflect.ValueOf(fn).Pointer())
	if f == nil {
		return ""
	}
	name := f.Name()
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	name = strings.TrimSuffix(name, "-fm")
	if i := strings.LastIndex(name, ")."); i >= 0 {
		return name[i+2:]
	}
	if i := strings.LastIndex(name, "."); i >= 0 {
		return name[i+1:]
	}
	return name
}

// due reports whether a worker whose last run was at *last should run now,
// and if so records the run. It is false when no page is watching, and false
// when the last run is less than a whole interval old. It rate-limits the wake
// path only: a tick has already waited out its interval.
func (h *Hub) due(last *time.Time, every time.Duration) bool {
	if h.viewers() == 0 {
		return false
	}
	now := h.cfg.Now()
	if now.Sub(*last) < every {
		return false
	}
	*last = now
	return true
}

func (h *Hub) viewers() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs)
}

// wakeAll releases every worker parked on the wake channel by closing it, and
// leaves a fresh one for the next connect to close.
func (h *Hub) wakeAll() {
	h.wakeMu.Lock()
	defer h.wakeMu.Unlock()
	close(h.wake)
	h.wake = make(chan struct{})
}

// wakeChan is the wake channel a worker parks on. Reading it under the same
// lock as the swap is what keeps a worker from parking on a channel that was
// already closed: the closed one is released at once, and a worker that reaches
// this after the swap has just finished an iteration, so it is already current. A
// worker that is starting takes its wake in Run, before its goroutine (see workFrom).
func (h *Hub) wakeChan() <-chan struct{} {
	h.wakeMu.Lock()
	defer h.wakeMu.Unlock()
	return h.wake
}

// Subscribe registers a page and returns the frames that bring it up to date.
func (h *Hub) Subscribe() (*Sub, [][]byte) {
	s := &Sub{C: make(chan []byte, 64)}
	h.mu.Lock()
	if len(h.subs) == 0 {
		// Polling starts here. The snapshot from before the gap is not a
		// baseline for the alert rules: a polecat that stalled while nobody was
		// watching must not read as a change that just happened.
		h.prev = State{}
		h.alerts.Baseline()
	}
	h.subs[s] = struct{}{}
	// Every list goes out whatever its bytes were, and ahead of the state that
	// draws them, so a page that connects late has both lists in its first frames.
	initial := h.listFramesLocked(true)
	if f := frame("state", h.stateFrameLocked()); f != nil {
		h.lastState = f
		initial = append(initial, f)
	} else {
		// A state that will not encode goes out as the last one that did, so a
		// page that connects while it is broken draws a state instead of none,
		// and the alert says why the state it just got is the old one (gt-hndxa).
		if h.lastState != nil {
			initial = append(initial, h.lastState)
		}
		h.stateHeldLocked()
	}
	if len(h.ring) > 0 {
		if f := frame("backlog", h.ring); f != nil {
			initial = append(initial, f)
		}
	}
	h.mu.Unlock()
	// One close releases every worker, whatever race it is in; each re-checks
	// its own age.
	h.wakeAll()
	return s, initial
}

// Unsubscribe drops a page.
func (h *Hub) Unsubscribe(s *Sub) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dropLocked(s)
}

func (h *Hub) dropLocked(s *Sub) {
	if _, ok := h.subs[s]; !ok {
		return
	}
	delete(h.subs, s)
	if !s.closed {
		s.closed = true
		close(s.C)
	}
}

// State is a copy of the current state, for /api/state and tests.
func (h *Hub) State() State {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.stateLocked()
}

// answerState is the state /api/state answers with. The pollers run only while
// a page watches, so a request that finds no page open, or a state never read,
// subscribes like a page for its own duration: the subscription wakes the
// workers, and the request waits, for at most apiStateBound, for a health read
// from this request onward. The subscription and the bound timer are released
// before it returns, whichever way the wait ends, including a client that
// disconnects.
//
// A page the hub drops while the request waits (its buffer filled, so it would
// never receive the read) does not end the wait: the request takes one more
// subscription and keeps waiting, so a dropped page does not turn a live request
// into a blank answer. If that page is dropped too, the request waits out the
// bound with no page. A hub with no health reader answers at once unless the
// table is due (below), and then waits only for the seat read.
//
// When Config.Summary is set and the held polecats table is old (SummaryAt zero
// or SummaryEvery before the request) and due, it subscribes even while a page
// is open and waits under apiSeatsBound for a health read and a seat read ending
// after the request started; a failed seat read counts. The table is due when
// neither the last seat read (failed or not) nor the last seat wait that ran out
// its bound is less than SummaryEvery old, so a failed or hung read is not waited
// for again until SummaryEvery has passed. An old table that is not due answers
// at once. healthOnly (wait=health) keeps the health-only wait.
//
// Every answer sets SeatsOld when its table is old, wait=health included. A
// request that waited for a seat read and answers with SeatsOld logs one line
// (logSeatsWait).
func (h *Hub) answerState(ctx context.Context, healthOnly bool) State {
	start := h.cfg.Now()
	h.mu.Lock()
	watched := len(h.subs) > 0 && !h.state.Health.ReadAt.IsZero()
	old := !healthOnly && h.cfg.Summary != nil && stale(h.state.SummaryAt, start, h.cfg.SummaryEvery)
	due := old && stale(h.seatsAt, start, h.cfg.SummaryEvery) && stale(h.seatsGaveUp, start, h.cfg.SummaryEvery)
	h.mu.Unlock()
	if watched && !due {
		return h.answerSeats(h.State(), start, false)
	}
	sub, _ := h.Subscribe()
	defer func() { h.Unsubscribe(sub) }()
	if h.cfg.Health == nil && !due {
		return h.answerSeats(h.State(), start, false)
	}
	bound := apiStateBound
	if due {
		bound = apiSeatsBound
	}
	waitDone := func() bool {
		if !due {
			return h.healthReadSince(start)
		}
		return h.seatsReadSince(start) && (h.cfg.Health == nil || h.healthReadSince(start))
	}
	timeout, stop := h.after(bound)
	defer stop()
	frames := sub.C
	replaced := false
	for !waitDone() {
		select {
		case <-ctx.Done():
			return h.answerSeats(unreadHealth(h.State()), start, due)
		case <-timeout:
			if due {
				h.rememberSeatsWait(start)
			} else {
				h.logBoundWait()
			}
			return h.answerSeats(unreadHealth(h.State()), start, due)
		case _, ok := <-frames:
			if ok {
				continue
			}
			if replaced {
				// The replacement was dropped too: wait out the bound alone.
				frames = nil
				continue
			}
			replaced = true
			sub, _ = h.Subscribe()
			frames = sub.C
		}
	}
	return h.answerSeats(unreadHealth(h.State()), start, due)
}

// stale reports whether a time last stamped at is zero, or every or more before
// start: the test every seat-table age in answerState applies.
func stale(at, start time.Time, every time.Duration) bool {
	return at.IsZero() || start.Sub(at) >= every
}

// answerSeats stamps SeatsOld on a state /api/state answers with: the table it
// carries is old when there is a Summary reader and the table is stale for a
// request that started at start. A request that waited for a seat read (waited)
// and answers with SeatsOld logs the one line logSeatsWait writes. It also stamps
// Unread and Old, and every answerState return goes through it.
func (h *Hub) answerSeats(st State, start time.Time, waited bool) State {
	st.SeatsOld = h.cfg.Summary != nil && stale(st.SummaryAt, start, h.cfg.SummaryEvery)
	st.Unread = h.unreadPolls(st.Polls)
	st.Old = h.oldPolls(st.Polls, start)
	if waited && st.SeatsOld {
		h.logSeatsWait(st.SummaryAt)
	}
	return st
}

// rememberSeatsWait records that a /api/state wait for a seat read ran out its
// bound with no seat read ending since start, so requests within SummaryEvery of
// it answer at once instead of waiting out apiSeatsBound again.
func (h *Hub) rememberSeatsWait(start time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if at := h.seatsAt; at.IsZero() || at.Before(start) {
		h.seatsGaveUp = h.cfg.Now()
	}
}

// logSeatsWait writes the one line a /api/state request that waited for a seat
// read earns when the table it answers with is still old: the time that table
// was last read, and the last pollSummary's wait for a gate slot and its run,
// which say whether the seat read was starved or failed.
func (h *Hub) logSeatsWait(summaryAt time.Time) {
	h.mu.Lock()
	timing := h.state.Polls["pollSummary"]
	h.mu.Unlock()
	h.logf("/api/state answered with seats_old: summary_at %s, pollSummary waited %d ms, ran %d ms",
		summaryAt.Format(time.RFC3339), timing.WaitMS, timing.RunMS)
}

// unreadHealth names the health of a state whose health reader has never run:
// /api/state answers "unknown" and "health not read yet" rather than a blank
// verdict and line. A read that ran and failed carries its own verdict, which
// this leaves alone.
func unreadHealth(st State) State {
	if st.Health.ReadAt.IsZero() && st.Health.Verdict == "" {
		st.Health.Verdict = "unknown"
		st.Health.Line = "health not read yet"
	}
	return st
}

// logBoundWait writes the one line a /api/state wait that ended by apiStateBound
// earns: the viewers it waited with, and the last health poll's wait for a gate
// slot and its run, which say whether the poll was starved. A health poll that
// has not run yet leaves both times zero.
func (h *Hub) logBoundWait() {
	h.mu.Lock()
	viewers := len(h.subs)
	timing := h.state.Polls["pollHealth"]
	h.mu.Unlock()
	h.logf("/api/state answered without a health read after %s: %d viewers, health poll waited %d ms, ran %d ms",
		apiStateBound, viewers, timing.WaitMS, timing.RunMS)
}

// healthReadSince reports whether the state carries a health read taken at or
// after start. A zero read time never counts.
func (h *Hub) healthReadSince(start time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	at := h.state.Health.ReadAt
	return !at.IsZero() && !at.Before(start)
}

// seatsReadSince reports whether a seat read, successful or failed, ended at
// or after start. A zero time never counts.
func (h *Hub) seatsReadSince(start time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	at := h.seatsAt
	return !at.IsZero() && !at.Before(start)
}

func (h *Hub) stateLocked() State {
	st := h.state
	st.Now = h.cfg.Now()
	st.Viewers = len(h.subs)
	st.Polecats = h.polecatsLocked(st.Now)
	st.Reads = h.readsLocked(st.Now)
	st.CostProviders = h.costProviderRowsLocked(st.Now, st.Reads)
	st.Mango = mangoAt(st.Mango, st.Now)
	st.Strip = stripAlarms(&st)
	return st
}

// stateFrameLocked is the body of the state event: stateLocked without the lists
// that travel as their own events. The Queue and Trend it trims are copies, so
// the lists the hub keeps, and what State returns, are untouched.
func (h *Hub) stateFrameLocked() State {
	st := h.stateLocked()
	if q := st.Queue; q != nil {
		trimmed := *q
		trimmed.Ready, trimmed.Blocked = nil, nil
		st.Queue = &trimmed
	}
	if t := st.Trend; t != nil {
		trimmed := *t
		trimmed.Recent = nil
		st.Trend = &trimmed
	}
	return st
}

// listEvent is one list the state frame leaves out, under the event that sends it.
type listEvent struct {
	name  string
	value any
}

// listEvents names the lists that travel as their own events, each with the value
// the state frame would have carried. A list whose reader has not reported is
// left out.
func (h *Hub) listEvents() []listEvent {
	var out []listEvent
	if t := h.state.Trend; t != nil {
		out = append(out, listEvent{evTrendRecent, t.Recent})
	}
	if q := h.state.Queue; q != nil {
		out = append(out, listEvent{evQueueReady, q.Ready}, listEvent{evQueueBlocked, q.Blocked}, listEvent{evQueueTotals, queueTotals(q)})
	}
	return out
}

// queueTotals is the queue's true counts, sent beside the capped rows: each list
// holds at most queueMaxRows rows per store, so a reader that counts the rows of
// queue.ready or queue.blocked undercounts a longer queue (gt-8hdkh5).
func queueTotals(q *Queue) map[string]int {
	return map[string]int{
		"ready":        q.ReadyTotal,
		"ready_rows":   len(q.Ready),
		"blocked":      q.BlockedTotal,
		"blocked_rows": len(q.Blocked),
	}
}

// listFramesLocked returns the list events to send: every list when all is set,
// otherwise only the lists whose bytes differ from what was last sent. What it
// returns is recorded as sent, so the next call compares against it. A list that
// will not encode is left out and not recorded, so the page keeps the list it had
// and the next call tries again (gt-w346j).
func (h *Hub) listFramesLocked(all bool) [][]byte {
	var out [][]byte
	for _, ev := range h.listEvents() {
		b, err := json.Marshal(ev.value)
		if err != nil {
			continue
		}
		if !all && bytes.Equal(b, h.listSent[ev.name]) {
			continue
		}
		h.listSent[ev.name] = b
		out = append(out, rawFrame(ev.name, b))
	}
	return out
}

// readsLocked stamps each source's staleness against now, so a pane whose
// poller has stopped reporting reads as stale without waiting for the next
// publish. The map is copied, so a page serializing its snapshot cannot race a
// poller writing the hub's own.
func (h *Hub) readsLocked(now time.Time) map[string]ReadStatus {
	if len(h.state.Reads) == 0 {
		return nil
	}
	out := make(map[string]ReadStatus, len(h.state.Reads))
	for source, r := range h.state.Reads {
		r.Stale = r.StaleNow(now)
		out[source] = r
	}
	return out
}

// readOKLocked records a successful read of source: the value in the state is
// current as of now.
func (h *Hub) readOKLocked(source string, every time.Duration) {
	h.setReadLocked(source, ReadStatus{At: h.cfg.Now(), Every: every.Seconds()})
}

// readFailedLocked records that source's newest read failed. The last good
// value stays in the state and At stays at the last successful read, so the
// page ages the value it is showing instead of reading the failure as a
// present-but-empty reading (gt-q6h8e).
func (h *Hub) readFailedLocked(source string, every time.Duration) {
	r := h.state.Reads[source]
	r.Error = true
	r.Every = every.Seconds()
	h.setReadLocked(source, r)
}

func (h *Hub) setReadLocked(source string, r ReadStatus) {
	if h.state.Reads == nil {
		h.state.Reads = map[string]ReadStatus{}
	}
	h.state.Reads[source] = r
}

// broadcastLocked sends one frame to every page. A page whose buffer is full
// is dropped; its EventSource reconnects and is brought up to date again.
func (h *Hub) broadcastLocked(f []byte) {
	for s := range h.subs {
		select {
		case s.C <- f:
		default:
			h.dropLocked(s)
		}
	}
}

func (h *Hub) publishLocked() {
	// The Attention list is rebuilt here rather than where each of its readers
	// lands: a queue item's age is the published instant against the one it was
	// raised at, so a list built once and published again would show a wait that
	// stopped growing (gt-bi6w0).
	h.attentionLocked()
	// The lists go out first, so the page holds them when the state that draws
	// them lands, and each goes out only when it changed (gt-6ecd0).
	for _, f := range h.listFramesLocked(false) {
		h.broadcastLocked(f)
	}
	h.sendStateLocked()
}

// observeLocked runs the alert rules over the state change this poll just made,
// broadcasts each new alert to the open pages, and keeps the last few for
// display. The snapshot it is compared against is the previous poll's, so a
// rule that needs a run length or a transition sees one poll at a time. It
// returns how many alerts it raised, which is a state change of its own.
func (h *Hub) observeLocked(entries []Entry) int {
	next := h.state
	next.Now = h.cfg.Now()
	next.Polecats = h.polecatsLocked(next.Now)
	raised := 0
	for _, al := range h.alerts.Observe(h.prev, next, entries) {
		raised++
		h.addAlertLocked(al)
	}
	h.prev = next
	return raised
}

// addAlertLocked keeps al among the recent alerts and tells the open pages. The
// alerts of the three sources meet here, so this is where the recent list is put
// in order: the alertsKept newest by time, sorted newest first. An alert that
// arrives late with an older time than those kept is the one left out. The list
// is built fresh each time, so a state a reader already holds is not sorted under
// it. An alert that repeats a kept event is neither added nor sent.
func (h *Hub) addAlertLocked(al Alert) {
	if h.repeatsKept(al) {
		return
	}
	recent := keepNewestAlerts(append(append([]Alert(nil), h.state.Alerts...), al), alertsKept)
	sortAlertsNewestFirst(recent)
	h.state.Alerts = recent
	h.sendLocked("alert", al)
}

// repeatsKept reports whether al raises a condition the hub started with: the
// same key as a kept alert and a time inside alertCooldown of it, either side.
func (h *Hub) repeatsKept(al Alert) bool {
	for _, kept := range h.keptAlerts {
		if kept.Key == al.Key && al.At.Sub(kept.At) < alertCooldown && kept.At.Sub(al.At) < alertCooldown {
			return true
		}
	}
	return false
}

// loadKeptEvents puts the alerts the events file kept into the state as the hub
// starts, so a page opens with the feed the town had instead of watching it
// arrive as news: same newest-first, capped order as raised alerts, one per id,
// and no alert event. A failed read is logged once and starts with none.
func (h *Hub) loadKeptEvents() {
	if h.cfg.KeptEvents == nil {
		return
	}
	kept, err := h.cfg.KeptEvents()
	if err != nil {
		h.logf("reading the kept events: %v", err)
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	// One alert per id, latest time wins, a tie the later copy, as the events
	// file folds its lines. The state's own alerts stay, so a restart keeps the
	// ones the hub raised before it.
	alerts := append(append([]Alert(nil), h.state.Alerts...), kept...)
	newest := make(map[string]int, len(alerts))
	for i, al := range alerts {
		if j, seen := newest[al.ID]; !seen || !al.At.Before(alerts[j].At) {
			newest[al.ID] = i
		}
	}
	one := make([]Alert, 0, len(newest))
	for i, al := range alerts {
		if newest[al.ID] == i {
			one = append(one, al)
		}
	}
	h.keptAlerts = one
	h.state.Alerts = keepNewestAlerts(one, alertsKept)
	sortAlertsNewestFirst(h.state.Alerts)
}

// pollAttention feeds the attention queue's wake events to the alerts, so the
// Attention panel lists what the overseer's wake stream holds and the page
// hears each new one. An alert that the events clear, or that the Alerter's own
// alert for the same condition gives way to, leaves the recent list.
func (h *Hub) pollAttention() {
	evs, acks := h.cfg.Attention()
	var queue []attention.Item
	var queueFailed bool
	var queueKnown bool
	if h.cfg.AttentionItems != nil {
		items, err := h.cfg.AttentionItems()
		queue, queueFailed = items, err != nil
		queueKnown = err == nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.queueItems, h.queueFailed, h.queueKnown = queue, queueFailed, queueKnown
	raised, removed := h.alerts.ObserveAttention(evs, acks)
	if len(removed) > 0 {
		gone := make(map[string]bool, len(removed))
		for _, k := range removed {
			gone[k] = true
		}
		kept := h.state.Alerts[:0:0]
		for _, al := range h.state.Alerts {
			if !gone[al.Key] {
				kept = append(kept, al)
			}
		}
		h.state.Alerts = kept
	}
	for _, al := range raised {
		h.addAlertLocked(al)
	}
	if len(removed) > 0 || len(raised) > 0 {
		h.publishLocked()
	}
}

// frame frames v as one event, and returns nil if v will not encode. A null in
// its place would reach the page as an empty value, so every event framed here
// — state, entry, alert and backlog alike — is left out instead, and the next
// publish tries again (gt-utjwd, gt-hndxa).
func frame(event string, v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return rawFrame(event, b)
}

// sendLocked frames v as event and sends it to every page, leaving it out when
// v will not encode (frame). The state goes by sendStateLocked, which also tells
// the page when it cannot be drawn.
func (h *Hub) sendLocked(event string, v any) {
	if f := frame(event, v); f != nil {
		h.broadcastLocked(f)
	}
}

// stateHeldKey is the alert key of a state that will not encode (gt-hndxa).
const stateHeldKey = "state:encode"

// sendStateLocked sends the state to every page. A state that will not encode
// is not published — a null would draw as an empty state — but the drop is
// raised as an alert rather than made silent, and the next poll tries the live
// one again (gt-hndxa).
func (h *Hub) sendStateLocked() {
	f := frame("state", h.stateFrameLocked())
	if f == nil {
		h.stateHeldLocked()
		return
	}
	h.lastState = f
	h.broadcastLocked(f)
}

// stateHeldLocked raises the alert for a state that will not encode, once per
// cooldown so a state that stays broken does not fill the feed with the same
// line (gt-hndxa).
func (h *Hub) stateHeldLocked() {
	al, ok := h.alerts.fire(h.cfg.Now(), LevelWarn, stateHeldKey,
		"the dashboard's state will not encode",
		"the page keeps the last state it drew; the next poll tries the live one again")
	if !ok {
		return
	}
	h.addAlertLocked(al)
}

// rawFrame frames data, which is already JSON, as one event.
func rawFrame(event string, data []byte) []byte {
	return append(append([]byte("event: "+event+"\ndata: "), data...), '\n', '\n')
}

func (h *Hub) pollHealth() {
	hl := h.cfg.Health()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.state.Health = hl
	h.observeLocked(nil)
	h.publishLocked()
}

func (h *Hub) pollMachine() {
	m, err := h.cfg.Machine()
	if err == nil && h.cfg.LoadSample != nil {
		h.cfg.LoadSample(m.At, m.Load1)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err != nil {
		// A dropped sample keeps the last good one: the page ages and greys it
		// rather than reading the failure as a calm machine (gt-q6h8e).
		h.readFailedLocked(SourceMachine, h.cfg.MachineEvery)
		h.publishLocked()
		return
	}
	h.state.Machine = m
	h.state.Loads = append(h.state.Loads, LoadPoint{At: m.At, Load: m.Load1})
	if n := len(h.state.Loads); n > loadHistory {
		h.state.Loads = append([]LoadPoint(nil), h.state.Loads[n-loadHistory:]...)
	}
	h.readOKLocked(SourceMachine, h.cfg.MachineEvery)
	h.publishLocked()
}

// cloudSlowEvery is how often the hub looks again at a machine with no cloud
// patrol. The read itself is two stats, so the cost is not the point: the point
// is that a page open on a machine the patrol does not run on is not told every
// minute that nothing has changed, and the directory appearing is the only news
// there could be.
const cloudSlowEvery = 10 * time.Minute

func (h *Hub) pollCloud() {
	h.mu.Lock()
	now := h.cfg.Now()
	skip := h.cloudAt != nil && h.cloudMissing && now.Sub(*h.cloudAt) < cloudSlowEvery
	h.mu.Unlock()
	if skip {
		return
	}
	c := h.cfg.Cloud()
	if c == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.state.Cloud = c
	h.cloudAt = &now
	// The app power line rides this poll, so a machine with apps to show is
	// read at the page's rate even with no patrol: a stop or start must not sit
	// stale for the slow interval.
	h.cloudMissing = c.NoPatrol && c.Apps == nil
	h.publishLocked()
}

// pollMango holds the town-metrics panel the reader read. The reader names every
// state it cannot read, so the panel is replaced on each poll, missing and error
// included. A reader that hands back nothing named no state at all, so the hub
// names it here: keeping the previous panel would pass an old analysis off as
// the one just read (gt-1wz1k).
func (h *Hub) pollMango() {
	m := h.cfg.Mango()
	if m == nil {
		m = &Mango{At: h.cfg.Now(), State: MangoError, Note: mangoNoPanelRead}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.state.Mango = m
	h.publishLocked()
}

// pollDisk holds the disk rows the reader read. A reader that hands back
// nothing changes nothing, as pollCloud does for a nil: the rows ReadDisk
// returns always name a state, a missing ring included, so only a reader that
// is not wired can hand back nothing.
func (h *Hub) pollDisk() {
	d := h.cfg.Disk()
	if d == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.state.Disk = d
	h.publishLocked()
}

// mangoAt stamps the panel with the freshness its generation time earns at now.
// Freshness is a fact about the clock rather than the poll, so a page open across
// the stale mark sees the panel turn old without waiting for the next read. A
// panel the reader could not use keeps the state its read named: there is no
// generation time to judge (gt-1wz1k).
func mangoAt(m *Mango, now time.Time) *Mango {
	if m == nil || m.GeneratedAt == nil || (m.State != MangoFresh && m.State != MangoStale) {
		return m
	}
	out := *m
	out.State, out.Note = mangoFreshness(*m.GeneratedAt, now)
	return &out
}

func (h *Hub) pollOM() {
	om := h.cfg.OM()
	h.mu.Lock()
	defer h.mu.Unlock()
	if om == nil {
		h.readFailedLocked(SourceOM, h.cfg.OMEvery)
		h.publishLocked()
		return
	}
	h.state.OM = om
	h.readOKLocked(SourceOM, h.cfg.OMEvery)
	h.publishLocked()
}

// pollHold reads the operator's dispatch hold file for the header's chip. A
// nil read is a reader that has nothing to report and leaves the last reading
// standing, the way every other poller does.
func (h *Hub) pollHold() {
	hd := h.cfg.Hold()
	if hd == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.state.Hold = hd
	h.publishLocked()
}

// pollModels fills the header strip. The models come from the reader; the seat
// counts come from the dispatcher's roster, the occupancy a sling is refused
// against (gt-ly90n). The polecat list cannot count them: it carries polecats
// queued, spawning or already released, which hold no working seat.
func (h *Hub) pollModels() {
	m := h.cfg.Models()
	if m == nil {
		return
	}
	// The roster is a bd-backed read, so it runs outside the lock and does not
	// hold up a publish.
	var roster SeatRoster
	if h.cfg.SeatRoster != nil {
		roster = h.cfg.SeatRoster()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cfg.SeatRoster != nil {
		if roster.Read {
			m.Seats = &ModelsSeats{Live: roster.Total, Cap: m.SeatCap}
			for i := range m.SeatRows {
				if m.SeatRows[i].Closed || m.SeatRows[i].Unknown {
					continue
				}
				n := roster.Live[m.SeatRows[i].Agent]
				m.SeatRows[i].Live = &n
			}
		} else {
			m.SeatsUnreadable = true
		}
	}
	h.state.Models = m
	h.publishLocked()
}

// pollUpdate reads the gt update job's run into the feed. A nil read clears the
// section instead of keeping the last one: nil is the reader's answer for no
// run, for an unreadable record, and for a run more than a day old (from its
// end or, while running, its last heartbeat), and a run the reader has stopped
// reporting must not stay in the feed as if it were current.
func (h *Hub) pollUpdate() {
	u := h.cfg.Update()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.state.Update = u
	h.publishLocked()
}

func (h *Hub) pollForgejo() {
	f := h.cfg.Forgejo()
	if f == nil {
		return
	}
	// The hub owns the poll cadence, so it is what tells the page when a
	// snapshot has gone longer than two intervals without a refresh (gt-faml5).
	f.EverySec = h.cfg.ForgejoEvery.Seconds()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.state.Forgejo = f
	h.publishLocked()
}

// pollNews reads the top Hacker News stories for the News pane. It publishes
// without observing: the pane carries its own failures, since Hacker News being
// slow or down is not a town condition the health pill or an alert is for.
func (h *Hub) pollNews() {
	n := h.cfg.News()
	if n == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.state.News = n
	h.publishLocked()
}

// pollDeploys reads the deploy workflows' runs. It is a poller of its own
// rather than part of the Forgejo feed's refresh so the block keeps its own
// 60s clock: a stage change and a run picking up a runner are the two things
// on this page an operator watches in minutes, not three. A nil read is a
// failed one that keeps the last good block, so the page ages and greys it
// rather than drawing figures from a reader that has hung (gt-ve899w).
func (h *Hub) pollDeploys() {
	if h.cfg.Deploys == nil {
		return
	}
	d := h.cfg.Deploys()
	h.mu.Lock()
	defer h.mu.Unlock()
	if d == nil {
		h.readFailedLocked(SourceDeploys, h.cfg.DeploysEvery)
		h.publishLocked()
		return
	}
	h.state.Deploys = d
	h.readOKLocked(SourceDeploys, h.cfg.DeploysEvery)
	h.publishLocked()
}

// pollQuestions reads the overseer's open questions. It runs bd per open
// question, so it keeps the minute clock rather than the feed's three.
func (h *Hub) pollQuestions() {
	q := h.cfg.Questions()
	if q == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.state.Questions = q
	h.publishLocked()
}

// pollOverseer reads the overseer's heartbeat and journal.
func (h *Hub) pollOverseer() {
	o := h.cfg.Overseer()
	if o == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.state.Overseer = o
	h.publishLocked()
}

// pollUsage reads the town's spend over the last day from the usage scan's
// records. It only reads files, so it keeps the minute clock the other slow
// readers use rather than the feed's three seconds.
func (h *Hub) pollUsage() {
	u := h.cfg.Usage()
	if u == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.state.Usage = u
	h.publishLocked()
}

// pollClaudePlan reads the Claude plan meter, and the samples the Cost charts'
// Claude series is folded from, in one poll: the payload carries the series its
// own read returned, so the file is opened once and the charts cannot be drawn
// from a read that did not happen. The status line appends one at most every ten
// minutes, so it keeps the minute clock the other slow readers use.
func (h *Hub) pollClaudePlan() {
	c := h.cfg.ClaudePlan()
	if c == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.state.ClaudePlan = c
	h.state.PlanSamples = c.Samples
	h.rebuildCostChartsLocked()
	h.publishLocked()
}

// pollRework reads the om rework table from the landing worker's review log. It
// reads one small file, so it keeps the minute clock the other slow readers use.
// A nil read is a failed one: the last good table stays and the read status
// marks it failed, as a machine sample's does (gt-o5jkij).
func (h *Hub) pollRework() {
	if h.cfg.Rework == nil {
		return
	}
	r := h.cfg.Rework()
	h.mu.Lock()
	defer h.mu.Unlock()
	if r == nil {
		h.readFailedLocked(SourceRework, h.cfg.ReworkEvery)
		h.publishLocked()
		return
	}
	h.state.Rework = r
	h.readOKLocked(SourceRework, h.cfg.ReworkEvery)
	h.publishLocked()
}

func (h *Hub) pollEscalation() {
	e := h.cfg.Escalation()
	if e == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.state.Escalations = e
	h.publishLocked()
}

// pollFollowups carries the Landings pane's follow-up flow. A read that finds
// no flow clears the field: a stale flow would draw as current (gt-8ncq1t).
func (h *Hub) pollFollowups() {
	var f *FollowupFlow
	if h.cfg.Followups != nil {
		f = h.cfg.Followups()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.state.Followups = f
	h.publishLocked()
}

// attentionLocked rebuilds the Attention panel from the three readers that feed
// it, so its one list is never a picture of a reader the hub has already moved
// past. publishLocked calls it, so every published list is drawn from the
// readers as they stand at that instant.
func (h *Hub) attentionLocked() {
	h.state.Attention = buildAttention(h.state.Escalations, h.state.Questions, h.alerts.Standing(),
		AttentionQueue{Items: h.queueItems, Failed: h.queueFailed}, h.cfg.Now())
}

// PollAttention polls the attention queue once and publishes the panel, as Run
// does every AttentionEvery, without starting the hub's other pollers.
func (h *Hub) PollAttention() { h.pollAttention() }

func (h *Hub) pollDispatch() {
	d := h.cfg.Dispatch()
	if d == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.state.Dispatch = d
	h.observeLocked(nil)
	h.publishLocked()
}

func (h *Hub) pollQueue() {
	q := h.cfg.Queue()
	h.mu.Lock()
	defer h.mu.Unlock()
	if q == nil {
		h.readFailedLocked(SourceQueue, h.cfg.QueueEvery)
		h.publishLocked()
		return
	}
	h.state.Queue = q
	h.state.Rigs = RigRows(q, h.polecats)
	h.readOKLocked(SourceQueue, h.cfg.QueueEvery)
	h.publishLocked()
}

func (h *Hub) pollTrend() {
	tr := h.cfg.Trend()
	if tr == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.state.Trend = tr
	h.publishLocked()
}

func (h *Hub) pollSpend() {
	// A tool that is absent where the dashboard runs has no report to read, and
	// that is not a failed read: the pane carries SpendReason instead.
	var sp json.RawMessage
	if h.cfg.Spend != nil {
		sp = h.cfg.Spend()
	}
	var read SpendRead
	if h.cfg.SpendHours != nil {
		read = h.cfg.SpendHours()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cfg.SpendHours != nil {
		h.state.SpendHours = read.Hours
		h.state.SpendSkipped = read.Skipped
		h.state.SpendHoursReason = read.Reason
	}
	// The hours move on every poll, so the charts are rebuilt on every poll,
	// whether or not the spend report answered: a failed report keeps its last
	// good figures, and the hours are whatever the ledger read gave, or none.
	if len(sp) == 0 {
		h.rebuildCostChartsLocked()
		if h.cfg.Spend != nil {
			h.readFailedLocked(SourceSpend, h.cfg.SpendEvery)
		}
		h.publishLocked()
		return
	}
	h.state.Spend = sp
	h.rebuildCostChartsLocked()
	// The report answered, so the panel draws it and the read is good.
	h.readOKLocked(SourceSpend, h.cfg.SpendEvery)
	h.publishLocked()
}

// rebuildCostChartsLocked rebuilds the Cost panel's charts from the spend
// report, the day's hours, the Claude plan and the samples its dollars come
// from. The caller holds h.mu.
func (h *Hub) rebuildCostChartsLocked() {
	charts := BuildCostCharts(h.cfg.Now(), SpendPerDay(h.state.Spend), h.state.SpendHours, h.state.SpendSkipped, h.state.ClaudePlan, h.state.PlanSamples)
	h.state.CostCharts = &charts
	h.costRows = nil
}

// costProviderRowsLocked builds the panel's rows from the state the charts are
// built from: the default list through BuildCostProviders, or the list a test
// handed the hub so it can add a provider without touching the town's. A
// provider whose reader this hub was not given has no row. The rows are kept
// between snapshots: they are rebuilt when a cost input has changed (costRows is
// cleared) or when the clock has moved what they say about it (costRowsKeyOf),
// since the Jev row's age and the Claude row's unread reason both read now. The
// caller holds h.mu.
func (h *Hub) costProviderRowsLocked(now time.Time, reads map[string]ReadStatus) []CostProvider {
	jev := jevSpendForRows(h.state.JevSpend, reads[SourceJevSpend])
	if key := costRowsKeyOf(jev, h.state.ClaudePlan, now); h.costRows == nil || key != h.costKey {
		h.costRows = h.buildCostRowsLocked(now, jev)
		h.costKey = key
	}
	// The caller gets its own slice, so editing its snapshot cannot reach the
	// kept rows. make, not append to nil, so an empty list still encodes as [].
	rows := make([]CostProvider, len(h.costRows))
	copy(rows, h.costRows)
	return rows
}

// buildCostRowsLocked builds the panel's rows from the state the charts are
// built from, with jev as the Jev row's value. The caller holds h.mu.
func (h *Hub) buildCostRowsLocked(now time.Time, jev *JevSpend) []CostProvider {
	unwired := map[string]bool{
		costProviderDeepSeek: h.cfg.Spend == nil,
		costProviderClaude:   h.cfg.ClaudePlan == nil,
		costProviderJev:      h.cfg.JevSpend == nil,
	}
	var built []CostProvider
	if h.costProviders == nil {
		built = BuildCostProviders(now, h.state.Spend, h.state.ClaudePlan, h.state.CostCharts, jev)
	} else {
		built = buildCostProviders(h.costProviders, now, h.state.Spend, h.state.ClaudePlan, h.state.CostCharts, jev)
	}
	// A town with no provider reader still sends an empty list, so the page can
	// tell none from a reading that did not arrive.
	rows := make([]CostProvider, 0, len(built))
	for _, p := range built {
		if !unwired[p.ID] {
			rows = append(rows, p)
		}
	}
	return rows
}

// jevRowMark is what the Jev row says about its read: whether the read failed
// and whether the figures are the last good ones. The read's age moves it with
// the clock, so it is part of the key the rows are kept under.
type jevRowMark struct {
	failed, stale bool
}

// jevRowMarkOf is the mark a Jev value carries into the rows: none when the
// value is absent or current.
func jevRowMarkOf(jev *JevSpend) jevRowMark {
	if jev == nil {
		return jevRowMark{}
	}
	return jevRowMark{failed: jev.ReadFailed, stale: jev.Stale}
}

// costRowsKey is what the Cost rows read from the clock, besides their cost
// inputs: the Jev row's mark, and the Claude row's reason while its plan is
// unread (the age of the newest sample, and whether its week has reset). No
// other part of the rows moves with now.
type costRowsKey struct {
	jev    jevRowMark
	claude string
}

// costRowsKeyOf is the key the rows are built under at now. The Claude reason is
// taken only while the plan is unread, the same test the Claude row makes before
// it reads the clock, so a fresh plan's rows are not rebuilt as time passes.
func costRowsKeyOf(jev *JevSpend, plan *ClaudePlan, now time.Time) costRowsKey {
	key := costRowsKey{jev: jevRowMarkOf(jev)}
	if plan != nil && (plan.Unavailable || plan.Stale) {
		key.claude = claudePlanUnreadWhy(plan, now)
	}
	return key
}

// jevSpendForRows is the Jev value the Cost rows are built from, marked when
// the stamped read is not current so the row says why instead of drawing the
// last good figures as today's. The state's own value stays as the last good
// read wrote it: the mark is the row's, not the ledger's.
func jevSpendForRows(jev *JevSpend, r ReadStatus) *JevSpend {
	// A failed read is marked whether or not its stamp has aged yet: the mark
	// rests on the read's own error, not only on the stale flag.
	if jev == nil || !(r.Error || r.Stale) {
		return jev
	}
	marked := *jev
	marked.ReadFailed = r.Error
	marked.Stale = true
	return &marked
}

// pollJobs reads the maintenance job list and keeps the last good one across a
// failed read, marked so the pane can say the rows are old rather than current
// (gt-16wpss).
func (h *Hub) pollJobs() {
	j := h.cfg.Jobs()
	h.mu.Lock()
	defer h.mu.Unlock()
	if j == nil {
		h.state.Jobs = jobsFailedRead(h.state.Jobs)
		h.readFailedLocked(SourceJobs, h.cfg.JobsEvery)
		h.publishLocked()
		return
	}
	h.state.Jobs = j
	h.readOKLocked(SourceJobs, h.cfg.JobsEvery)
	h.publishLocked()
}

// jobsFailedRead is the list the hub keeps after a failed read: the last good
// one marked, or an empty marked list when no read has succeeded, so a wired
// reader that fails leaves a marked section rather than none. The last good
// value is copied, not marked in place, since a snapshot already handed out
// still points at it.
func jobsFailedRead(last *Jobs) *Jobs {
	marked := Jobs{Rows: []JobRow{}}
	if last != nil {
		marked = *last
	}
	marked.ReadFailed, marked.Stale = true, true
	return &marked
}

// pollDolt reads the Dolt panel and keeps the last good one across a failed
// read, like the job list beside it.
func (h *Hub) pollDolt() {
	if h.cfg.Dolt == nil {
		return
	}
	d := h.cfg.Dolt()
	h.mu.Lock()
	defer h.mu.Unlock()
	if d == nil {
		h.readFailedLocked(SourceDolt, h.cfg.DoltEvery)
		h.publishLocked()
		return
	}
	h.state.Dolt = d
	h.readOKLocked(SourceDolt, h.cfg.DoltEvery)
	h.publishLocked()
}

// pollBirds keeps the last good rows across a failed read, a nil answer. An
// empty answer is a good read with no rows.
func (h *Hub) pollBirds() {
	if h.cfg.Birds == nil {
		return
	}
	b := h.cfg.Birds()
	h.mu.Lock()
	defer h.mu.Unlock()
	if b == nil {
		h.readFailedLocked(SourceBirds, h.cfg.BirdsEvery)
		h.publishLocked()
		return
	}
	h.state.Birds = b
	h.readOKLocked(SourceBirds, h.cfg.BirdsEvery)
	h.publishLocked()
}

// pollJevSpend keeps the last good Jev row across a failed read, like the
// DeepSeek spend beside it. The two reads fail apart: neither touches the
// other's value or status.
func (h *Hub) pollJevSpend() {
	j := h.cfg.JevSpend()
	capUSD, capErr := h.readJevCap()
	h.mu.Lock()
	defer h.mu.Unlock()
	if j == nil {
		h.readFailedLocked(SourceJevSpend, h.cfg.JevSpendEvery)
		h.refreshJevSummaryLocked(capUSD, capErr)
		h.publishLocked()
		return
	}
	h.state.JevSpend = j
	h.costRows = nil
	h.readOKLocked(SourceJevSpend, h.cfg.JevSpendEvery)
	h.refreshJevSummaryLocked(capUSD, capErr)
	h.publishLocked()
}

// readJevCap reads the configured daily Jev cap through the config reader. It
// returns no cap and no error when none is wired. It is read outside h.mu,
// since it reads a file.
func (h *Hub) readJevCap() (*float64, error) {
	if h.cfg.JevCap == nil {
		return nil, nil
	}
	return h.cfg.JevCap()
}

// refreshJevSummaryLocked rebuilds the JEV summary from the last good
// scorecard and spend row, against capUSD. A cap read that failed is marked
// on the summary, so the page says the cap is unknown rather than unset. The
// caller holds h.mu.
func (h *Hub) refreshJevSummaryLocked(capUSD *float64, capErr error) {
	s := BuildJevSummary(h.state.JevScorecard, h.state.JevSpend, capUSD)
	if s != nil && capErr != nil {
		s.Spend.CapUnreadable = true
	}
	h.state.JevSummary = s
}

// pollJevScorecard publishes the cached scorecard read. A read that failed
// whole keeps the last good panel. The cache itself keeps a battery's last
// good block when a refresh failed, so those blocks arrive already marked
// Kept; a battery left with no line at all is filled from the previous panel.
// It fails apart from the spend row: neither touches the other's value or
// status.
func (h *Hub) pollJevScorecard() {
	sc := h.cfg.JevScorecard()
	capUSD, capErr := h.readJevCap()
	h.mu.Lock()
	defer h.mu.Unlock()
	if sc == nil {
		h.readFailedLocked(SourceJevScorecard, h.cfg.JevScorecardEvery)
		h.refreshJevSummaryLocked(capUSD, capErr)
		h.publishLocked()
		return
	}
	keepLastGoodJevBatteries(h.state.JevScorecard, sc, h.jevGood, h.cfg.Now())
	h.state.JevScorecard = sc
	h.readOKLocked(SourceJevScorecard, h.cfg.JevScorecardEvery)
	h.refreshJevSummaryLocked(capUSD, capErr)
	h.publishLocked()
}

// jevKeptMaxAge is how old a battery line the hub falls back to may be,
// counted from the last good read of its battery, before the page drops it to
// the name alone. The poll is a file read every minute, so an hour is sixty
// polls; a verdict nobody has re-read that long is no longer current.
const jevKeptMaxAge = time.Hour

// keepLastGoodJevBatteries puts prev's line back for every battery the new
// read left with no line (a failed block the cache could not keep), so one
// failed refresh does not blank a line the panel already had, unless that line
// is older than jevKeptMaxAge at now. A block the cache kept already carries
// its own last good line and is left as the reader drew it; its scored_at
// states the age. A battery prev never read stays a placeholder. goodAt
// records each battery's last good read and is updated from sc. sc is
// retallied.
func keepLastGoodJevBatteries(prev, sc *JevScorecard, goodAt map[string]time.Time, now time.Time) {
	last := map[string]JevBattery{}
	if prev != nil {
		for _, b := range prev.Batteries {
			if !b.Failed || b.Kept {
				last[b.Name] = b
			}
		}
	}
	for i, b := range sc.Batteries {
		if !b.Failed {
			goodAt[b.Name] = now
			continue
		}
		if b.Kept {
			continue
		}
		old, ok := last[b.Name]
		if !ok || now.Sub(goodAt[b.Name]) > jevKeptMaxAge {
			continue
		}
		old.Failed, old.Kept = true, true
		sc.Batteries[i] = old
	}
	sc.Tally()
}

// pollSummary keeps the last good seats and ready-to-land readings across a
// failed one. Letting either empty out would read a dropped read as a town with
// no polecats and a drained queue, and would also make the alert rules act on a
// change that never happened: every stalled polecat announced again on
// recovery, and the stuck-queue rule re-armed (gt-q6h8e).
func (h *Hub) pollSummary() {
	s := h.cfg.Summary()
	h.mu.Lock()
	defer h.mu.Unlock()
	prev := h.state.Summary
	h.seatsAt = h.cfg.Now()
	if s.SeatsError {
		h.readFailedLocked(SourceSeats, h.cfg.SummaryEvery)
		if prev != nil {
			s.SeatsCap = prev.SeatsCap
		}
	} else {
		h.polecats = s.Polecats
		h.state.SummaryAt = h.seatsAt
		h.readOKLocked(SourceSeats, h.cfg.SummaryEvery)
	}
	if s.ReadyError {
		h.readFailedLocked(SourceReady, h.cfg.SummaryEvery)
		if prev != nil {
			s.ReadyToLand, s.OldestReady = prev.ReadyToLand, prev.OldestReady
		}
	} else {
		h.readOKLocked(SourceReady, h.cfg.SummaryEvery)
	}
	if s.MainError {
		h.readFailedLocked(SourceMain, h.cfg.SummaryEvery)
		if prev != nil {
			s.MainTip, s.InstalledGT, s.Behind = prev.MainTip, prev.InstalledGT, prev.Behind
		}
	} else {
		h.readOKLocked(SourceMain, h.cfg.SummaryEvery)
	}
	h.state.Summary = &s
	// The seats are half of the Rigs panel: a fresh seat reading re-joins it.
	h.state.Rigs = RigRows(h.state.Queue, h.polecats)
	h.observeLocked(nil)
	h.publishLocked()
}

// polecatsLocked adds the live parts to the summary's polecats: the dispatch
// time off the feed, how long the session has been silent, and the gating
// phase off the landing worker's lines. Working becomes quiet here, not in the
// summary, so a session that goes silent shows within a poll, not a minute.
func (h *Hub) polecatsLocked(now time.Time) []Polecat {
	out := make([]Polecat, len(h.polecats))
	copy(out, h.polecats)
	for i := range out {
		p := &out[i]
		if p.Bead == "" {
			continue
		}
		// The seat's dispatch time is the bead's own clock, read from the
		// town's dispatch record, and it is the same clock the overrun guard
		// judges — see Polecat.Hooked. The feed's dispatch lines are not used
		// for it: the feed is a rolling window with no record of the bead's
		// done events, so its earliest line can belong to an earlier run and
		// would date the Age from a start the guard never uses (gt-tzbtf).
		// Every dispatch writes that record, the scheduled slings included: a
		// scheduled dispatch runs the same sling, which logs the sling event
		// beside its scheduler_dispatch line.
		at := p.Hooked
		if at != nil {
			when := *at
			p.Slung = &when
			if d := now.Sub(when); d > 0 {
				p.ElapsedSec = int64(d / time.Second)
			}
			// The gate time is the overrun guard's own record for the bead, the
			// time it charges that does not count as work; the rest of the age
			// is what the guard counted (gt-1887cf).
			if gate, ok := readSeatGate(h.cfg.BirdsDir, p.Bead); ok {
				p.GateSec = int64(gate / time.Second)
			}
			p.WorkingSec = p.ElapsedSec - p.GateSec
			if p.WorkingSec < 0 {
				p.WorkingSec = 0
			}
			// A seat with a session is starting until its first activity after
			// the sling, and working once it has one; a seat with neither a
			// session nor activity has no phase (gt-1887cf).
			switch {
			case p.LastActive != nil && p.LastActive.After(when):
				p.Phase = PhaseWorking
			case p.HasSession:
				p.Phase = PhaseStarting
			}
		}
		if p.LastActive != nil {
			if d := now.Sub(*p.LastActive); d > 0 {
				p.QuietSec = int64(d / time.Second)
			}
		}
		switch {
		case h.gating[p.Bead] && p.State != StateIdle:
			p.State = StateGating
		case p.State == StateWorking && p.HasSession && time.Duration(p.QuietSec)*time.Second >= QuietAfter:
			p.State = StateQuiet
		}
	}
	return out
}

var (
	// A bead is gated from the worker's "merged ... gating" line until it lands,
	// is rejected, or reports its stage times.
	gateStartRe = regexp.MustCompile(`\[land\] (\S+): merged .*gating`)
	gateEndRe   = regexp.MustCompile(`\[land\] (\S+): (?:stages: |landed |rejected )`)
)

// feedBurstMax is the most entries pollFeed sends as frames of their own; it
// leaves room in a page's 64-frame buffer for the state and alert frames that
// follow.
const feedBurstMax = 32

func (h *Hub) pollFeed() {
	entries := h.cfg.Feed()
	if len(entries) == 0 {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	changed := false
	// A batch longer than a page's buffer (the 2h preface of the first poll on a
	// busy town) goes out as one backlog frame: one entry frame each would fill
	// the buffer and drop the page. The frame carries the whole ring, not just
	// this batch, which is safe because the page's backlog handler replaces its
	// feed rather than appending to it (TestBacklogHandlerReplacesTheFeed).
	burst := len(entries) > feedBurstMax
	for i := range entries {
		h.seq++
		entries[i].Seq = h.seq
		e := entries[i]
		h.ring = append(h.ring, e)
		if m := gateStartRe.FindStringSubmatch(e.Text); m != nil {
			h.gating[m[1]] = true
			changed = true
		} else if m := gateEndRe.FindStringSubmatch(e.Text); m != nil && h.gating[m[1]] {
			delete(h.gating, m[1])
			changed = true
		}
		if !burst {
			h.sendLocked("entry", e)
		}
	}
	if n := len(h.ring); n > h.cfg.RingSize {
		h.ring = append([]Entry(nil), h.ring[n-h.cfg.RingSize:]...)
	}
	if burst {
		h.sendLocked("backlog", h.ring)
	}
	if alerts := h.observeLocked(entries); alerts > 0 {
		changed = true
	}
	if changed {
		h.publishLocked()
	}
}
