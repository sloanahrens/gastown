package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/peopleeater"
)

// The people_eater patrol (gt-cm5igf): its stable alert keys, Evaluate line mapping and token reader (gt-87dtm9).

// peopleEaterPatrol is the patrol's name in daemon.patrols and in
// daemon.container_off.
const peopleEaterPatrol = "people_eater"

// Alert keys for the patrol's conditions, so a repeat records on the open escalation.
// The proposals-auth key is outside peopleEaterAlertKeys: a good reading clears
// every key it did not raise, and that would close this one on every tick (gt-hle648).
const (
	alertKeyPeopleEaterSoft          = "people_eater:soft"
	alertKeyPeopleEaterUnreachable   = "people_eater:unreachable"
	alertKeyPeopleEaterProposalsAuth = "people_eater:proposals_auth"
)

// peopleEaterProposalsAuthLine is the attention item for a token the service refused on the proposals endpoint (gt-hle648).
const peopleEaterProposalsAuthLine = "people-eater refused the daemon token on the proposals endpoint (HTTP 401 or 403): file_proposals is on but the proposals step cannot run; check the callers purposes proposals and decide"

// peopleEaterAlertKeys is every key the patrol files a condition under, so a
// clear pass can close the ones a reading did not raise.
var peopleEaterAlertKeys = []string{
	alertKeyPeopleEaterSoft,
	alertKeyPeopleEaterUnreachable,
}

// peopleEaterAlertKey returns the stable key for one line of Evaluate's
// answer, and false for a line no key names.
func peopleEaterAlertKey(line string) (string, bool) {
	switch {
	case peopleeater.IsSoft(line):
		return alertKeyPeopleEaterSoft, true
	case peopleeater.IsUnreachable(line):
		return alertKeyPeopleEaterUnreachable, true
	}
	return "", false
}

// peopleEaterConfig returns the patrol's block, or nil when the config names none.
func peopleEaterConfig(cfg *DaemonPatrolConfig) *agentconfig.PeopleEaterConfig {
	if cfg == nil || cfg.Patrols == nil {
		return nil
	}
	return cfg.Patrols.PeopleEater
}

// peopleEaterInterval returns the tick period from the config the loader judged (gt-an93l6).
func peopleEaterInterval(cfg *DaemonPatrolConfig) (time.Duration, error) {
	return peopleEaterConfig(cfg).IntervalDuration()
}

// peopleEaterTokenFile returns the token file path, refusing a relative one built in code (gt-an93l6).
func peopleEaterTokenFile(cfg *DaemonPatrolConfig) (string, error) {
	return peopleEaterConfig(cfg).ParseTokenFile()
}

// peopleEaterURL returns the service URL with its trailing slash trimmed (gt-an93l6).
func peopleEaterURL(cfg *DaemonPatrolConfig) (string, error) {
	return peopleEaterConfig(cfg).ParseURL()
}

// raisePeopleEaterAlerts files each line under its stable key and returns the
// errors of the lines it did not file; a line no key names is reported, never
// filed under a key derived from the line, and a refused filing is returned.
// The caller's clear pass reads the lines, not this result, so a refused key
// stays wanted. It does not share raiseDeepSeekBalanceAlerts's loop: that one
// records the key before the call, so a refused filing would still read as
// raised (gt-og6wag).
func (d *Daemon) raisePeopleEaterAlerts(ctx context.Context, lines []string) error {
	var err error
	for _, line := range lines {
		key, ok := peopleEaterAlertKey(line)
		if !ok {
			err = errors.Join(err, fmt.Errorf("no alert key names the people-eater alert %q, so it was not filed", line))
			continue
		}
		if e := d.escalateAlertCtx(ctx, key, peopleEaterPatrol, line); e != nil {
			err = errors.Join(err, fmt.Errorf("filing the %s alert: %w", key, e))
		}
	}
	return err
}

// clearPeopleEaterAlerts closes the keys a good reading re-checked and did not
// raise, so an alert ends when its condition does. Only a good reading calls
// it: a failed fetch re-checks no condition but reachability.
func (d *Daemon) clearPeopleEaterAlerts(ctx context.Context, raised map[string]bool) error {
	var toClear []string
	for _, key := range peopleEaterAlertKeys {
		if !raised[key] {
			toClear = append(toClear, key)
		}
	}
	if len(toClear) == 0 {
		return nil
	}
	return d.clearAlertsCtx(ctx, "the people-eater reading did not raise this alert", toClear...)
}

// peopleEaterTickSeams are the tick's seams; the token reaches only fetch, report, ideas.weekly and the proposal fetch.
type peopleEaterTickSeams struct {
	readToken func(path string) (token string, configured bool, err error) // an absent file is unconfigured
	fetch     func(ctx context.Context, token string) (peopleeater.Status, error)
	evaluate  func(cur peopleeater.Status, failures int) []string // peopleeater.Evaluate
	report    func(ctx context.Context, token string) error       // unset: no weekly report is recorded
	ideas     ideaSeams                                           // unset: no ideas are filed
	proposals proposalSeams                                       // unset: no proposals are filed or settled
}

// peopleEaterSeamsOf returns the tick's production seams: the token reader, the
// evaluator and a fetch through peopleeater.Fetch. A nil client means
// http.DefaultClient, and the token travels only into Fetch.
func peopleEaterSeamsOf(client *http.Client, baseURL string) peopleEaterTickSeams {
	if client == nil {
		client = http.DefaultClient
	}
	return peopleEaterTickSeams{
		readToken: peopleEaterReadToken,
		fetch: func(ctx context.Context, token string) (peopleeater.Status, error) {
			return peopleeater.Fetch(ctx, client, baseURL, token)
		},
		evaluate: peopleeater.Evaluate,
	}
}

// withIdeaFiling returns s with the ideas seams bound to the weekly fetch, which
// reads through FetchWeekly with the token, and to fileIdeas through f. A nil
// client is http.DefaultClient, as in peopleEaterSeamsOf (gt-sbt4g3).
func withIdeaFiling(s peopleEaterTickSeams, client *http.Client, baseURL string, f ideaFiler) peopleEaterTickSeams {
	if client == nil {
		client = http.DefaultClient
	}
	s.ideas = ideaSeams{
		weekly: func(ctx context.Context, token string) (peopleeater.Weekly, error) {
			return peopleeater.FetchWeekly(ctx, client, baseURL, token)
		},
		file: func(ctx context.Context, week string, ideas []peopleeater.WeeklyIdeaText) ([]string, error) {
			return fileIdeas(ctx, f, week, ideas)
		},
	}
	return s
}

// withProposalFiling returns s with the proposals fetch bound to FetchProposals, which
// reads with the token, the proposals file bound to fileProposals through f, and the
// settle bound to settleGoneProposals through f. settle takes no token and posts
// nothing. A nil client is http.DefaultClient, as in withIdeaFiling (gt-fk6mh8, gt-vg0j9u).
func withProposalFiling(s peopleEaterTickSeams, client *http.Client, baseURL string, f interface {
	proposalFiler
	proposalBeads
}) peopleEaterTickSeams {
	if client == nil {
		client = http.DefaultClient
	}
	s.proposals.fetch = func(ctx context.Context, token string) ([]peopleeater.Proposal, error) {
		return peopleeater.FetchProposals(ctx, client, baseURL, token)
	}
	s.proposals.file = func(ctx context.Context, ps []peopleeater.Proposal) error {
		_, err := fileProposals(ctx, f, ps)
		return err
	}
	s.proposals.settle = func(ctx context.Context, held map[string]bool) error {
		return settleGoneProposals(ctx, f, held)
	}
	return s
}

// newBeadsIdeaFiler returns the production filer: idea beads go through the
// town's .beads store, with bd at bdPath (gt-sbt4g3).
func newBeadsIdeaFiler(townRoot, bdPath string) *beadsIdeaFiler {
	return &beadsIdeaFiler{client: beads.NewPinned(filepath.Join(townRoot, ".beads"), beads.WithBin(bdPath))}
}

// startPeopleEaterTicker makes the patrol's own ticker whether or not the patrol
// is on, so a reload that switches it on runs from the next tick; a tick while it
// is off does nothing, since the tick checks isPatrolActive (gt-9866my). A town
// that names no people_eater block, or disables it, gets the default interval.
// An interval the config refuses gets a nil channel and stop func, as it is logged.
func (d *Daemon) startPeopleEaterTicker() (<-chan time.Time, func()) {
	every, err := peopleEaterInterval(d.patrol())
	if err != nil {
		d.logger.Printf("people_eater patrol not started: %v", err)
		return nil, nil
	}
	newTicker := d.newPeopleEaterTicker
	if newTicker == nil {
		return d.patrolTicker(peopleEaterPatrol, every)
	}
	ticks, stop := newTicker(every)
	d.logger.Printf("people_eater ticker started (interval %v)", every)
	return ticks, stop
}

// triggerPeopleEater runs one tick when the patrol is active, logging any setting or tick error with the people_eater: prefix.
func (d *Daemon) triggerPeopleEater() {
	if d.config == nil || !d.isPatrolActive(peopleEaterPatrol) {
		return
	}
	ctx := d.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cfg := d.patrol()
	file, err := peopleEaterTokenFile(cfg)
	if err == nil {
		var url string
		if url, err = peopleEaterURL(cfg); err == nil {
			s := peopleEaterSeamsOf(d.peopleEaterHTTP, url)
			client := d.peopleEaterHTTP
			if client == nil {
				client = http.DefaultClient
			}
			s.report = func(ctx context.Context, token string) error {
				return peopleeater.RecordWeekly(ctx, client, url, token, d.config.TownRoot, d.clk().Now())
			}
			if block := peopleEaterConfig(cfg); block != nil && block.FileIdeas {
				s = withIdeaFiling(s, d.peopleEaterHTTP, url, newBeadsIdeaFiler(d.config.TownRoot, d.bdPathOrDefault()))
			}
			if block := peopleEaterConfig(cfg); block != nil && block.FileProposals {
				s = withProposalFiling(s, d.peopleEaterHTTP, url, newBeadsProposalFiler(d.config.TownRoot, d.bdPathOrDefault()))
			}
			err = d.runPeopleEaterTick(ctx, &d.peopleEater, s, file)
		}
	}
	if err != nil {
		d.logger.Printf("people_eater: %v", err)
		return
	}
	// A nil return also covers an unconfigured tick, which checked no spend, so
	// record only a tick that checked it: gt jobs shows this record as the last run.
	d.peopleEater.mu.Lock()
	checked := d.peopleEater.checked
	d.peopleEater.mu.Unlock()
	if checked {
		d.recordPatrolRun(&d.peopleEaterRun, peopleEaterPatrol, d.clk().Now())
	}
}

// startPeopleEaterTick runs one tick on its own goroutine under f; a tick that arrives while one still runs is skipped and logged.
func (d *Daemon) startPeopleEaterTick(f *peopleEaterFlight) {
	if !f.Begin() {
		d.logger.Printf("people_eater: previous tick still running, skipping")
		return
	}
	go func() {
		defer f.End()
		defer d.recoverPatrolPanic("people_eater_patrol")
		d.triggerPeopleEater()
	}()
}

// onPeopleEaterBeat is the run loop's call on each tick of the patrol's ticker: it starts one tick unless a shutdown is in progress (gt-pu8ep5).
func (d *Daemon) onPeopleEaterBeat() {
	if d.isShutdownInProgress() {
		return
	}
	d.startPeopleEaterTick(&d.peopleEaterFlight)
}

// peopleEaterState is the patrol's state across ticks: mu guards failures (the count
// of consecutive failed fetches, reset to zero by a good reading), unconfiguredSaid (the unconfigured line was said for this absence) (gt-wyq1ud), ideas (the week last filed) and checked (the last tick fetched the status, so it checked the spend).
type peopleEaterState struct {
	mu               sync.Mutex
	failures         int
	unconfiguredSaid bool
	checked          bool
	ideas            ideaState
}

// runPeopleEaterTick runs one tick. A canceled context returns before reading the
// token or logging; an absent token says unconfigured once per absence, a token read re-arms it, and a read error is returned.
// A failed fetch counts one failure, raises the alerts that count owes, and returns
// the fetch error joined with any raise error. A good reading resets the failure
// count, raises the alerts it owes, clears the keys it did not ask for, and returns
// the raise and clear errors joined; a key whose filing failed is still wanted, so
// it stays open. When the report seam is set, a good reading then records the weekly
// report (gt-ym0s0a); its failure is logged as people_eater: weekly report: and not
// returned, so the spend check is still recorded. When both idea seams are set, a
// good reading also files the week's ideas, and that error is joined in without
// raising an alert. When all three proposal seams are set, a good reading then runs
// the proposals step with the token (gt-r39oic) and joins its error in. A refusal
// wrapping ErrUnauthorized also raises the proposals-auth alert, and a failed raise
// of it is joined in (gt-hle648).
// A proposals step that returns nil clears that alert, and a failed clear is joined
// in; a step that errs, or a tick that does not run it, clears nothing (gt-gihbah).
func (d *Daemon) runPeopleEaterTick(ctx context.Context, st *peopleEaterState, s peopleEaterTickSeams, tokenFile string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	token, configured, err := s.readToken(tokenFile)
	if err != nil {
		return fmt.Errorf("reading the token file: %w", err)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.checked = false
	if !configured {
		if !st.unconfiguredSaid {
			d.logger.Printf("people_eater: unconfigured: no token at %s; not checking the spend", tokenFile)
		}
		st.unconfiguredSaid = true
		return nil
	}
	st.unconfiguredSaid = false
	status, err := s.fetch(ctx, token)
	if err != nil {
		st.failures++
		raiseErr := d.raisePeopleEaterAlerts(ctx, s.evaluate(peopleeater.Status{}, st.failures))
		return errors.Join(err, raiseErr)
	}
	st.checked = true
	st.failures = 0
	lines := s.evaluate(status, 0)
	wanted := make(map[string]bool, len(lines))
	for _, line := range lines {
		if key, ok := peopleEaterAlertKey(line); ok {
			wanted[key] = true
		}
	}
	raiseErr := d.raisePeopleEaterAlerts(ctx, lines)
	clearErr := d.clearPeopleEaterAlerts(ctx, wanted)
	if s.report != nil {
		if err := s.report(ctx, token); err != nil {
			d.logger.Printf("people_eater: weekly report: %v", err)
		}
	}
	var ideaErr error
	if s.ideas.weekly != nil && s.ideas.file != nil {
		ideaErr = fileWeeklyIdeas(ctx, &st.ideas, s.ideas, token)
	}
	var proposalErr error
	proposalsRan := false
	if s.proposals.fetch != nil && s.proposals.file != nil && s.proposals.settle != nil {
		proposalsRan = true
		proposalErr = runProposals(ctx, s.proposals, token)
	}
	var proposalAlertErr error
	if errors.Is(proposalErr, peopleeater.ErrUnauthorized) {
		if e := d.escalateAlertCtx(ctx, alertKeyPeopleEaterProposalsAuth, peopleEaterPatrol, peopleEaterProposalsAuthLine); e != nil {
			proposalAlertErr = fmt.Errorf("filing the %s alert: %w", alertKeyPeopleEaterProposalsAuth, e)
		}
	}
	var proposalClearErr error
	if proposalsRan && proposalErr == nil {
		if e := d.clearAlertsCtx(ctx, "the proposals step ran without an auth refusal", alertKeyPeopleEaterProposalsAuth); e != nil {
			proposalClearErr = fmt.Errorf("clearing the %s alert: %w", alertKeyPeopleEaterProposalsAuth, e)
		}
	}
	return errors.Join(raiseErr, clearErr, ideaErr, proposalErr, proposalAlertErr, proposalClearErr)
}

// peopleEaterReadToken returns the trimmed token at path; an error names the path, never the token.
func peopleEaterReadToken(path string) (string, bool, error) {
	data, err := os.ReadFile(path) //nolint:gosec // G304: the path is the operator's token file
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("%s: %w", path, err)
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", false, fmt.Errorf("%s holds no token after trimming whitespace", path)
	}
	return token, true, nil
}

const peopleEaterJoinWait = 10 * time.Second

// stopPeopleEaterPatrol stops the patrol's ticker and joins a running tick,
// bounded, so Run leaves no tick reading the service after the daemon is gone.
func (d *Daemon) stopPeopleEaterPatrol(stop func(), f *peopleEaterFlight, bound time.Duration) {
	if stop != nil {
		stop()
	}
	if bound <= 0 {
		bound = peopleEaterJoinWait
	}
	if !f.Drained(bound) {
		d.logger.Printf("people_eater: a tick is still running %s after the ticker stopped; Run leaves without it", bound)
	}
}
