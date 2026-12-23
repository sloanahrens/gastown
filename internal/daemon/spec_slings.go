package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/dispatch"
	"github.com/steveyegge/gastown/internal/liveness"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/specdispatch"
	"github.com/steveyegge/gastown/internal/supervisor"
)

// Background slings (gt-5h70s).
//
// A sling spawns a worktree and a session, and on a loaded host it takes from
// one to five minutes. The tick used to wait for its slowest sling before the
// next tick could start. The tick now plans and returns (`gt spec dispatch
// --background-slings`), handing each sling back as a job; the daemon runs each
// job as `gt spec sling --job` on its own goroutine and keeps it in this
// in-flight set until the sling returns. Every later tick is handed the set
// (--in-flight), so it neither slings a running bead again nor gives out a seat
// a running sling is filling.
//
// The set lives in daemon memory. A restart loses it, so an upgrade restart
// waits for the set to empty, up to the sling's own bound (upgradeHold), and
// no sling starts once a restart is pending.

// specSlingHoldLabel is what the upgrade-restart wait line calls the slings in
// flight.
const specSlingHoldLabel = "a spec dispatch sling"

// specSlingFlight is one running sling. job is the tick's job object, passed
// to `gt spec sling` as it came; the bead and its seat are the only parts of
// it the daemon reads, the job's file and test lists being the sling's own
// business (gt-mx656).
type specSlingFlight struct {
	Bead  string `json:"bead"`
	Rig   string `json:"rig"`
	Agent string `json:"agent"`

	job     json.RawMessage
	started time.Time
	// tickSeq is the tick that planned the sling: its outcome is counted back
	// into that tick's record and idle run (gt-pk2q8).
	tickSeq uint64
}

// specSlingResult is how a background sling ended, as the tick that planned it
// counts it: the tick counts every job it hands over as dispatched until the
// sling reports back (gt-pk2q8).
type specSlingResult int

const (
	// specSlingStarted hooked its bead, so the tick's dispatched count stands.
	specSlingStarted specSlingResult = iota
	// specSlingLost ran and came back deferred or failed without hooking its
	// bead: the tick attempted the sling and lost it.
	specSlingLost
	// specSlingNotStarted never ran, so the tick dispatched nothing.
	specSlingNotStarted
)

// specSlings is the in-flight set, keyed by bead: one sling per bead, running
// or queued for a slot (gt-16pqa).
type specSlings struct {
	mu      sync.Mutex
	flights map[string]specSlingFlight
	queue   []specSlingFlight // enqueued and waiting for a slot, oldest first
	running map[string]bool   // beads a chain claimed and has not ended
	// stopped is set by the SIGTERM drain (stop): from then on no sling is
	// queued or claimed, so the set only empties.
	stopped bool
	// idle are the channels a drain waits on, each closed once the set is empty.
	idle []chan struct{}
}

// errSpecSlingHeld is why enqueue refuses a bead that already has a sling in the
// set; errSpecSlingsStopped is why it refuses every sling once the drain stops.
var (
	errSpecSlingHeld     = errors.New("one is already running for it")
	errSpecSlingsStopped = errors.New("the daemon is shutting down; the bead stays ready for the next daemon")
)

// begin adds f to the set unless its bead already has a sling running, and
// reports whether it was added.
func (s *specSlings) begin(f specSlingFlight) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, running := s.flights[f.Bead]; running {
		return false
	}
	if s.flights == nil {
		s.flights = map[string]specSlingFlight{}
	}
	s.flights[f.Bead] = f
	return true
}

// enqueue adds f to the set and queues it for a slot. It refuses a bead that
// already has a sling in the set, and every sling once the set is stopped. The
// check and the add share one lock, so a drain's stop never misses a sling that
// was added before it.
func (s *specSlings) enqueue(f specSlingFlight) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return errSpecSlingsStopped
	}
	if _, held := s.flights[f.Bead]; held {
		return errSpecSlingHeld
	}
	if s.flights == nil {
		s.flights = map[string]specSlingFlight{}
	}
	s.flights[f.Bead] = f
	s.queue = append(s.queue, f)
	return nil
}

// stop is the SIGTERM drain's refusal of new slings. Under the lock it drops the
// slings still waiting for a slot, so no chain claims one after it, and it
// refuses every later enqueue. It returns the dropped slings, for the drain to
// report back as not started, and a channel closed once no sling is in flight:
// at once when none is, else when the last one ends (shutdown_drain.go).
func (s *specSlings) stop() ([]specSlingFlight, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopped = true
	dropped := append([]specSlingFlight(nil), s.queue...)
	for _, f := range dropped {
		delete(s.flights, f.Bead)
	}
	s.queue = nil
	idle := make(chan struct{})
	if len(s.flights) == 0 {
		close(idle)
		return dropped, idle
	}
	s.idle = append(s.idle, idle)
	return dropped, idle
}

// claim takes the oldest queued sling when fewer than limit slings run, and
// reports whether it took one. The sling counts as running from now, so now is
// its start: a queued sling has none (gt-vames).
func (s *specSlings) claim(limit int, now time.Time) (specSlingFlight, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.running) >= limit || len(s.queue) == 0 {
		return specSlingFlight{}, false
	}
	f := s.queue[0]
	s.queue = s.queue[1:]
	f.started = now
	s.flights[f.Bead] = f
	if s.running == nil {
		s.running = map[string]bool{}
	}
	s.running[f.Bead] = true
	return f, true
}

// dropQueued removes every sling waiting for a slot from the set and returns
// them, so a shutdown that runs none of them can report each back (gt-16pqa).
func (s *specSlings) dropQueued() []specSlingFlight {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := append([]specSlingFlight(nil), s.queue...)
	for _, f := range out {
		delete(s.flights, f.Bead)
	}
	s.queue = nil
	s.wakeIdleLocked()
	return out
}

// wakeIdleLocked closes the drain's channels once no sling is in flight. The
// caller holds mu.
func (s *specSlings) wakeIdleLocked() {
	if len(s.flights) > 0 {
		return
	}
	for _, idle := range s.idle {
		close(idle)
	}
	s.idle = nil
}

// queuedBeads names the slings waiting for a slot, in the order they will run.
func (s *specSlings) queuedBeads() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.queue))
	for _, f := range s.queue {
		out = append(out, f.Bead)
	}
	return out
}

// end removes the bead's sling from the set and frees the slot it held.
func (s *specSlings) end(bead string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.flights, bead)
	delete(s.running, bead)
	s.wakeIdleLocked()
}

// list is the running slings in bead order.
func (s *specSlings) list() []specSlingFlight {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]specSlingFlight, 0, len(s.flights))
	for _, f := range s.flights {
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Bead < out[j].Bead })
	return out
}

// newest is when the youngest running sling started; false when none runs. The
// upgrade restart freezes this start as its wait's origin rather than taking
// the oldest's: a sling outlives its own bound only until the kill reaches it,
// and the younger ones behind it may still have most of theirs left (gt-nosod).
func (s *specSlings) newest() (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var at time.Time
	for _, f := range s.flights {
		if at.IsZero() || f.started.After(at) {
			at = f.started
		}
	}
	return at, !at.IsZero()
}

// specSlingBound is how long one background sling may run: the one-sling bound
// the tick used to give a sling.
func specSlingBound() time.Duration { return specDispatchTimeout }

// specSlingContext is the context one background sling runs under: its own
// bound nested in the daemon's context, so a sling cut by a shutdown and one
// that ran out of time are told apart by their contexts (gt-vaivp).
func specSlingContext(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, specSlingBound())
}

// specSlingTimeoutRetries bounds how many slings a bead whose process is killed
// at its bound is given. A kill at the bound is the host's load reaching the
// sling, not a defect in the bead, so the dispatcher clears the label this kill
// writes and slings the bead again; past this many kills the load is not
// clearing, and the label stays for a person (gt-vaivp).
const specSlingTimeoutRetries = specdispatch.TimeoutRetries

// specTickFlight is a running sling as the tick reads it: the bead, the seat it
// occupies, and the start the stagger measures from (gt-vames). The job's file
// and test lists stay out: the tick never reads them (gt-mx656).
type specTickFlight struct {
	Bead  string `json:"bead"`
	Rig   string `json:"rig"`
	Agent string `json:"agent"`
	// omitzero: omitempty has no effect on a time.Time, so a flight with no
	// start time would be written as 0001-01-01T00:00:00Z (gt-fzcge).
	Started time.Time `json:"started,omitzero"`
}

// specTickArgs are the flags every tick runs with: the slings are handed back
// rather than run, and the running ones are named so the tick leaves their
// beads and seats alone. A set that cannot be written down is an error: a tick
// run without it would sling a running bead again, so the caller skips the tick.
func (d *Daemon) specTickArgs() ([]string, error) {
	args := []string{"--background-slings"}
	if flights := d.specSlings.list(); len(flights) > 0 {
		payload := make([]specTickFlight, 0, len(flights))
		for _, f := range flights {
			payload = append(payload, specTickFlight{Bead: f.Bead, Rig: f.Rig, Agent: f.Agent, Started: f.started})
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("writing the in-flight slings: %w", err)
		}
		args = append(args, "--in-flight", string(raw))
	}
	return args, nil
}

// startSpecSlings runs each job a tick handed back in the background. It
// starts none while an upgrade restart is pending: the restart would cut it
// mid-sling (gt-cbaoy), and the bead stays ready for the new daemon's first
// tick. A job it does not run was counted as dispatched by the tick, so its
// outcome is fed back as not started (gt-pk2q8).
//
// At most specSlingInFlightCap jobs run at once (gt-16pqa). A job past the cap
// is queued, still in the in-flight set so the next tick leaves its bead and
// seat alone, and runs when a running sling frees its slot; nothing is dropped.
//
// It returns the beads whose refused jobs it could name, so the caller drops
// the tick's "started in the background" line for them (gt-z0ra6l).
func (d *Daemon) startSpecSlings(jobs []json.RawMessage, tickSeq uint64) map[string]bool {
	// A cap nothing can read starts nothing: the cap is the bound every sling
	// runs under, and an unknown bound must not be guessed in its place
	// (gt-16pqa).
	limit, capErr := d.specSlingInFlightCap()
	notStarted := map[string]bool{}
	for _, raw := range jobs {
		var f specSlingFlight
		f.tickSeq = tickSeq
		if err := json.Unmarshal(raw, &f); err != nil || f.Bead == "" {
			d.logger.Printf("spec_dispatch: sling job unreadable, not run: %v", err)
			// The job names no bead, so each reader drops one lost dispatch
			// without naming which (gt-pk2q8).
			reason := "the job names no bead"
			if err != nil {
				reason = err.Error()
			}
			d.feedSpecSlingOutcome(f, specSlingNotStarted, specDispatchTickEntry{
				Line: "sling job unreadable, not run: " + reason})
			continue
		}
		if capErr != nil {
			reason := "the patrol config could not be read, so max_in_flight is unknown: " + capErr.Error()
			d.logger.Printf("spec_dispatch: %s: sling not started: %s", f.Bead, reason)
			d.feedSpecSlingOutcome(f, specSlingNotStarted, specSlingNotStartedEntry(f.Bead, reason))
			notStarted[f.Bead] = true
			continue
		}
		if d.upgradeRestartDrains() {
			reason := "an upgrade restart is pending; the bead stays ready for the next tick after it"
			d.logger.Printf("spec_dispatch: %s: sling not started: %s", f.Bead, reason)
			d.feedSpecSlingOutcome(f, specSlingNotStarted, specSlingNotStartedEntry(f.Bead, reason))
			notStarted[f.Bead] = true
			continue
		}
		f.job = raw
		if err := d.specSlings.enqueue(f); err != nil {
			reason := err.Error()
			d.logger.Printf("spec_dispatch: %s: sling not started: %s", f.Bead, reason)
			d.feedSpecSlingOutcome(f, specSlingNotStarted, specSlingNotStartedEntry(f.Bead, reason))
			notStarted[f.Bead] = true
			continue
		}
		d.startQueuedSpecSlings(limit)
	}
	if queued := d.specSlings.queuedBeads(); len(queued) > 0 {
		d.logger.Printf("spec_dispatch: %d sling(s) queued behind max_in_flight %d: %s", len(queued), limit, strings.Join(queued, ", "))
	}
	return notStarted
}

// startQueuedSpecSlings starts a chain per free slot and returns once no slot
// is free. Each chain runs its sling, frees the slot, and takes the next
// queued one, so a queue left by this tick or an earlier one drains at the
// cap's pace (gt-16pqa).
func (d *Daemon) startQueuedSpecSlings(limit int) {
	for {
		f, ok := d.specSlings.claim(limit, d.clk().Now())
		if !ok {
			return
		}
		d.specDispatchCycles.Add(1)
		go d.runSpecSlingChain(f, limit)
	}
}

// runSpecSlingChain runs one claimed sling and each queued sling it can take
// as it frees its slot. It stops when the daemon shuts down: a sling cut by
// the shutdown is not a defect of its bead, so no queued sling starts under a
// dead context. The slings still waiting for a slot are reported back as not
// started instead (releaseQueuedSpecSlings).
func (d *Daemon) runSpecSlingChain(f specSlingFlight, limit int) {
	defer d.specDispatchCycles.Done()
	for {
		// One sling is guarded, so a panic in it ends that sling and not the
		// daemon (gt-op6hw6). A recovered panic is a lost sling: the tick counts
		// it lost and the failure path labels the bead, as for a dead process
		// (gt-jo0gvw). The claim, the shutdown check and the release of queued
		// slings stay unguarded: a crash and restart is right there.
		if d.guardIteration("spec_sling", func() { d.runSpecSling(f) }) {
			d.logger.Printf("spec_dispatch: %s: the sling panicked", f.Bead)
			d.failSpecSling(f, "sling panicked", false)
			d.feedSpecSlingOutcome(f, specSlingLost, specDispatchTickEntry{Bead: f.Bead, Rig: f.Rig,
				Line: f.Bead + ": sling panicked, left unassigned"})
		}
		d.specSlings.end(f.Bead)
		if d.ctx != nil && d.ctx.Err() != nil {
			d.releaseQueuedSpecSlings()
			return
		}
		next, ok := d.specSlings.claim(limit, d.clk().Now())
		if !ok {
			return
		}
		f = next
	}
}

// releaseQueuedSpecSlings drops the slings still waiting for a slot when the
// daemon shuts down, and feeds each back as not started: the tick counted every
// job it handed over as dispatched (gt-pk2q8), and a shutdown ran none of them,
// so their beads stay ready for the next daemon's tick (gt-16pqa).
func (d *Daemon) releaseQueuedSpecSlings() {
	d.reportNotStartedSlings(d.specSlings.dropQueued())
}

// reportNotStartedSlings feeds each sling that never ran back to its tick as not
// started, because the daemon shut down before it had a slot.
func (d *Daemon) reportNotStartedSlings(slings []specSlingFlight) {
	for _, f := range slings {
		reason := "the daemon shut down before the sling had a slot"
		d.logger.Printf("spec_dispatch: %s: sling not started: %s", f.Bead, reason)
		d.feedSpecSlingOutcome(f, specSlingNotStarted, specSlingNotStartedEntry(f.Bead, reason))
	}
}

// specSlingInFlightCap is how many background slings the daemon runs at once,
// from the patrol block the tick reads. A town with no patrol block keeps the
// code default. A block that cannot be read is an error and not the default:
// the cap is the bound the setting exists to make, so the caller starts no
// sling it cannot bound (gt-16pqa).
func (d *Daemon) specSlingInFlightCap() (int, error) {
	if d.config == nil || d.config.TownRoot == "" {
		return agentconfig.DefaultSpecMaxInFlight, nil
	}
	pc, err := ReadPatrolConfig(d.config.TownRoot)
	if err != nil {
		// The default comes back with the error so a reader that ignored it
		// still holds a safe bound; the caller refuses to start on it.
		return agentconfig.DefaultSpecMaxInFlight, err
	}
	if pc == nil || pc.Patrols == nil || pc.Patrols.SpecDispatch == nil {
		return agentconfig.DefaultSpecMaxInFlight, nil
	}
	return pc.Patrols.SpecDispatch.InFlightCap(), nil
}

// specSlingNotStartedReason heads the entry of a planned bead the daemon did
// not start, which the idle rule reads as work waiting on neither the
// dispatcher nor a person (gt-pk2q8).
const specSlingNotStartedReason = "sling not started: "

// specSlingNotStartedEntry is the waiting-work entry a job that never ran
// leaves on its tick.
func specSlingNotStartedEntry(bead, reason string) specDispatchTickEntry {
	return specDispatchTickEntry{Bead: bead, Line: bead + ": " + specSlingNotStartedReason + reason}
}

// runSpecSling runs one sling job, logs how it ended and feeds the outcome back
// to the tick that planned it. A sling that fails inside `gt spec sling` is
// labeled and annotated by it, as a failed foreground sling is (spec.go
// specApplyOutcome). A sling whose process is killed at its bound or exits with
// no report never reached those writes, so the daemon makes them
// (failSpecSling).
func (d *Daemon) runSpecSling(f specSlingFlight) {
	ctx, cancel := specSlingContext(d.ctx)
	defer cancel()
	// The sling reports its own bd census to a file of its own beside the
	// tick's sink, which this daemon folds into its census line, so the sling's
	// calls are named by the same log as the tick's (gt-3y319). The owner names
	// this daemon to the design/notes cache its tick filled, so the child's
	// duplicate check reads that file instead of showing every pool bead
	// (gt-nebs9). Both are flags, since the child reads no new GT_ variable.
	censusPath := d.specSlingCensusPath()
	cmd := exec.CommandContext(ctx, d.gtPath, "spec", "sling",
		"--detail-cache-owner", specDetailOwner, "--job", string(f.job), "--census-path", censusPath) //nolint:gosec // G204: gtPath resolved at daemon init
	cmd.Dir = d.config.TownRoot
	cmd.Env = daemonGTEnv(os.Environ())
	start := d.clk().Now()
	out, stderr, err := d.runCmd(cmd)
	took := d.clk().Now().Sub(start)
	elapsed := took.Round(time.Second)
	if err != nil {
		// A sling writes each phase to stderr as it ends, so a sling killed at
		// its bound leaves the phases it did finish (gt-p97r7p).
		phases, last := splitSpecSlingStderr(string(stderr))
		reason := fmt.Sprintf("sling process failed after %s of its %s bound: %v %s", elapsed, specSlingBound(), err, last)
		if len(phases) > 0 {
			d.logger.Printf("spec_dispatch: %s: phases completed before the failure: %s", f.Bead, strings.Join(phases, ", "))
		} else {
			d.logger.Printf("spec_dispatch: %s: the sling reported no phase before the failure", f.Bead)
		}
		// A process that ran out its whole bound was killed by the bound, not
		// by the daemon: the daemon's ctx is untouched, so a canceled sling is
		// the shutdown path, which failSpecSling leaves alone. The run is
		// timed on the daemon's clock so the kill can be answered without
		// waiting one out (gt-vaivp).
		killedAtBound := errors.Is(ctx.Err(), context.DeadlineExceeded) || (took >= specSlingBound() && !exitedOnItsOwn(err))
		d.logger.Printf("spec_dispatch: %s: %s", f.Bead, reason)
		d.failSpecSling(f, reason, killedAtBound)
		d.feedSpecSlingOutcome(f, specSlingLost, specDispatchTickEntry{Bead: f.Bead, Rig: f.Rig,
			Line: f.Bead + ": sling process failed, left unassigned: " + reason})
		return
	}
	r, perr := parseSpecDispatchReport(out)
	for _, line := range d.formatSpecSlingReport(r, perr) {
		d.logger.Printf("spec_dispatch: %s (sling took %s)", line, elapsed)
	}
	// An unreadable report cannot show the bead hooked, so the tick must not
	// keep counting it dispatched: the sling is a loss the health records see
	// (gt-pk2q8).
	if perr != nil {
		d.feedSpecSlingOutcome(f, specSlingLost, specDispatchTickEntry{Bead: f.Bead, Rig: f.Rig,
			Line: f.Bead + ": sling output unreadable: " + perr.Error()})
		return
	}
	result, entry := specSlingResultOf(r, f.Bead)
	d.feedSpecSlingOutcome(f, result, entry)
}

// splitSpecSlingStderr separates a failed sling's phase reports from the rest
// of its stderr, so the log can name the phases a kill cut short while the
// failure reason still quotes a line that is not one of them (gt-d68ibg).
func splitSpecSlingStderr(stderr string) (phases []string, last string) {
	for _, line := range strings.Split(stderr, "\n") {
		line = strings.TrimSpace(line)
		if name, ok := strings.CutPrefix(line, session.PhaseLinePrefix); ok {
			if name = strings.TrimSpace(name); name != "" {
				phases = append(phases, name)
			}
		} else if line != "" {
			last = line
		}
	}
	return phases, last
}

// specSlingCensusPath names the file this sling writes its bd census to: the
// launch time and a sequence, so concurrent slings never share a file and a
// restarted daemon never overwrites rows it left unfolded (gt-3y319).
func (d *Daemon) specSlingCensusPath() string {
	run := fmt.Sprintf("%d-%d", d.clk().Now().UnixNano(), d.specSlingCensusSeq.Add(1))
	return dispatch.SpecSlingCensusPath(d.config.TownRoot, run)
}

// exitedOnItsOwn reports whether err says the process exited by itself with a
// status: a run that took its whole bound and then failed with a normal exit
// code was not killed by the bound, so it is not a timeout kill. A signal death
// has no exit code (-1) and an error that carries none is not a normal exit.
func exitedOnItsOwn(err error) bool {
	var coded interface{ ExitCode() int }
	return errors.As(err, &coded) && coded.ExitCode() >= 0
}

// specSlingResultOf reads how one sling job ended out of its report: `gt spec
// sling --job` makes one decision about its bead, and a report naming none of
// them says the bead was not hooked.
func specSlingResultOf(r specDispatchTickReport, bead string) (specSlingResult, specDispatchTickEntry) {
	var entry specDispatchTickEntry
	switch {
	case len(r.Dispatched) > 0:
		return specSlingStarted, r.Dispatched[0]
	case len(r.Failed) > 0:
		entry = r.Failed[0]
	case len(r.Skipped) > 0:
		entry = r.Skipped[0]
	case len(r.Deferred) > 0:
		entry = r.Deferred[0]
	case r.Hold != "":
		return specSlingNotStarted, specDispatchTickEntry{Bead: bead, Line: bead + ": held: sling not made: " + r.Hold}
	default:
		return specSlingLost, specDispatchTickEntry{Bead: bead, Line: bead + ": sling reported no decision"}
	}
	if entry.Bead == "" {
		entry.Bead = bead
	}
	if entry.Line == "" {
		entry.Line = bead + ": sling did not start"
	}
	return specSlingLost, entry
}

// feedSpecSlingOutcome records one background sling's result where the two
// health readers keep it: the tick record townhealth judges, and the idle run
// the attention rule judges (gt-pk2q8).
func (d *Daemon) feedSpecSlingOutcome(f specSlingFlight, result specSlingResult, entry specDispatchTickEntry) {
	d.correctDispatchTick(f.tickSeq, result)
	d.dispatchIdle.resolveSling(f.tickSeq, f.Bead, entry, result)
}

// correctDispatchTick takes one sling's outcome out of the tick that planned
// it. A sling that never started joins the tick's skipped count; one that ran
// and was lost joins its failed count, which the dispatch field reads as a tick
// that attempted and lost rather than one that turned a bead away on purpose
// (gt-pk2q8).
func (d *Daemon) correctDispatchTick(seq uint64, result specSlingResult) {
	if result == specSlingStarted || seq == 0 {
		return
	}
	d.dispatchTicksMu.Lock()
	defer d.dispatchTicksMu.Unlock()
	for i := len(d.dispatchTicks) - 1; i >= 0; i-- {
		t := &d.dispatchTicks[i]
		if t.seq != seq {
			continue
		}
		if t.Dispatched > 0 {
			t.Dispatched--
		}
		if result == specSlingLost {
			t.Failed++
		} else {
			t.Skipped++
		}
		return
	}
}

// failSpecSling labels and annotates the bead of a sling whose process died
// without reporting, as a failed foreground sling does: the label holds the
// bead out of the queue until an operator clears it.
//
// A kill at the sling's own bound is the host's load, not the bead: the bead
// wears the timeout label and a metadata count of the kills, which the
// dispatcher reads to clear the failure label and sling the bead again until
// specSlingTimeoutRetries kills have spent the retries (gt-vaivp). Every other
// failure drops that pair, so its bead is not retried on a kill's retries.
//
// A kill between the hook and the session start leaves a hook nothing works, so
// a timeout-killed bead is unslung before it is labeled; a polecat with a
// session keeps its bead, since nothing clears the label if that polecat later
// dies (gt-nosod), and a failure that is not the bound leaves the hook alone.
// A bead the daemon could not release stays hooked and unlabeled, and a note on
// it records the hook and the release a person can make (gt-vaivp). A daemon
// shutting down cut the sling itself and leaves the bead as it is.
func (d *Daemon) failSpecSling(f specSlingFlight, reason string, killedAtBound bool) {
	if d.ctx.Err() != nil {
		return
	}
	issue, err := d.workBeads(d.workBeadsEnv(f.Rig), workBeadReadTimeout).Show(f.Bead)
	if err != nil {
		// The label is the one write nothing clears without an operator, so a
		// read that failed withholds it: no read is no evidence the polecat
		// does not own the bead (gt-nosod).
		d.logger.Printf("spec_dispatch: %s: the bead could not be read before the failure label; leaving it unlabeled", f.Bead)
		return
	}
	held, known := specSlingBeadHeld(issue)
	if !known {
		// An empty or unrecognized status is no answer: the label is the one
		// write nothing clears, so only a status that says the bead is not held
		// lets it be written (gt-nosod).
		d.logger.Printf("spec_dispatch: %s: the bead's status is no answer for the failure label; leaving it unlabeled", f.Bead)
		return
	}
	if held {
		if !killedAtBound {
			d.logger.Printf("spec_dispatch: %s: sling died after hooking it; leaving the bead to its polecat and writing no %s label",
				f.Bead, constants.LabelSpecDispatchFailed)
			return
		}
		if released, unconfirmed := d.handBackHalfHooked(f, issue); !released {
			if unconfirmed == "" {
				d.logger.Printf("spec_dispatch: %s: sling died after hooking it; leaving the bead to its polecat and writing no %s label",
					f.Bead, constants.LabelSpecDispatchFailed)
				return
			}
			// The label is the one write nothing clears without an operator,
			// and a polecat the daemon could not unsling may still own the
			// bead (gt-nosod), so only a note records the unconfirmed hook and
			// the release a person can make (gt-vaivp).
			d.beadWrite(f, "bead", "note", f.Bead, specSlingHalfHookNote(f.Bead, issue, unconfirmed))
			return
		}
	}
	if killedAtBound {
		attempt := specdispatch.TimeoutAttempts(issue.Metadata) + 1
		note := fmt.Sprintf("spec-dispatch: sling killed at its %s bound (attempt %d of %d); %s: %s",
			specSlingBound(), attempt, specSlingTimeoutRetries, specSlingTimeoutNext(attempt), reason)
		d.beadWrite(f, "bead", "update", f.Bead,
			"--add-label", constants.LabelSpecDispatchFailed,
			"--add-label", specdispatch.TimeoutLabel,
			"--set-metadata", fmt.Sprintf("%s=%d", specdispatch.TimeoutAttemptsKey, attempt))
		d.beadWrite(f, "bead", "note", f.Bead, note)
		return
	}
	note := "spec-dispatch: " + reason + "; excluded from the queue until label " + constants.LabelSpecDispatchFailed + " is cleared"
	// The pair the timeout retry reads goes with this failure: a bead killed at
	// its bound and then failing for a reason of its own is that reason's bead,
	// and the retry must not sling it again. A spent contention goes the same
	// way, or its label and schedule would hold the bead past a pause for a
	// reason that is no longer its own (gt-nnq9a2).
	d.beadWrite(f, "bead", "update", f.Bead,
		"--add-label", constants.LabelSpecDispatchFailed,
		"--remove-label", specdispatch.TimeoutLabel,
		"--unset-metadata", specdispatch.TimeoutAttemptsKey,
		"--remove-label", specdispatch.ContentionLabel,
		"--unset-metadata", specdispatch.ContentionFirstKey,
		"--unset-metadata", specdispatch.ContentionAttemptsKey,
		"--unset-metadata", specdispatch.ContentionRetryAtKey)
	d.beadWrite(f, "bead", "note", f.Bead, note)
}

// specSlingTimeoutNext is what the note of attempt says happens next: the
// dispatcher clears the label and slings the bead again while a retry is left,
// and the label stays for a person once the retries are spent.
func specSlingTimeoutNext(attempt int) string {
	if attempt < specSlingTimeoutRetries {
		return "the dispatcher clears this label and slings the bead again"
	}
	return "the retries are spent, so the label stays until an operator clears it"
}

// specSlingBeadHeld reports whether the bead a dead sling was running is hooked
// or in progress, so the failure label does not hold out work a polecat owns,
// and whether that could be answered at all. An empty or unrecognized status is
// no answer: known is false, which the caller must read as "leave the bead
// alone", as a failed read is in workBeadStillSubmitted (gt-nosod).
func specSlingBeadHeld(issue *beads.Issue) (held, known bool) {
	switch beads.IssueStatus(strings.TrimSpace(issue.Status)) {
	case beads.IssueStatusHooked, beads.StatusInProgress:
		return true, true
	case beads.StatusOpen, beads.StatusClosed, beads.StatusBlocked, beads.StatusDeferred,
		beads.IssueStatusPinned, beads.StatusTombstone:
		return false, true
	}
	return false, false
}

// handBackHalfHooked unslings a bead a killed sling hooked without starting its
// polecat's session, and reports whether the bead is no longer held. A polecat
// that has a session owns its bead, and unslinging it would take work away from
// an agent mid-task, so the release is gated on the session being gone. A
// daemon with no tmux, or a tmux that cannot answer, hands nothing back: an
// unanswered read is no proof the seat is dead, as the stale-hook reap reads it.
//
// A bead that stays held because nothing could be learned or the release was
// refused comes back with the reason in unconfirmed, which the caller notes on
// the bead; a live polecat's bead comes back with none (gt-vaivp).
func (d *Daemon) handBackHalfHooked(f specSlingFlight, issue *beads.Issue) (released bool, unconfirmed string) {
	holder := strings.TrimSpace(issue.Assignee)
	parts := strings.Split(holder, "/")
	if len(parts) != 3 || parts[1] != "polecats" {
		return false, fmt.Sprintf("%q is not a polecat seat", holder)
	}
	alive, known := d.polecatSessionAlive(parts[0], parts[2])
	if !known {
		d.logger.Printf("spec_dispatch: %s: cannot tell whether %s has a session; leaving the bead hooked", f.Bead, holder)
		return false, "the daemon could not read whether " + holder + " has a session"
	}
	if alive {
		return false, ""
	}
	cmd := exec.CommandContext(d.ctx, d.gtPath, "unsling", f.Bead, holder) //nolint:gosec // G204: gtPath resolved at daemon init
	cmd.Dir = d.config.TownRoot
	cmd.Env = daemonGTEnv(os.Environ())
	if _, stderr, err := d.runCmd(cmd); err != nil {
		d.logger.Printf("spec_dispatch: %s: handing the bead back from %s failed: %v %s", f.Bead, holder, err, lastLine(string(stderr)))
		return false, "gt unsling refused it"
	}
	d.logger.Printf("spec_dispatch: %s: sling died after hooking it and before %s had a session; handed the bead back", f.Bead, holder)
	return true, ""
}

// specSlingHalfHookNote is the note a bead keeps when its sling was killed at
// its bound after hooking it and the daemon could not confirm it released: the
// bead is still hooked, so the note says how to free it (gt-vaivp).
func specSlingHalfHookNote(bead string, issue *beads.Issue, unconfirmed string) string {
	holder := strings.TrimSpace(issue.Assignee)
	return fmt.Sprintf("spec-dispatch: sling killed at its %s bound after hooking this bead to %s, and the bead could not be handed back (%s); if nothing is running it, clear the hook with: gt unsling %s %s",
		specSlingBound(), holder, unconfirmed, bead, holder)
}

// polecatSessionAlive reports whether rig/polecats/name has a live session, and
// whether it could be told. A seat with no tmux session is read where it lives,
// and only a Dead verdict is taken as ended (gt-cblvm6).
func (d *Daemon) polecatSessionAlive(rig, polecat string) (alive, known bool) {
	if d.tmux == nil {
		return false, false
	}
	name := session.PolecatSessionName(d.prefixRegistry().PrefixForRig(rig), polecat)
	alive, err := d.tmux.HasSession(name)
	if err != nil {
		return false, false
	}
	if alive {
		return true, true
	}
	res := d.assessSeatRead(supervisor.SeatIn(d.prefixRegistry(), rig, constants.RolePolecat, polecat), liveness.Input{})
	return false, res.Verdict == liveness.Dead
}

// beadWrite runs one gt bead verb for f in the town root and logs a failure. A
// failed write is reported, not fatal: the sling is already out of the in-flight
// set, and the next tick reads the bead as it stands.
func (d *Daemon) beadWrite(f specSlingFlight, args ...string) {
	cmd := exec.CommandContext(d.ctx, d.gtPath, args...) //nolint:gosec // G204: gtPath resolved at daemon init
	cmd.Dir = d.config.TownRoot
	cmd.Env = daemonGTEnv(os.Environ())
	if _, stderr, err := d.runCmd(cmd); err != nil {
		d.logger.Printf("spec_dispatch: %s: gt %s failed: %v %s", f.Bead, args[1], err, lastLine(string(stderr)))
	}
}

// formatSpecSlingReport renders a sling's report as log lines: one per entry,
// under the name the tick's line gives the same entry.
func (d *Daemon) formatSpecSlingReport(r specDispatchTickReport, parseErr error) []string {
	if parseErr != nil {
		return []string{fmt.Sprintf("unparseable sling output (%v)", parseErr)}
	}
	if r.Hold != "" {
		return []string{"held: sling not made: " + r.Hold}
	}
	var lines []string
	for _, group := range []struct {
		name    string
		entries []specDispatchTickEntry
	}{{"dispatched", r.Dispatched}, {"failed", r.Failed}, {"deferred", r.Deferred}} {
		for _, e := range group.entries {
			lines = append(lines, group.name+": "+e.Line)
		}
	}
	for _, n := range r.Notices {
		lines = append(lines, "note: "+n)
	}
	for _, e := range r.Errors {
		lines = append(lines, "error: "+e)
	}
	return lines
}
