package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gofrs/flock"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/deadseats"
	"github.com/steveyegge/gastown/internal/dispatch"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/seatfacts"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/specdispatch"
	"github.com/steveyegge/gastown/internal/style"
	"github.com/steveyegge/gastown/internal/tmux"
)

// Polecat seat pool (gt-md4z, gt-jzr1).
//
// polecat_pool.seats caps how many polecats run on each agent at once: a seat's
// cap of live sessions, after which a sling for that agent is refused rather
// than spawning an unbounded run of paid sessions (10 polecats on a 3+3 town,
// spend pace $2.62/h).
//
// max_total (gt-bcpj5) is the cap beside those: live polecats across every
// seat, so a town whose seats are each inside their own cap has a number that
// bounds them together.

// reworkLabel marks a bead whose MR came back with findings. The landing-queue
// backpressure guard lets a rework through a full queue (sling_backpressure.go).
const reworkLabel = "rework"

// poolBead is the bead shape the sling guards read. Type and Labels come from
// `bd show --json`; both are empty when that lookup failed.
type poolBead struct {
	ID     string
	Type   string
	Labels []string
}

// hasLabel reports whether the bead carries label, ignoring case and
// surrounding space.
func (b poolBead) hasLabel(label string) bool {
	for _, l := range b.Labels {
		if strings.EqualFold(strings.TrimSpace(l), label) {
			return true
		}
	}
	return false
}

// poolSession is what the policy needs to know about one occupied seat: a live
// polecat session, an in-flight seat claim, a seat mid-landing, or a seat whose
// session is gone while its bead is still hooked (deadHooked).
type poolSession struct {
	name    string
	agent   string // the agent the seat's record names; empty when it names none
	created time.Time
	// sandbox is the gateway's name for the seat's sandbox: a live session's
	// own name, and the session name a dead-hooked seat no longer has (its name
	// carries dead/ instead). Empty for a claim or a landing seat, which has no
	// sandbox by kind. The pool reconciliation compares it with the gateway's
	// listing (pool_reconcile.go), and skips a claim or a landing seat whatever
	// this field holds, so such a seat is never counted and a running sandbox of
	// its name is uncounted.
	sandbox string
	// rig and polecat name the seat this session runs, parsed from the session's
	// GT_ROLE. Empty for a claim or a landing seat, which name no live polecat.
	rig     string
	polecat string
	// deadHooked marks a seat inside Live that no tmux session holds: its
	// polecat crashed with the bead still hooked and is waiting for its
	// supervised restart (gt-tldj4). It counts, and naming it explains a full
	// seat that has fewer live sessions than its number.
	deadHooked bool
	// deadClass names the disposition class of a dead-hooked seat: its
	// ReuseStatus, "working" for a WORKING verdict, the verdict when it has no
	// ReuseStatus, or "unread" when its hook or state read failed (gt-fp32o8).
	// Empty for every seat that is not dead-hooked.
	deadClass string
	// parkedStale marks a parked seat with no session that has been parked
	// longer than agentpause.ParkedSeatRelease: it no longer holds its seat
	// (gt-t7k92). poolHeldCount, poolSeatCount and the roster's Live skip it;
	// the roster lists it apart so a seat that stopped counting is still visible.
	parkedStale bool
	// landing marks a seat mid-landing: its polecat ran gt done and the
	// landing worker has not closed its bead (poolLandingSessions).
	landing bool
	// agentWorking marks a live session whose agent bead names an active
	// state. `gt polecat list` reads that seat as WORKING, which counts toward
	// capacity, so neither a sandbox record nor a stale intent record frees it
	// (gt-v5n2be).
	agentWorking bool
	// claim marks a seat another sling reserved before its session existed
	// (poolSeatLedger.claimSessions). It holds the seat like a session does, and
	// a refusal names it as a source of its count (gt-cx16fq).
	claim bool
	// hookedBead is the id of the live work the seat's hook reference (or the
	// bead its claim or landing record names) holds, "" when it names none or
	// cannot be read as live work. The spec dispatcher matches it against the
	// slings still running, so a running sling and the seat it already fills
	// count once (gt-75fma5).
	hookedBead string
	// runsNothing marks a counted dead-hooked seat whose measured read found
	// nothing held and nobody working (seatRunsNothing): a seat the pool counts
	// that runs no worker in its sandbox (gt-p1og4z). A seat whose state read
	// errored is not proven to run nothing, so it never carries the mark.
	runsNothing bool
}

// poolHeldCount counts the sessions that hold a pool seat: every session but a
// parkedStale one, whose seat is released (gt-t7k92). Every tally of the pool's
// seats reads through it or poolSeatCount, so a released seat is skipped by the
// router, the dispatch-check patrol and the roster alike without any caller
// opting in.
func poolHeldCount(sessions []poolSession) int {
	return poolOccupancy(sessions).Total
}

// poolSeatCount counts the polecat sessions holding agent's seat, released
// parked seats excluded. An empty agent has no seat to count.
//
// This is the pool's one count of itself, shared by the admission decision
// (choosePoolAgent) and the idle-seat patrol (gt daemon dispatch-check). The
// patrol must not count seats its own way: a nudge that named room the next
// sling would refuse is worse than no nudge, because it spends an agent's
// attention to produce a refusal (gt-59o9).
func poolSeatCount(agent string, sessions []poolSession) int {
	if agent == "" {
		return 0
	}
	return poolOccupancy(sessions).ByAgent[agent].Total
}

// poolSeatOf returns agent's entry in the seat map.
func poolSeatOf(pool *config.PolecatPool, agent string) (config.SeatConfig, bool) {
	if pool == nil || agent == "" {
		return config.SeatConfig{}, false
	}
	seat, ok := pool.Seats[agent]
	return seat, ok
}

// poolSeatPinnedOnly reports whether agent's seat takes only beads labeled for
// its agent (pinned_only), so a sling that names no agent never lands on it.
func poolSeatPinnedOnly(pool *config.PolecatPool, agent string) bool {
	seat, ok := poolSeatOf(pool, agent)
	return ok && seat.PinnedOnly
}

// poolSeatAgents lists the seat map's agents in the loader's order, sorted by
// name, so every choice made from the map is repeatable.
func poolSeatAgents(pool *config.PolecatPool) []string {
	if pool == nil {
		return nil
	}
	agents := make([]string, 0, len(pool.Seats))
	for agent := range pool.Seats {
		agents = append(agents, agent)
	}
	sort.Strings(agents)
	return agents
}

// poolSeatClosedAt reports whether agent's seat is inside its closed window at
// now. A seat with no window is always open. A window the loader would refuse
// (a bad zone or range, or no timezone) reads as closed: the town checked the
// map at start, so a window that cannot be read here is a map nobody vetted,
// and the cost rule behind a window is safer kept than guessed away.
func poolSeatClosedAt(pool *config.PolecatPool, agent string, now time.Time) bool {
	seat, ok := poolSeatOf(pool, agent)
	if !ok || seat.Closed == "" {
		return false
	}
	w, err := config.SeatWindow(pool, seat)
	if err != nil {
		return true
	}
	return w.Closed(now)
}

// poolDefaultAgent is the agent a sling that named none runs on: the seat open
// at now with the most room (its cap less its live polecats), the first by name
// when several tie. It is "" when no open seat has room. A sling that names no
// agent has no label to honor, so it goes where there is the most room, which
// spreads the town's polecats over the seats rather than filling one; the
// dispatcher, which draws at random, never asks (it names the agent it drew).
// A seat inside its closed window is no candidate: this sling chose no seat, so
// nothing in it asked to spend on a seat the town shut. A pinned-only seat is no
// candidate either: it takes only beads labeled for its agent, and this sling
// names no bead's agent (gt-xtuet).
func poolDefaultAgent(pool *config.PolecatPool, sessions []poolSession, now time.Time) string {
	best, bestRoom := "", 0
	for _, agent := range poolSeatAgents(pool) {
		if poolSeatClosedAt(pool, agent, now) || poolSeatPinnedOnly(pool, agent) {
			continue
		}
		room := pool.Seats[agent].Cap - poolSeatCount(agent, sessions)
		if room > bestRoom {
			best, bestRoom = agent, room
		}
	}
	return best
}

// poolPinnedAgent is the agent a bead's agent:<name> label asks for, when the
// pool has a seat for it, read the way the dispatcher reads it
// (specdispatch.Spec.PinnedAgents). It is "" when the bead carries no label, or
// when its labels name no seat the pool can honor: two that disagree, or a name
// with no seat. Those are not routed unlabeled; poolUnseatableLabel refuses them.
func poolPinnedAgent(pool *config.PolecatPool, labels []string) string {
	pinned := specdispatch.Spec{Labels: labels}.PinnedAgents()
	if len(pinned) != 1 {
		return ""
	}
	if _, ok := poolSeatOf(pool, pinned[0]); !ok {
		return ""
	}
	return pinned[0]
}

// poolUnseatableLabel refuses a bead whose agent: labels no seat can honor: two
// that disagree, or one naming no seat in the pool. The spec dispatcher skips
// such a bead and never falls back to another agent's seat (spec-dispatcher.md,
// "Choosing a seat"), so the sling refuses it too instead of routing it
// unlabeled. A pool with no seats has no opinion on labels, as poolDefaultAgent
// has none, and passes them through.
func poolUnseatableLabel(pool *config.PolecatPool, labels []string) error {
	if pool == nil || len(pool.Seats) == 0 {
		return nil
	}
	pinned := specdispatch.Spec{Labels: labels}.PinnedAgents()
	switch {
	case len(pinned) > 1:
		return &poolBackpressureError{
			Reason: fmt.Sprintf("pool: conflicting %s labels (%s) -> no seat for a bead that names one agent", specdispatch.AgentLabelPrefix, strings.Join(pinned, ", ")),
			Raise:  "the bead's " + specdispatch.AgentLabelPrefix + " labels",
		}
	case len(pinned) == 1:
		if _, ok := poolSeatOf(pool, pinned[0]); !ok {
			return &poolBackpressureError{
				Reason: fmt.Sprintf("pool: pinned to %s, which has no seat in the pool -> no seat for the bead labeled for it", pinned[0]),
				Raise:  "polecat_pool.seats." + pinned[0],
			}
		}
	}
	return nil
}

// poolBeadAgent is poolPinnedAgent for the bead beadID, read from bd.
func poolBeadAgent(stores slingStores, townRoot, beadID string) (string, error) {
	return poolBeadAgentWith(townRoot, beadID, time.Now(), stores.show, poolTownSettings)
}

// poolTownSettings is the town's settings file, which holds its seat pool.
func poolTownSettings(townRoot string) (*config.TownSettings, error) {
	return config.LoadOrCreateTownSettings(config.TownSettingsPath(townRoot))
}

// poolBeadAgentWith is poolBeadAgent over the bead and settings readers it is
// handed. The label decides the seat, so a read that fails refuses the sling: a
// bead whose label cannot be read must not take the unlabeled route, where a
// pinned-only bead would run on an open seat. A town without a pool never reads
// the bead, as a pool with no seats has no opinion on labels. Settings that
// cannot be read leave that unknown, so the bead is read and only one that
// carries an agent: label is refused: an unlabeled bead has no seat to honor,
// and the spawn stops on the same unreadable settings when it picks the seat's
// backend. A label the pool cannot seat, or whose seat is closed at now, is a
// refusal too (poolUnseatableLabel, poolLabelRoute).
func poolBeadAgentWith(townRoot, beadID string, now time.Time,
	show func(townRoot, beadID string) (*beads.Issue, error),
	settings func(townRoot string) (*config.TownSettings, error),
) (string, error) {
	if beadID == "" {
		return "", nil
	}
	ts, settingsErr := settings(townRoot)
	if settingsErr == nil && (ts == nil || ts.PolecatPool == nil || len(ts.PolecatPool.Seats) == 0) {
		return "", nil
	}
	issue, err := show(townRoot, beadID)
	if err != nil {
		return "", fmt.Errorf("could not read %s for its %s label: %w", beadID, specdispatch.AgentLabelPrefix, err)
	}
	if issue == nil {
		return "", fmt.Errorf("could not read %s for its %s label: no bead returned", beadID, specdispatch.AgentLabelPrefix)
	}
	if settingsErr != nil {
		if len(specdispatch.Spec{Labels: issue.Labels}.PinnedAgents()) == 0 {
			return "", nil
		}
		return "", fmt.Errorf("could not read town settings for %s's %s label: %w", beadID, specdispatch.AgentLabelPrefix, settingsErr)
	}
	if err := poolUnseatableLabel(ts.PolecatPool, issue.Labels); err != nil {
		return "", err
	}
	return poolLabelRoute(ts.PolecatPool, poolPinnedAgent(ts.PolecatPool, issue.Labels), now)
}

// poolLabelRoute is the seat a bead's agent: label asks for, or the refusal when
// that seat is inside its closed window at now. agent is the label's seat ("" for
// none). A labeled bead waits for its seat rather than running on another model,
// as the spec dispatcher makes it wait (specdispatch ChooseSeat), so the sling
// refuses here and does not fall back to an open seat.
func poolLabelRoute(pool *config.PolecatPool, agent string, now time.Time) (string, error) {
	if agent == "" || !poolSeatClosedAt(pool, agent, now) {
		return agent, nil
	}
	return "", &poolBackpressureError{
		Reason: fmt.Sprintf("pool: %s's seat is closed until its window opens, and the bead is labeled for it -> no seat for it", agent),
		Raise:  "polecat_pool.seats." + agent + ".closed",
	}
}

// poolRequestedAgent is the agent a sling asks the pool for: the --agent it was
// given, else the one beadID's agent: label names through pinned (gt-5h1r7). A
// label whose seat is closed refuses the request (poolLabelRoute).
func poolRequestedAgent(townRoot, agent, beadID string, pinned func(townRoot, beadID string) (string, error)) (string, error) {
	if agent != "" || beadID == "" || pinned == nil {
		return agent, nil
	}
	return pinned(townRoot, beadID)
}

// poolOwnsAgent reports whether requested names a seat the pool controls. An
// empty request has no seat to leave alone, so it is trivially "owned": the
// pool is free to pick for it. Both choosePoolAgent and the router's own-error
// fallbacks (a tmux-listing or seat-claim read failure) test this same
// question — a seat the pool never owned is not the pool's to override on a
// hiccup any more than it is the pool's to admit (gt-67fj, gt-gcrk).
func poolOwnsAgent(pool *config.PolecatPool, requested string) bool {
	if requested == "" {
		return true
	}
	_, ok := poolSeatOf(pool, requested)
	return ok
}

// poolSeatCapKey is the polecat_pool key that caps agent's seat, which a
// refusal names so the operator raises the number that held the sling.
func poolSeatCapKey(agent string) string {
	return "polecat_pool.seats." + agent + ".cap"
}

// choosePoolAgent decides the agent for a new polecat given the pool, the agent
// the caller asked for, and the live polecat sessions. It is pure. It returns
// "" with an empty reason when the pool has no opinion, so the caller keeps the
// agent it asked for (or the town's default agent when it asked for none), and
// refused when the seat is at its cap, so the caller stops the sling instead of
// spawning past it.
//
// requested is the agent named on the command line (--agent), including any
// agent recorded at sling time. An agent with no seat leaves the pool nothing
// to admit, and the request stands untouched (gt-4lbz). A request for an agent
// with a seat is admitted by that seat's cap like any other sling; a cap of 0
// is a closed seat and refuses. A request that names none goes to the seat with
// the most room among the seats open now and not pinned-only (poolDefaultAgent),
// and is refused when no seat has any.
//
// raise names the polecat_pool key whose cap refused the sling — the seat's cap
// for a seat, max_total for the town's total — so the refusal can say what to
// raise rather than pointing at a key that would not move. It is empty unless
// the sling was refused.
//
// A request for an agent with no seat still answers to the town's total: a
// seat's cap is that agent's alone, so another agent's request is none of the
// pool's business, but max_total is a cap on the town, and a request for any
// agent adds one of the polecats it bounds (gt-bcpj5).
//
// A seat's closed window bounds a choice, not a request: a sling that names no
// agent is placed only on a seat open at now, while a sling that names a closed
// seat's agent is an operator or a script naming an agent, and it is admitted by
// the cap alone.
func choosePoolAgent(pool *config.PolecatPool, requested string, sessions []poolSession, now time.Time) (agent, reason string, refused bool, raise string) {
	if pool == nil {
		return "", "pool: no polecat pool configured", false, ""
	}
	if total := pool.GetMaxTotal(); total > 0 && poolHeldCount(sessions) >= total {
		agent = poolRefusalAgent(pool, requested)
		return agent, fmt.Sprintf("pool: total full (%d/%d across every seat%s) -> no seat for %s", poolHeldCount(sessions), total, poolCountSources("", sessions, poolHeldCount(sessions), total), agent), true, "polecat_pool.max_total"
	}
	switch {
	case len(pool.Seats) == 0:
		return "", "pool: polecat_pool has no seats; using the default agent", false, ""
	case !poolOwnsAgent(pool, requested):
		return "", "", false, ""
	}
	agent = requested
	if agent == "" {
		if agent = poolDefaultAgent(pool, sessions, now); agent == "" {
			// A one-seat pool shows that seat's own refusal, unless its window
			// has shut it or it is pinned-only: this sling may not take that seat.
			if only := poolSeatAgents(pool); len(only) != 1 || poolSeatClosedAt(pool, only[0], now) || poolSeatPinnedOnly(pool, only[0]) {
				return "", "pool: every seat is full, closed or pinned-only -> no seat for a sling that named no agent", true, "polecat_pool.seats"
			}
			// The only seat's own refusal names its count, any dead-hooked
			// seat in it, and the cap to raise.
			for only := range pool.Seats {
				agent = only
			}
		}
	}
	seat := pool.Seats[agent]
	n := poolSeatCount(agent, sessions)
	if seat.Cap <= 0 {
		return agent, fmt.Sprintf("pool: closed (cap 0) -> no seat for %s", agent), true, poolSeatCapKey(agent)
	}
	if n >= seat.Cap {
		return agent, fmt.Sprintf("pool: full (%d/%d%s) -> no seat for %s", n, seat.Cap, poolCountSources(agent, sessions, n, seat.Cap), agent), true, poolSeatCapKey(agent)
	}
	return agent, fmt.Sprintf("pool: seat %d/%d -> %s", n+1, seat.Cap, agent), false, ""
}

// poolRefusalAgent names the agent a refusal is about: the one the caller asked
// for when it asked for one, else the only seat's agent, which a request-less
// sling on a one-seat pool runs, else the default agent. It is only ever
// printed — a refusal stops the sling, so the caller takes no agent from it —
// and it names the request because the total gives no seat to point at instead.
func poolRefusalAgent(pool *config.PolecatPool, requested string) string {
	if requested != "" {
		return requested
	}
	if len(pool.Seats) == 1 {
		for only := range pool.Seats {
			return only
		}
	}
	return "the default agent"
}

// poolCountSources names where a full count came from: the live sessions,
// seats with no session, seats mid-landing and claims inside it, e.g.
// ": 5 sessions, 1 with no session, 2 claims". The operator otherwise sees "8/8"
// with no way to tell which sessions, crashed seats or other slings filled it
// (gt-cx16fq). The breakdown appears when a seat with no session or a claim is
// inside, so a count of live sessions alone keeps the short wording it has
// always had. agent "" counts every agent's seats, for the town's total.
//
// A count of n above a cap of cap names every seat it holds too,
// "held: gastown/a:session, gastown/b:claim", read from the same sessions and
// filtered by the same agent as the count, so the list has one entry per seat
// counted (gt-5y87fp). A count at its cap keeps the wording above: it is full,
// not above, and its sources already name what filled it. A count of seats with
// no session names the classes its seats were read in (gt-01svoq).
func poolCountSources(agent string, sessions []poolSession, n, cap int) string {
	var live, dead, landing, claims int
	classes := map[string]int{}
	for _, s := range sessions {
		if s.parkedStale || (agent != "" && s.agent != agent) {
			continue
		}
		switch {
		case s.claim:
			claims++
		case s.deadHooked:
			dead++
			classes[s.deadClass]++
		case s.landing:
			landing++
		default:
			live++
		}
	}
	held := ""
	if n > cap {
		if list := specdispatch.HeldSeatList(poolHeldSeats(agent, sessions)); list != "" {
			held = "; held: " + list
		}
	}
	if dead == 0 && claims == 0 {
		return held
	}
	count := func(c int, one, many string) string {
		if c == 1 {
			return "1 " + one
		}
		return fmt.Sprintf("%d %s", c, many)
	}
	var parts []string
	if live > 0 {
		parts = append(parts, count(live, "session", "sessions"))
	}
	if dead > 0 {
		parts = append(parts, specdispatch.DeadHookedCount(dead, namedClassSplit(classes)))
	}
	if landing > 0 {
		parts = append(parts, fmt.Sprintf("%d mid-landing", landing))
	}
	if claims > 0 {
		parts = append(parts, count(claims, "claim", "claims"))
	}
	return ": " + strings.Join(parts, ", ") + held
}

// poolHeldSeats names every seat a count holds, one per session a cap counts,
// with the state poolCountSources counts it in: the seats a refusal above its
// cap prints. agent "" names every agent's seats, for the town's total; a
// parked-stale seat is released and named by neither.
func poolHeldSeats(agent string, sessions []poolSession) []specdispatch.HeldSeat {
	held := make([]specdispatch.HeldSeat, 0, len(sessions))
	for _, s := range sessions {
		if s.parkedStale || (agent != "" && s.agent != agent) {
			continue
		}
		held = append(held, specdispatch.HeldSeat{Agent: s.agent, Name: poolHeldSeatName(s), State: poolHeldSeatState(s)})
	}
	return held
}

// poolHeldSeatNoSession is the word a held seat prints when no session holds
// it: the same words the count prints for that seat, so the list under a count
// and the count read alike (gt-lroj0r). deadHooked stays the name of the read;
// only the printed word changed.
const poolHeldSeatNoSession = "with no session"

// poolHeldSeatState is the state a held seat prints, read in the precedence
// poolCountSources counts it in: a claimed seat is a claim even when its bead
// is also hooked, so the seat is one entry in the list as it is one seat in
// the count.
func poolHeldSeatState(s poolSession) string {
	switch {
	case s.claim:
		return specdispatch.SeatStateClaim
	case s.deadHooked:
		return poolHeldSeatNoSession
	case s.landing:
		return specdispatch.SeatStateLanding
	default:
		return specdispatch.SeatStateSession
	}
}

// poolHeldSeatName names a held seat: its "<rig>/<polecat>" when the seat
// names one, else the work it holds the seat for (a claim or a running sling
// has spawned no polecat), else the read's own name for it, so the list has an
// entry for every seat the count took.
func poolHeldSeatName(s poolSession) string {
	if key := s.seatKey(); key != "" {
		return key
	}
	if s.hookedBead != "" {
		return s.hookedBead
	}
	return s.name
}

// parkedStaleCount names the seats a count no longer holds because their
// polecat has been parked with no session past agentpause.ParkedSeatRelease. Empty when
// none is.
func parkedStaleCount(n int) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("%d parked-stale", n)
}

// sessionLister is the slice of tmux the pool reads; a var so tests can
// substitute a fake without a tmux server.
type sessionLister interface {
	ListSessions() ([]string, error)
	GetEnvironment(session, key string) (string, error)
	GetSessionCreatedTime(name string) (time.Time, error)
}

var newPoolSessionLister = func() sessionLister { return tmux.NewTmux() }

// censusLister is a sessionLister whose per-session reads of a sandboxed seat
// go through the sling's census (session.SandboxCensusRead): a seat the census
// has seen once is not asked again by the seat decision or the admission.
// Outside a sling there is no census and every read is the probe it was.
type censusLister struct {
	sessionLister
}

// GetEnvironment answers the seat's GT_ROLE and other keys from the census.
func (l censusLister) GetEnvironment(name, key string) (string, error) {
	return session.SandboxCensusRead(name, "show-environment", []string{key}, func() (string, error) {
		return l.sessionLister.GetEnvironment(name, key)
	})
}

// GetSessionCreatedTime answers the seat's creation time from the census.
func (l censusLister) GetSessionCreatedTime(name string) (time.Time, error) {
	return session.SandboxCensusRead(name, "session-created", nil, func() (time.Time, error) {
		return l.sessionLister.GetSessionCreatedTime(name)
	})
}

// polecatDispositionFunc reads one polecat's own bead state for the pool. A nil
// func is a pool that cannot read any polecat's state.
type polecatDispositionFunc func(rigName, polecatName string) (poolSeatState, error)

// seatFieldsFunc answers a seat's agent fields from its intent record; the town's
// own is townSeatAgentFields.
type seatFieldsFunc func(townRoot, rigName, polecatName string, beadFields *beads.AgentFields) (*beads.AgentFields, error)

// poolSeatReads is the town's beads reads one seat read makes, passed in rather
// than reached for so the read can be driven with no database (docs/testing.md):
// the seat's agent fields, the work bead assigned to it, and the by-id lookup
// the hook reference and the source-issue hint need. poolSeatReadsFor wires the
// real ones; every other input of the seat read is a directory.
type poolSeatReads struct {
	assigned func(bd assignedIssueLookup, rigName, polecatName string) polecatActiveWorkEvidence
	show     func(bd beads.Client, id string) (*beads.Issue, error)

	// open opens a beads client for a directory; nil is beads.New. The
	// spec sling passes its own, so the seat reads it spends are counted on
	// the step trace (gt-h3bka5).
	open func(dir string) beads.Client

	// seatFields answers a seat's agent fields from its intent record, in the
	// seat read and in the batch (pool_seats.go) alike; both pass nil bead
	// fields, since neither reads an agent bead for them (gt-fqlkmr).
	seatFields seatFieldsFunc

	// spawning reports that a seat whose agent state is not done is still
	// inside its spawn grace, so it reads as spawning rather than
	// idle-with-work. Its nil zero value is no grace, which reads the seat
	// exactly as before; poolSeatSpawning builds the production value
	// (gt-0h27vq).
	spawning func(rigName, polecatName, agentState string) bool

	// probe measures a seat's worktree; nil means polecat.ProbeLiveGitStateLocal.
	probe func(worktreePath string) polecat.LiveGitState
	// sandboxSeat answers the git state of a sandbox seat from the gateway; nil
	// leaves every seat to the worktree probe.
	sandboxSeat sandboxSeatProbe
	// openWorkLanded opens the repository the landed probe reads; nil means
	// the worktree's own git. Tests set both to a modeled repository.
	openWorkLanded workLandedOpener
}

// issueReadFunc is a by-id bead lookup read as a polecat.IssueReader, so the
// pool's landed evidence reads the bead through the same seam as its other
// beads reads.
type issueReadFunc func(id string) (*beads.Issue, error)

func (f issueReadFunc) Show(id string) (*beads.Issue, error) { return f(id) }

func poolSeatReadsFor() poolSeatReads {
	return poolSeatReadsForStores(slingStores{})
}

// poolSeatReadsForStores is poolSeatReadsFor opening each store from stores, so
// a sling counts the seat reads it spends on its trace.
func poolSeatReadsForStores(stores slingStores) poolSeatReads {
	return poolSeatReads{
		assigned:   poolAssignedWorkEvidence,
		show:       func(bd beads.Client, id string) (*beads.Issue, error) { return bd.Show(id) },
		open:       func(dir string) beads.Client { return stores.open(dir) },
		seatFields: townSeatAgentFields,
	}
}

// openClient is the store for dir the seat read opens: reads.open, or the bd
// on PATH for a caller that set none.
func (r poolSeatReads) openClient(dir string) beads.Client {
	if r.open != nil {
		return r.open(dir)
	}
	return beads.New(dir)
}

// poolSeatState is one polecat's own seat read for the pool: the canonical
// workstate disposition, plus whether the seat still holds live work.
//
// HookHeld is what tells a crashed seat from a finished one. A polecat whose
// tmux session died with work still in flight is waiting for its supervised
// restart and still owns the seat (gt-tldj4); one whose work names nothing live
// — submitted, terminal or inert — has nothing to wait for. It is decided from
// the seat's work, not from one reference to it (gt-bc9b6).
type poolSeatState struct {
	Disposition polecat.WorkstateDisposition
	// AgentWorking reports that the agent bead names an active lifecycle state
	// (working, running, spawning or patrolling). `gt polecat list` reads that
	// state as a working seat, which counts toward capacity, so the pool does
	// not free it on an idle exemption (gt-v5n2be).
	AgentWorking bool
	// DeadDisposition is the seat's disposition as a sessionless read decides
	// it: the same facts with AgentBeadRead set, so the missing cleanup_status
	// a live git probe has already answered does not block a dead seat the list
	// frees (gt-v5n2be, decision A2).
	DeadDisposition polecat.WorkstateDisposition
	// DeadRead reports that DeadDisposition was measured. Its zero value is not
	// a free seat: a read that never reached the disposition — a polecat
	// directory with no agent bead, or a disposition the read could not
	// compute — counts the seat as occupied, the answer that refuses a sling
	// rather than one that takes an occupied seat (gt-v5n2be, gt-dtx3ht).
	DeadRead bool
	HookHeld bool
	// DeadSubmitted: a sandbox seat with no session has its bead submitted for
	// landing, so DeadDisposition reads idle-submitted (gt-mxsmuv).
	DeadSubmitted bool
	// HookedBead is the id of the live work the seat's hook reference names,
	// "" when the reference is absent, cannot be read, or names no live work.
	// A running sling and the seat hooking its bead are one seat, so the pool
	// roster matches this against the slings still running (gt-75fma5).
	HookedBead string
}

// poolDispositionFor is the polecat-state read a caller in townRoot wants, or
// nil when there is no town to read (a caller that then fails open; see
// polecatSeatOccupied). Every reader of a polecat's own seat state builds it
// here, so the seat picture the dispatchers take (poolSeatSessions) and any
// other count cannot read the same polecat two ways.
func poolDispositionFor(townRoot string) polecatDispositionFunc {
	if townRoot == "" {
		return nil
	}
	return func(rigName, polecatName string) (poolSeatState, error) {
		return poolPolecatSeatState(townRoot, rigName, polecatName)
	}
}

// listPolecatSessionsWith returns every live polecat session with its agent and
// creation time, less the seats the polecat-state read says are no longer
// spending one. Polecats are identified by the GT_ROLE their session carries
// ("<rig>/polecats/<name>"), so witnesses, refineries and dogs on the same
// server are not counted.
//
// The agent is the seat's own record (poolSeatAgentFor), never the session's
// GT_AGENT: a sandboxed seat's environment cannot be read from the host, so
// that read came back empty and the pool counted those seats on the wrong
// class (gt-5h87d7). A record that names no agent leaves the agent empty,
// which the roster counts as unrecorded rather than on a class the record does
// not name. A seat with no record, and a record that cannot be read, count the
// seat under config.UnknownSeatAgent (the reader logs the read error): the seat
// still takes its place in the pool's total, and no class is credited with it.
//
// disposition is the polecat's own bead state (poolDispositionFor); a nil one
// fails open. now stands in for a session whose creation time tmux cannot
// report.
//
// A session surviving past `gt done` (preserved for recovery, or torn down
// a beat later than the polecat's own agent_state write) does not mean the
// polecat is still spending the seat: a done polecat sitting on an open MR
// is idle, waiting on the refinery, not on the flash API (gt-2nft
// — a 4/3 seat-cap refusal with only two live sessions, the third and fourth
// "occupants" both done with their MR still in the queue). polecatSeatOccupied
// reads the polecat's own bead state, the same signal `gt polecat list` and
// scheduler.max_polecats (polecat_capacity.go) already trust over a session's
// mere presence, so a session that outlives its polecat's done+MR-open state
// never counts twice against two different capacity models.
//
// A session dropped because its GT_ROLE cannot be read is named on stderr —
// with its error, or as a listed session tmux no longer holds — so a count
// short of the seat inventory is explained (gt-mhanbc, gt-566kfn).
func listPolecatSessionsWith(t sessionLister, seatAgent poolSeatAgentFunc, disposition polecatDispositionFunc, now time.Time) ([]poolSession, error) {
	return listPolecatSessionsTo(t, seatAgent, disposition, now, os.Stderr)
}

// listPolecatSessionsTo is listPolecatSessionsWith writing one warning to warn
// for every session it leaves out because its GT_ROLE read failed: a session
// tmux no longer holds is named as listed but gone (gt-566kfn), any other read
// failure with its error; a role that reads and is not a polecat's is dropped
// silently.
func listPolecatSessionsTo(t sessionLister, seatAgent poolSeatAgentFunc, disposition polecatDispositionFunc, now time.Time, warn io.Writer) ([]poolSession, error) {
	names, err := t.ListSessions()
	if err != nil {
		return nil, err
	}
	var out []poolSession
	for _, n := range names {
		role, err := t.GetEnvironment(n, "GT_ROLE")
		if err != nil {
			if errors.Is(err, tmux.ErrSessionNotFound) {
				fmt.Fprintf(warn, "warning: session %s is listed but tmux reports no such session; not counted as live\n", n)
			} else {
				fmt.Fprintf(warn, "warning: session %s's GT_ROLE cannot be read, leaving it out of the live read: %v\n", n, err)
			}
			continue
		}
		if !strings.Contains(role, "/polecats/") {
			continue
		}
		created, err := t.GetSessionCreatedTime(n)
		if err != nil {
			// Unknown age counts as "just spawned": it forces the spec
			// dispatcher's stagger rather than silently disabling it (a zero
			// time would look two thousand years old).
			created = now
		}
		rigName, polecatName, ok := parsePolecatRole(role)
		// A role that names no seat names no record to read either.
		agent := ""
		var hookedBead string
		var agentWorking bool
		if ok {
			state, occupied := poolSeatReadState(disposition, rigName, polecatName)
			if !occupied {
				continue
			}
			// The same read that decides the seat holds the bead its hook
			// names, so the roster can count a running sling and this seat
			// once without a second read (gt-75fma5).
			hookedBead = state.HookedBead
			agentWorking = state.AgentWorking
			agent, err = poolSeatAgent(seatAgent, rigName, polecatName)
			if err != nil {
				agent = config.UnknownSeatAgent
			}
		}
		out = append(out, poolSession{name: n, agent: agent, created: created, sandbox: n, rig: rigName, polecat: polecatName, hookedBead: hookedBead, agentWorking: agentWorking})
	}
	return out, nil
}

// sandboxSeatDeadFunc reports whether a seat's own liveness record says the
// seat is dead: the patrol's last sample of it found it dead.
type sandboxSeatDeadFunc func(sessionName, rigName, polecatName string) bool

// sandboxSeatDeathsFor is the town's real dead-seat read: the verdict the
// patrol recorded for the seat, in its intent record (intent.Record.Progress).
//
// The recorded verdict is the one answer both processes can have. The phase
// grace (SandboxDeadGrace) is measured on a clock in the patrol's memory, and
// the roster runs in its own process — one `gt spec dispatch` tick each — so a
// clock of its own would start over every tick and never reach the grace, while
// a phase read on its own would call the sandbox dead at once, with no grace at
// all. Reading what the patrol decided keeps the two on one answer, grace
// included (gt-tj446).
//
// A host seat has no sandbox record, and a record that cannot be read is not
// evidence of a death: both keep the seat, as an unanswerable gateway does
// (fail closed). The seat is not freed either way: the caller's dead-hooked
// read counts it as held while the bead is hooked.
func sandboxSeatDeathsFor(townRoot string) sandboxSeatDeadFunc {
	if townRoot == "" {
		return nil
	}
	// The patrol's own count, so a seat it is still waiting on is kept
	// (gt-4rxdi).
	threshold := sandboxDeadSamples(townRoot)
	return func(sessionName, rigName, polecatName string) bool {
		if _, ok, err := session.ReadSandboxRecord(townRoot, sessionName); err != nil || !ok {
			return false
		}
		// Read's unreadable answer is a record carrying no progress, which is
		// not a death, so the seat is kept.
		rec, _ := intent.Read(townRoot, polecatIntentSeat(rigName, polecatName))
		return rec.Progress != nil && deadseats.Confirmed(rec.Progress.DeadSamples, threshold)
	}
}

// withoutDeadSandboxSeats drops the live sessions the patrol has recorded as
// dead. The seat is not freed: the caller's dead-hooked read counts it as held
// while no working session answers for it — and a seat whose agent bead names
// an active state is kept, because the list still reads that seat as working
// (gt-v5n2be).
func withoutDeadSandboxSeats(live []poolSession, dead sandboxSeatDeadFunc) []poolSession {
	kept, _ := partitionDeadSandboxSeats(live, dead)
	return kept
}

// partitionDeadSandboxSeats splits live into the sessions the patrol has not
// recorded dead and the "rig/polecat" names of the seats it dropped. A caller
// that carries the roster's own entries into its result needs the names too: an
// entry the roster read live whose session has since died is the dead-hooked
// seat the roster's dead read would list on a fresh read (gt-0axfg).
func partitionDeadSandboxSeats(live []poolSession, dead sandboxSeatDeadFunc) ([]poolSession, map[string]bool) {
	if dead == nil {
		return live, nil
	}
	kept := live[:0:0]
	var deadSeats map[string]bool
	for _, s := range live {
		if s.agentWorking {
			kept = append(kept, s)
			continue
		}
		if s.rig != "" && s.polecat != "" && dead(s.name, s.rig, s.polecat) {
			if deadSeats == nil {
				deadSeats = make(map[string]bool)
			}
			deadSeats[s.rig+"/"+s.polecat] = true
			continue
		}
		kept = append(kept, s)
	}
	return kept, deadSeats
}

// parsePolecatRole splits a session's GT_ROLE ("<rig>/polecats/<name>") into
// the rig and polecat name poolPolecatDisposition needs to look up the bead.
// A role that does not match the shape (already filtered by the caller, but
// checked again defensively) reports ok=false rather than guessing.
func parsePolecatRole(role string) (rig, name string, ok bool) {
	const marker = "/polecats/"
	i := strings.Index(role, marker)
	if i < 0 {
		return "", "", false
	}
	rig = role[:i]
	name = role[i+len(marker):]
	if rig == "" || name == "" {
		return "", "", false
	}
	return rig, name, true
}

// polecatSeatOccupied reports whether the named polecat's own bead state
// still counts as occupying a seat. It fails open (true, "still occupied")
// on a lookup error or a caller with no way to read the state (a townRoot-less
// listPolecatSessions): a pool that cannot read a polecat's state is not a pool
// that knows the seat is free, and undercounting risks the overrun the pool
// exists to prevent (gt-md4z) rather than the seat refusal this fix targets.
// It is the occupied answer of poolSeatReadState, which the roster reads the
// hooked bead from too.
func polecatSeatOccupied(disposition polecatDispositionFunc, rigName, polecatName string) bool {
	_, occupied := poolSeatReadState(disposition, rigName, polecatName)
	return occupied
}

// poolSeatReadState is one seat's own state read, with the fail-open answer a
// nil read gives: a caller with no town to read counts the seat and names no
// hook. It is the read listPolecatSessionsWith makes per live session, so the
// seat's hooked bead costs no second read.
func poolSeatReadState(disposition polecatDispositionFunc, rigName, polecatName string) (poolSeatState, bool) {
	if disposition == nil {
		return poolSeatState{}, true
	}
	state, err := disposition(rigName, polecatName)
	return state, poolSeatStateOccupied(state, err)
}

// poolSeatStateOccupied is polecatSeatOccupied over a state already read: the
// one seat-free predicate, which the roster's release recorder
// (releasedSeatRecorder) shares with the read that drops the seat.
func poolSeatStateOccupied(state poolSeatState, err error) bool {
	if err != nil {
		return true
	}
	// A seat whose agent bead names an active state is working, and a working
	// seat counts toward capacity whatever else its record says: the list reads
	// the same state as WORKING, so freeing it here would spend a seat the
	// list counts (gt-v5n2be).
	if state.AgentWorking {
		return true
	}
	d := state.Disposition
	// A seat that still holds live work keeps the pool's count: the list reads
	// a live one as WORKING, and freeing a held seat is the sling this pool
	// exists to refuse — the direction gt-v5n2be requires, one refused sling
	// rather than an occupied seat handed out. The seats the exemptions were
	// written for — work handed off, nothing in flight — read HookHeld false
	// and are still freed.
	if d.ReuseStatus == "idle-pr-open" {
		// A done seat waiting on the refinery is not spending the seat (gt-2nft).
		return state.HookHeld
	}
	// A seat whose only capacity-counting blocker is commits preserved on its
	// branch, and whose bead is already terminal, is not spending the seat
	// either (gt-b9ud0): nothing is in flight, and a nuke keeps those commits
	// recoverable from origin. It stays NEEDS_RECOVERY in `gt polecat list`, so
	// it is still visible and recoverable — it just stops filling the roster.
	if d.CommitsPreservedOnBranch {
		return state.HookHeld
	}
	return true
}

// poolPolecatSeatState classifies one polecat through the same
// WorkstateDisposition every other capacity model reads (polecat_capacity.go,
// `gt polecat list`): its agent bead, the live git facts of its worktree, the
// terminality of the bead it is assigned, and what its work names. So "done
// with an open MR", "finished with its leftover commits on its branch", and
// "crashed with the bead still hooked" each mean the same thing here as they do
// everywhere else.
//
// The seat's work is read from both places the rest of the town reads it: the
// bead assigned to the polecat (the direct-tracking model the daemon's crash
// detection, patrol_scan's AssignedWork and `gt polecat list` all decide from,
// hq-l6mm5/gt-4k3fj.1) and the hook reference its agent bead carries. The
// assignment is what holds a crashed seat whose reference was emptied on the
// way out (gt-bc9b6), and the disposition the seat is counted with has to say
// the same, which is why it adds the capacity-counting blocker the list path's
// active-work read adds (gt-tldj4).
func poolPolecatSeatState(townRoot, rigName, polecatName string) (poolSeatState, error) {
	return poolPolecatSeatStateWith(townRoot, rigName, polecatName, poolSeatReadsForTown(townRoot))
}

// poolSeatReadsForTown is the town's real seat reads, with the sandbox probe a
// sandbox seat's git state comes from (gt-a0x2w) and the spawn grace the list
// path applies to a dispatched-but-not-live seat (gt-0h27vq).
func poolSeatReadsForTown(townRoot string) poolSeatReads {
	reads := poolSeatReadsFor()
	reads.sandboxSeat = sandboxSeatProbeFor(townRoot, nil)
	reads.spawning = poolSeatSpawning(townRoot)
	return reads
}

// poolSeatSpawning is the list path's spawn-grace rule as the pool's seat read
// applies it: a seat slung inside the grace is starting, not stuck. It dates
// the grace with polecatListSpawnClock, the clock gt polecat list uses, so the
// pool and the list cannot read one seat two ways. MarkSlung writes the
// record's sling time and its last write to the same instant, and the clock
// reads the sling time first, so a slung seat is dated from the sling; the
// clock's fallback to the last write, and the list path's use of that same
// fallback, only apply to a record whose sling time is unset. A townRoot that
// names no town answers nil, the seam's no-grace zero value (gt-0h27vq).
func poolSeatSpawning(townRoot string) func(rigName, polecatName, agentState string) bool {
	if townRoot == "" {
		return nil
	}
	return func(rigName, polecatName, agentState string) bool {
		return polecatSpawnFacts{
			UpdatedAt: polecatListSpawnClock(townRoot, rigName, polecatName),
			Grace:     polecatSpawnGraceWindow(townRoot),
			Now:       time.Now(),
		}.spawning(agentState)
	}
}

// sandboxSeatState is the sandbox probe's answer, or no answer when none is set.
func (r poolSeatReads) sandboxSeatState(agent, sessionName string) (polecat.LiveGitState, bool) {
	if r.sandboxSeat == nil {
		return polecat.LiveGitState{}, false
	}
	return r.sandboxSeat(strings.TrimSpace(agent), sessionName)
}

// poolSeatBeadRead is the bead half of one polecat's seat read: the fields of
// its agent bead, the facts those fields fold into, both readings of the work
// it holds, and the answer to the hook-held question. It is everything
// poolPolecatSeatStateWith needs before it probes a worktree, and all
// poolPolecatHookHeldWith needs at all.
type poolSeatBeadRead struct {
	fields   *beads.AgentFields
	facts    polecat.WorkstateFacts
	hint     string
	hookBead string
	hd       polecat.HookBeadDisposition
	held     bool
	// hookedBead is hookBead when the reference resolved to live work, "" when
	// it is absent, unreadable, or names work that is not live (gt-75fma5).
	hookedBead string
	// record is the seat's intent facts as the batch already read them, and
	// recordRead reports it read them, so the silent-seat rule below judges a
	// record the batch holds rather than reading it a second time (gt-7ce4d8).
	record     seatfacts.Facts
	recordRead bool
	// workSubmitted: the assigned work is gt:ready-to-land and the hook is not live (gt-7215ia).
	workSubmitted bool
}

// poolReadSeatBeads reads and folds the beads one seat read decides from — the
// seat's agent fields, the work bead assigned to the seat, and its hook
// reference — the way the list path reads them (listActivePolecatWorkByName,
// assessPolecatAssignedIssueWork, agentSourceIssueHint). The fields come only
// from reads.seatFields, which the seat read hands nil bead fields since it
// reads no agent bead (gt-fqlkmr); a silent record is a seat with no facts. It
// reads no worktree, so a seat's hook-held answer costs no git probe. It returns
// the rig's beads client the caller's remaining reads use.
//
// The full seat read and the cheap hook-held read both fold the work here, so
// the two answers cannot disagree about whether a seat holds live work.
func poolReadSeatBeads(townRoot, rigName, polecatName string, reads poolSeatReads) (poolSeatBeadRead, beads.Client, error) {
	bd := reads.openClient(filepath.Join(townRoot, rigName))
	var fields *beads.AgentFields
	if reads.seatFields != nil {
		var err error
		// An unreadable record is an error, never a free or finished seat.
		if fields, err = reads.seatFields(townRoot, rigName, polecatName, nil); err != nil {
			return poolSeatBeadRead{}, bd, err
		}
	}
	if fields == nil {
		// A silent record is a seat with no facts: no work is named, so no hook
		// holds the seat.
		return poolSeatBeadRead{}, bd, nil
	}

	state := polecat.StateIdle
	if beads.AgentState(strings.TrimSpace(fields.AgentState)) == beads.AgentStateDone {
		state = polecat.StateDone
	} else if reads.spawning != nil && reads.spawning(rigName, polecatName, strings.TrimSpace(fields.AgentState)) {
		// A slung seat whose session is not up yet: the list path reads it as
		// spawning inside the grace, so the pool does too rather than calling
		// it idle-with-work and asking the overseer to act (gt-0h27vq).
		state = polecat.StateSpawning
	}
	facts := polecat.WorkstateFacts{
		State:         state,
		CleanupStatus: polecat.CleanupStatus(fields.CleanupStatus),
		MRFailed:      fields.MRFailed,
		Branch:        fields.Branch,
		HookBeadSafe:  true,
	}
	if activeMR := strings.TrimSpace(fields.ActiveMR); activeMR != "" {
		facts.ActiveMR = activeMR
		facts.ActiveMRBlocker = "active_mr=" + activeMR
	}
	// The work the seat was dispatched for, read before the hook reference: the
	// bead the seat holds, read the way the list path reads it
	// (listActivePolecatWorkByName, assessPolecatAssignedIssueWork), so a seat
	// the pool counts is a seat `gt polecat list` counts.
	assigned := reads.assigned(bd, rigName, polecatName)

	// The hook, read the way the list path reads it: a submitted or terminal
	// reference names no work in flight, while an actively assigned (or
	// unreadable) one is a blocker that counts toward capacity. The hint's own
	// lookup doubles as the hook's when they name the same bead, so the common
	// case pays no second read.
	hint := agentSourceIssueHint("", fields)
	hookBead := strings.TrimSpace(fields.HookBead)
	var hookIssue *beads.Issue
	var hookErr error
	if hookBead != "" {
		if hint == hookBead {
			hookIssue, hookErr = reads.show(bd, hint)
		} else {
			hookIssue, hookErr = reads.show(reads.openClient(townRoot), hookBead)
		}
	}
	hd := polecat.ClassifyHookBead(hookBead, hookIssue, hookErr)
	held := poolSeatWorkFacts(&facts, hd, assigned)
	// The bead a running sling and this seat can both be counted for is the
	// one the hook names as live work. A reference that cannot be read, or
	// that names submitted or terminal work, carries none: the sling then
	// counts as it did before (gt-75fma5).
	hookedBead := ""
	if hookErr == nil && hookIssue != nil && !polecat.IsSubmittedWork(hookIssue) && polecat.IsHookActiveStatus(hookIssue.Status) {
		hookedBead = hookBead
	}
	// A failed assigned-work read is not submitted: its evidence has Submitted
	// false, so the seat is not submitted (gt-7215ia).
	workSubmitted := assigned.Submitted && hd.Blocker == ""
	return poolSeatBeadRead{
		fields:        fields,
		facts:         facts,
		hint:          hint,
		hookBead:      hookBead,
		hd:            hd,
		held:          held,
		hookedBead:    hookedBead,
		workSubmitted: workSubmitted,
	}, bd, nil
}

// poolPolecatHookHeldWith is the beads-half seat read with the town's reads
// passed in, so a test drives it with no database.
func poolPolecatHookHeldWith(townRoot, rigName, polecatName string, reads poolSeatReads) (bool, error) {
	seat, _, err := poolReadSeatBeads(townRoot, rigName, polecatName, reads)
	if err != nil {
		return false, err
	}
	return seat.held, nil
}

// poolPolecatSeatStateWith is poolPolecatSeatState with the town's beads reads
// passed in: a test drives the whole seat read — the disposition the roster
// counts and the work that holds a crashed seat — with no database.
//
// The beads are read by poolReadSeatBeads, the same read the cheap hook-held
// answer comes from; only the worktree probe and the facts that follow from it
// are this read's own.
func poolPolecatSeatStateWith(townRoot, rigName, polecatName string, reads poolSeatReads) (poolSeatState, error) {
	seat, bd, err := poolReadSeatBeads(townRoot, rigName, polecatName, reads)
	if err != nil {
		return poolSeatState{}, err
	}
	return poolPolecatSeatStateFromBeadRead(townRoot, rigName, polecatName, reads, bd, seat)
}

// poolPolecatSeatStateFromBeadRead finishes a seat read whose beads were
// already read, so a batch that kept the read for a second ask about the same
// seat does not read them again. bd is the rig's beads client the caller read
// the seat with.
func poolPolecatSeatStateFromBeadRead(townRoot, rigName, polecatName string, reads poolSeatReads, bd beads.Client, seat poolSeatBeadRead) (poolSeatState, error) {
	if seat.fields == nil {
		// No fields: the record is silent, and the safest read is "still
		// occupied" (see polecatSeatOccupied's fail-open note), so a seat with
		// no live session is not a held one either.
		//
		// The record the overrun stop releases is the one measured exception
		// (gt-7ce4d8): Retire and the claim clear leave desired=stop, not held,
		// with work_bead, turn_state and slung_bead all empty, so the session
		// ended with nothing waiting to land and the seat does not count
		// toward capacity. The facts are the batch's own read of the record
		// (seat.record) or, for a read outside the batch, one read here; every
		// other silent record keeps the fail-open count.
		rec, recRead := seat.record, seat.recordRead
		if !recRead && townRoot != "" {
			// A seat read that did not come through the batch (the sling's own,
			// poolPolecatSeatStateWith) holds no record yet: read the seat's own
			// once here. An unreadable record fails loud and holds the seat.
			f, err := seatfacts.Read(townRoot, polecatIntentSeat(rigName, polecatName))
			if err != nil {
				return poolSeatState{}, err
			}
			rec, recRead = f, true
		}
		if recRead && rec.Desired == intent.DesiredStop && !rec.Held &&
			rec.WorkBead == "" && rec.TurnState == "" && rec.SlungBead == "" {
			return poolSeatState{
				DeadDisposition: polecat.WorkstateDisposition{Verdict: polecat.WorkstateVerdictSafeToNuke, Reason: "stopped"},
				DeadRead:        true,
			}, nil
		}
		return poolSeatState{Disposition: polecat.WorkstateDisposition{ReuseStatus: ""}}, nil
	}
	facts := seat.facts
	rigPath := filepath.Join(townRoot, rigName)

	// The same live probe the list path runs: a reuse and capacity decision
	// comes from measured facts, not recalled ones. Without it the only trace
	// of a finished seat's leftover commits is its recorded cleanup_status,
	// which cannot tell the classifier the commits are preserved on the branch
	// — so the pool would keep filling a seat the list has already stopped
	// counting (gt-b9ud0, the gt-2nft shape of two pictures of one pool). A
	// worktree that cannot be resolved is left unprobed, and the recorded hint
	// stands.
	//
	// A sandbox seat's host worktree is a stale leftover whose commits read as
	// unpushed, so its state comes from the gateway instead (gt-a0x2w).
	var worktree string
	sandboxLive, sandboxed := reads.sandboxSeatState(seat.fields.Agent, polecatSessionNameIn(rigName, polecatName))
	if sandboxed {
		// No host worktree for a sandbox seat: the landed evidence below must not
		// read the stale one either.
		sandboxLive.ApplyFacts(&facts)
	} else {
		worktree = resolvePolecatWorktree(filepath.Join(rigPath, "polecats"), polecatName, rigName)
		if worktree != "" {
			probe := reads.probe
			if probe == nil {
				probe = polecat.ProbeLiveGitStateLocal
			}
			probe(worktree).ApplyFacts(&facts)
		}
	}
	// Leftover commits the landing already took are not at risk: the same
	// landed evidence the list path applies, so a seat reusable there is not
	// git-unpushed here (gt-wfxa2).
	applyLiveWorkLandedToWorkstateFacts(&facts, reads.openWorkLanded, worktree, rigPath,
		issueReadFunc(func(id string) (*beads.Issue, error) { return reads.show(bd, id) }), seat.hookBead, facts.Branch)
	// The assignment terminality the classifier accounts that seat with, read
	// the way the list path reads it (assignedBeadTerminalForInventory: the
	// live assigned issue, else the recorded hint — the hook itself when the
	// hint names it, else the hint's own issue). A lookup that fails answers
	// false and the seat keeps counting: the exemption has to be proven, not
	// assumed.
	switch {
	case seat.hint == "":
	case seat.hint == seat.hookBead:
		facts.AssignedBeadTerminal = seat.hd.Terminal
	default:
		if issue, err := reads.show(bd, seat.hint); err == nil && issue != nil {
			facts.AssignedBeadTerminal = beads.IssueStatus(issue.Status).IsTerminal()
		}
	}
	d := polecat.DecideWorkstate(polecat.NewWorkstateInput(facts))
	// The sessionless read decides the same facts as a dead seat's, where the
	// list has read the agent bead: AgentBeadRead lets a missing cleanup_status
	// the live probe answered clear, so a dead seat with no unsaved work is
	// freed here exactly as the list frees it (gt-v5n2be, decision A2). The
	// live read above keeps the fail-closed answer, so no seat the pool counts
	// today is freed by this one.
	dead := facts
	dead.AgentBeadRead = true
	// A sandbox seat's turn is recorded only at the landing, so it still reads as
	// working. Its submitted bead is the landing worker's, not a blocker (gt-mxsmuv).
	deadSubmitted := sandboxed && seat.workSubmitted && !facts.MRFailed
	if deadSubmitted {
		dead.HookBeadSubmitted = true
		dead.ActiveWorkBlocker = ""
	}
	return poolSeatState{
		Disposition:     d,
		AgentWorking:    beads.AgentState(strings.TrimSpace(seat.fields.AgentState)).IsActive(),
		DeadDisposition: polecat.DecideWorkstate(polecat.NewWorkstateInput(dead)),
		DeadRead:        true,
		DeadSubmitted:   deadSubmitted,
		HookHeld:        seat.held,
		HookedBead:      seat.hookedBead,
	}, nil
}

// poolAssignedWorkEvidence reads the work bead assigned to one polecat and
// assesses it the way the list path assesses it, so the pool's reading of a
// seat cannot drift from `gt polecat list`'s (gt-tldj4).
//
// The assignment is the authority for what a seat holds (gt-4k3fj.1: agent
// beads are display mirrors and do not hold the work), and it is the read that
// survives a hand-off: gt done empties the agent bead's hook_bead slot on every
// exit — the DEFERRED exit that leaves the bead hooked included — so the slot
// alone reads a crashed seat as holding nothing (gt-bc9b6). The daemon's crash
// detection (assignedActiveWorkBead), patrol_scan (AssignedWork) and the list
// path all decide this question from this same bead.
//
// A read that fails is the list path's fail-closed evidence
// (polecatActiveWorkLookupError): the seat blocks cleanup without counting
// toward capacity, so a database hiccup frees nothing.
func poolAssignedWorkEvidence(bd assignedIssueLookup, rigName, polecatName string) polecatActiveWorkEvidence {
	issue, err := bd.GetAssignedIssue(rigName + "/polecats/" + polecatName)
	if err != nil {
		return polecatActiveWorkLookupError(err)
	}
	return assessPolecatAssignedIssueWork(issue)
}

// poolSeatWorkFacts folds the two readings of a seat's work into the facts the
// shared classifier decides from, and reports whether the seat still holds live
// work.
//
// The assignment comes first, exactly as it does in the list path
// (buildPolecatInventoryItemFromEvidence): it is the bead the seat holds, and
// the hook reference is consulted only when the assignment names nothing. A
// submitted assignment is deliberately not held work here — that seat mid-landing
// is counted by poolLandingSessions from the seat's own record, and both reads
// counting it would fill two seats with one polecat (gt-xmcyk).
//
// A done seat whose assignment is submitted is the landing worker's, so the
// assignment is handed to the shared classifier as submitted work rather than
// as an active-work blocker: without that, the blocker outranks the submitted
// arm and a seat that finished gt done reads NEEDS_RECOVERY (gt-580aor). A
// failed push or merge request, or a hook reference that still names work,
// keeps today's reading.
func poolSeatWorkFacts(facts *polecat.WorkstateFacts, hd polecat.HookBeadDisposition, assigned polecatActiveWorkEvidence) (held bool) {
	if assigned.BlocksCleanup {
		if assigned.Submitted && facts.State == polecat.StateDone && !facts.PushFailed && !facts.MRFailed && hd.Blocker == "" {
			facts.HookBeadSubmitted = true
			return false
		}
		facts.ActiveWorkBlocker = assigned.Blocker
		facts.ActiveWorkCountsTowardCapacity = assigned.CountsTowardCapacity
		return !assigned.Submitted
	}
	switch {
	case hd.Submitted:
		facts.HookBeadSubmitted = true
	case hd.Blocker != "":
		facts.ActiveWorkBlocker = hd.Blocker
		facts.ActiveWorkCountsTowardCapacity = true
		return true
	}
	return false
}

// Seat claims (gt-eoi9).
//
// The pool counts live polecat sessions, and a session appears only once its
// spawn has finished — seconds after the decision that started it. Three slings
// launched in parallel therefore each counted the same single session, each
// read a free seat, and all three spawned: the cap the pool exists to hold was
// broken by exactly the concurrency it was meant to bound (gt-eoi9 — opal,
// shale and agate all went past the cap).
//
// A claim closes that window. Before deciding, a sling writes a seat claim on
// disk while holding a lock, so the next sling — which may be reading a tmux
// server that has never heard of the first — counts the claim as a taken seat.
// The lock is what makes count-then-claim atomic; without it two slings read an
// empty claim set and both take the last seat. The claim is rebuilt as a
// poolSession (same agent, created at claim time) and merged into the session
// list, so it moves the seat count through the one policy in choosePoolAgent
// rather than through a second copy of the rules.
//
// A claim lives exactly as long as its seat is invisible to tmux. StartSession
// drops it once the real session is up, and the next decision from the same
// process drops it too, so a batch sling's second bead never reads its own
// first bead as an extra polecat. A claim left behind by a sling that died is
// removed by the next decision's cleanup: a dead PID is not about to start a
// session, so its seat is free.
const (
	// poolSeatClaimTTL bounds how long a claim held by a still-live process can
	// shadow a seat. It is the admission reservation's 30m, not the spawn gap:
	// the tmux session is started by the sling's own process minutes after the
	// decision (11m15s measured for gt-ipk7), so the claim has to outlive the
	// whole spawn. A claim whose process is gone is dropped immediately, without
	// waiting for the TTL.
	poolSeatClaimTTL = 30 * time.Minute

	// poolDecisionLockTimeout bounds the wait for the decision lock. Its
	// critical section is the cheap half of the count — a tmux listing, the
	// town's polecat directories, the seats' intent and dead-seat records, and
	// the claim directory — and one small file write. The count's bd-backed
	// half (the seats' agent beads, their assigned work and the landing seats'
	// work beads) is read before the lock and carried into it
	// (poolRouter.seatSnapshot, gt-crkhv), so the lock spans no bd read. A
	// picture that cannot be read degrades the count to the live sessions alone
	// rather than reading it again under the lock (poolRouter.route).
	poolDecisionLockTimeout = 5 * time.Second
)

// poolSeatClaim is one sling's claim on a seat, on disk so a concurrent
// sling in another process can see it. The PID is what lets the next decision
// tell a claim that is about to become a session from one whose sling is gone.
type poolSeatClaim struct {
	ID        string    `json:"id"`
	PID       int       `json:"pid"`
	Agent     string    `json:"agent"`
	Bead      string    `json:"bead,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

func poolSeatClaimDir(townRoot string) string {
	return filepath.Join(townRoot, ".runtime", "polecat-pool-claims")
}

// poolSeatFS is the filesystem the seat claims live on. The claims are the
// pool's own state, so the read that decides a seat is a read a test has to be
// able to stage a failure for: "the claim directory could not be read" is the
// one input that makes the seat count unknown rather than small (gt-t8q5), and
// it cannot be produced on a real filesystem without a town on disk.
type poolSeatFS interface {
	ReadDir(name string) ([]os.DirEntry, error)
	ReadFile(name string) ([]byte, error)
	Remove(name string) error
	WriteFile(name string, data []byte, perm os.FileMode) error
	MkdirAll(path string, perm os.FileMode) error
	Rename(oldpath, newpath string) error
}

// osPoolSeatFS is the real filesystem, as the rest of the package uses it.
type osPoolSeatFS struct{}

func (osPoolSeatFS) ReadDir(name string) ([]os.DirEntry, error) { return os.ReadDir(name) }
func (osPoolSeatFS) ReadFile(name string) ([]byte, error)       { return os.ReadFile(name) }
func (osPoolSeatFS) Remove(name string) error                   { return os.Remove(name) }
func (osPoolSeatFS) MkdirAll(path string, perm os.FileMode) error {
	return os.MkdirAll(path, perm)
}
func (osPoolSeatFS) WriteFile(name string, data []byte, perm os.FileMode) error {
	return os.WriteFile(name, data, perm)
}
func (osPoolSeatFS) Rename(oldpath, newpath string) error { return os.Rename(oldpath, newpath) }

// poolSeatClaimStore holds the claim ONE SPAWN made. A spawn takes at most one
// seat — it claims at the pool decision and drops the claim when the session
// starts or the spawn fails — so the store is created by the spawn that may
// take the seat and travels with that spawn's record, which is what reaches
// StartSession and the rollback.
//
// It is per spawn and not per process on purpose. The daemon runs dispatches
// concurrently in one process, and a single store they shared would let one
// dispatch's release drop a seat another dispatch is still standing on: the
// second claim overwrites the first's, and whichever dispatch returns first
// removes the survivor's file (gt-t8q5).
type poolSeatClaimStore struct {
	mu  sync.Mutex
	fs  poolSeatFS
	dir string
	id  string
	// bead is the bead this spawn is for. The spawn writes it before its pool
	// decision, and the claim that decision writes names it, so the roster
	// counts a running sling and the seat its claim holds once (gt-75fma5).
	bead string
}

// newPoolSeatClaimStore is the store for one spawn: empty until that spawn's
// pool decision claims a seat in it.
func newPoolSeatClaimStore() *poolSeatClaimStore { return &poolSeatClaimStore{} }

// ownID returns the claim this spawn holds, or "" when it holds none.
func (c *poolSeatClaimStore) ownID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.id
}

func (c *poolSeatClaimStore) hold(fsys poolSeatFS, dir, id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fs, c.dir, c.id = fsys, dir, id
}

// release drops this spawn's claim. Idempotent, and a no-op when the spawn
// never claimed a seat (an uncapped pool, an --agent the pool does not own, a
// dry run) or already released one.
func (c *poolSeatClaimStore) release() {
	if c == nil {
		return
	}
	c.mu.Lock()
	fsys, dir, id := c.fs, c.dir, c.id
	c.fs, c.dir, c.id = nil, "", ""
	c.mu.Unlock()
	if dir == "" || id == "" || fsys == nil {
		return
	}
	_ = fsys.Remove(filepath.Join(dir, id+".json"))
}

// poolSeatLedger is the seat claim set of one town, with the collaborators it
// reads and writes through: the filesystem, the claim one spawn holds, the
// decision lock, the process-liveness probe, this process's PID, and the
// clock. poolSeatLedgerFor wires the real ones.
type poolSeatLedger struct {
	townRoot string
	fs       poolSeatFS
	store    *poolSeatClaimStore
	// lock takes the decision lock and returns its release.
	lock  func() (func(), error)
	alive func(pid int) bool
	pid   int
	now   func() time.Time
}

// poolSeatLedgerFor is the ledger one spawn uses: the town's claim directory on
// disk, that spawn's claim store and this process's PID, and the flock that
// makes count-then-claim atomic.
func poolSeatLedgerFor(townRoot string, store *poolSeatClaimStore) *poolSeatLedger {
	return &poolSeatLedger{
		townRoot: townRoot,
		fs:       osPoolSeatFS{},
		store:    store,
		lock: func() (func(), error) {
			l, err := lockPoolDecision(townRoot)
			if err != nil {
				return nil, err
			}
			return func() { _ = l.Unlock() }, nil
		},
		alive: isProcessRunning,
		pid:   os.Getpid(),
		now:   time.Now,
	}
}

func (l *poolSeatLedger) dir() string { return poolSeatClaimDir(l.townRoot) }

// poolSeatDecision is the locked window in which a sling counts the seats other
// slings have claimed and takes one of its own.
type poolSeatDecision struct {
	ledger *poolSeatLedger
	unlock func()
	// note is set when a claim could not be taken; the caller appends it to
	// the reason so a racy decision never passes for a reserved one.
	note string
}

// begin merges the claims other slings hold into the pool's occupied seats and
// opens the window to claim one. A claim and the seat its sling's spawn already
// hooks name one (agent, bead), so the merge leaves that claim out — through
// withSeatClaims, as the roster does (gt-uwq612), else another sling is refused
// a seat the town still has free. The caller must call done(), error or not.
//
// occupied reads the seats the pool already holds (poolOccupiedSessions, the
// live sessions and the seats mid-landing), and it is called under the decision
// lock rather than before it: a session that starts and drops its claim in the
// window between an unlocked read and the lock appears in neither, so the count
// names a seat free that the other sling already took and the pool runs one
// over its cap (gt-8o35b). Locking both reads together is what makes the count
// and the claims one atom.
//
// What the read costs while the lock is held is the caller's choice, and it is
// bounded by poolDecisionLockTimeout: a live sling passes snapshotOccupied over
// a seat picture read before the lock (poolRouter.seatSnapshot), so the bd reads
// of the whole count happen outside it (gt-crkhv) — and a picture that could not
// be read leaves a count with no bd read in it at all (poolRouter.route).
//
// A dry run reads the same seats and claims — so it prints the route a real
// sling would take — but neither cleans up nor claims: a preview must not
// change the pool's state.
//
// An error means the seats could not be counted: either the occupancy read
// failed (a *poolOccupancyError naming which read) or the claims could not be
// read. Either way the count is unknown rather than small, and the caller must
// not decide as if the set were empty (gt-t8q5).
func (l *poolSeatLedger) begin(live bool, occupied func() ([]poolSession, error)) ([]poolSession, *poolSeatDecision, error) {
	d := &poolSeatDecision{ledger: l}
	ownID := l.store.ownID()
	if !live {
		sessions, err := occupied()
		if err != nil {
			return nil, d, err
		}
		claims, err := l.claimSessions(ownID)
		return withSeatClaims(sessions, claims), d, err
	}
	unlock, err := l.lock()
	if err != nil {
		// The route is still decided, from live sessions alone — the behavior
		// before claims existed — and the reason says the seat could not be
		// reserved rather than passing a racy decision off as a reserved one.
		// The fallback is deliberate (a 5s lock timeout must not fail a
		// dispatch), but a route decided without the lock is a cap that can
		// overfill, so it is said out loud: a warning is the only trace a
		// contended decision leaves once the reason it fed has scrolled away
		// (gt-u0zq0). TestResolvePoolAgentUnreservedWhenTheDecisionLockFails
		// pins the decision this warns about.
		d.note = "seat not reserved: " + err.Error()
		style.PrintWarning("polecat pool seat not reserved (%v); routing on live sessions alone, which can overfill the cap", err)
		sessions, serr := occupied()
		if serr != nil {
			return nil, d, serr
		}
		return sessions, d, nil
	}
	d.unlock = unlock
	l.cleanupStale()
	sessions, err := occupied()
	if err != nil {
		// The lock is held, so done() releases it; the count is unknown.
		return nil, d, err
	}
	claims, claimErr := l.claimSessions(ownID)
	return withSeatClaims(sessions, claims), d, claimErr
}

// claimFor takes a seat for the route the caller chose when that seat is
// capped. A cap nothing claims is the gt-eoi9 race again.
//
// A seat is what a claim can hold, so a route the town's total admitted on an
// agent with no seat is not claimed: a claim is counted on a seat's agent, and
// one for an agent with none would count one polecat where another agent runs
// another (gt-bcpj5). Two such slings racing the total can both read the last
// polecat and admit, the same window the seat cap closes with a claim, and
// neither more nor less.
func (d *poolSeatDecision) claimFor(agent string, pool *config.PolecatPool, beadID string) {
	if d.unlock == nil || pool == nil {
		return
	}
	if seat, ok := poolSeatOf(pool, agent); !ok || seat.Cap <= 0 {
		return
	}
	claim, err := d.ledger.write(agent, beadID)
	if err != nil {
		d.note = "seat not reserved: " + err.Error()
		return
	}
	d.ledger.store.hold(d.ledger.fs, d.ledger.dir(), claim.ID)
}

func (d *poolSeatDecision) done() {
	if d.unlock == nil {
		return
	}
	d.unlock()
}

// poolSeatClaimSessions renders the claims other slings hold in townRoot as
// poolSessions; see poolSeatLedger.claimSessions.
func poolSeatClaimSessions(townRoot, ownID string) ([]poolSession, error) {
	// A reader, not a spawn: it claims nothing, so it gets a store of its own
	// rather than one a spawn's release is watching.
	return poolSeatLedgerFor(townRoot, newPoolSeatClaimStore()).claimSessions(ownID)
}

// claimSessions renders the claims other slings hold as poolSessions so the
// policy in choosePoolAgent counts them. ownID is skipped: a process still
// holding a claim is about to drop it, and counting both the claim and the
// session it stands for would read one polecat as two seats.
//
// A claim whose sling is gone or past the TTL is not a seat (see stale). A live
// sling's begin prunes those files before it reads; the dry run and the
// dispatcher roster read without pruning, so they skip them here rather than
// count a seat nobody holds. A claim whose content does not parse or validate is
// still pruned on this path, by read; a claim that cannot be read fails the set.
//
// The claim carries the bead its sling is for, so the roster can count the
// running sling and this seat once (gt-75fma5).
//
// An error is the claim set failing to read, which the caller must answer for
// rather than treating as no claims (gt-t8q5).
func (l *poolSeatLedger) claimSessions(ownID string) ([]poolSession, error) {
	claims, err := l.read()
	if err != nil {
		return nil, err
	}
	if len(claims) == 0 {
		return nil, nil
	}
	now := l.now()
	out := make([]poolSession, 0, len(claims))
	for _, c := range claims {
		if c.ID == ownID || c.Agent == "" || l.stale(c, now) {
			continue
		}
		out = append(out, poolSession{name: "pool-claim/" + c.ID, agent: c.Agent, created: c.CreatedAt, claim: true, hookedBead: c.Bead})
	}
	return out, nil
}

// read reads the claims on disk, discarding entries whose content does not parse
// or does not name themselves (a half-written or hand-edited file must not hold
// a seat). A claim that vanished since the listing is skipped; any other failure
// to read one is an error that removes nothing, since a read error is no
// evidence the claim is dead.
//
// A missing directory is "no claim has ever been made here" and reads as an
// empty set. Any other failure to read the directory is an error, because a
// claim set that could not be read is not a claim set that is empty: the seats
// left out are the ones the cap is holding, and a decision that counted them as
// none would take the seat of a polecat another sling is already spawning
// (gt-t8q5).
func (l *poolSeatLedger) read() ([]poolSeatClaim, error) {
	dir := l.dir()
	entries, err := l.fs.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading seat claims from %s: %w", dir, err)
	}
	claims := make([]poolSeatClaim, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		data, err := l.fs.ReadFile(path)
		if err != nil {
			// Released since the listing, or unreadable: a read error is no evidence
			// the claim is dead, so only a vanished file is skipped (gt-a4l4x5).
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("reading seat claim %s: %w", path, err)
		}
		var claim poolSeatClaim
		if err := json.Unmarshal(data, &claim); err != nil {
			_ = l.fs.Remove(path)
			continue
		}
		if claim.ID == "" || claim.PID <= 0 || claim.CreatedAt.IsZero() || claim.ID+".json" != entry.Name() {
			_ = l.fs.Remove(path)
			continue
		}
		claims = append(claims, claim)
	}
	return claims, nil
}

// stale is a claim that cannot become a session: the process that made it is
// gone, or it has held the seat past the TTL.
func (l *poolSeatLedger) stale(claim poolSeatClaim, now time.Time) bool {
	return !l.alive(claim.PID) || now.Sub(claim.CreatedAt) > poolSeatClaimTTL
}

// cleanupStale drops claims that cannot become sessions: the process that made
// them is gone, or it has held the seat past the TTL. Both mean the seat is
// free, and a stale claim is worse than a missing one — it would push a bead to
// a refused sling for a seat nobody is using.
func (l *poolSeatLedger) cleanupStale() {
	now := l.now()
	claims, err := l.read()
	if err != nil {
		// A claim set that could not be read is one this pass cannot prune:
		// the claims it might drop are the ones it cannot see, so it drops
		// nothing rather than guessing at file names in a directory it cannot
		// enumerate. The decision that called this reports the failure itself
		// (gt-t8q5).
		return
	}
	for _, claim := range claims {
		if !l.stale(claim, now) {
			continue
		}
		_ = l.fs.Remove(filepath.Join(l.dir(), claim.ID+".json"))
	}
}

// write claims a seat for this process and the bead it is about to spawn for.
func (l *poolSeatLedger) write(agent, beadID string) (poolSeatClaim, error) {
	now := l.now().UTC()
	return l.publish(poolSeatClaim{
		ID:        fmt.Sprintf("%d-%d", l.pid, now.UnixNano()),
		PID:       l.pid,
		Agent:     agent,
		Bead:      beadID,
		CreatedAt: now,
	})
}

// publish writes a claim atomically (write, then rename), so a concurrent
// decision never reads a half-written claim.
func (l *poolSeatLedger) publish(claim poolSeatClaim) (poolSeatClaim, error) {
	dir := l.dir()
	if err := l.fs.MkdirAll(dir, 0755); err != nil {
		return poolSeatClaim{}, fmt.Errorf("creating seat claim dir: %w", err)
	}
	path := filepath.Join(dir, claim.ID+".json")
	tmpPath := path + ".tmp"
	data, err := json.MarshalIndent(claim, "", "  ")
	if err != nil {
		return poolSeatClaim{}, err
	}
	if err := l.fs.WriteFile(tmpPath, data, 0644); err != nil {
		return poolSeatClaim{}, fmt.Errorf("writing seat claim: %w", err)
	}
	if err := l.fs.Rename(tmpPath, path); err != nil {
		_ = l.fs.Remove(tmpPath)
		return poolSeatClaim{}, fmt.Errorf("publishing seat claim: %w", err)
	}
	return claim, nil
}

// lockPoolDecision takes the lock that makes count-then-claim atomic. It is a
// lock of its own, not the polecat admission lock: a formula sling takes the
// admission lock and spawns through resolveTarget while still holding it
// (sling_formula.go), so a decision that reached for the same file would wait
// on its own caller.
func lockPoolDecision(townRoot string) (*flock.Flock, error) {
	lockDir := filepath.Join(townRoot, ".runtime", "locks")
	if err := os.MkdirAll(lockDir, 0755); err != nil {
		return nil, fmt.Errorf("creating polecat pool lock dir: %w", err)
	}
	lock := flock.New(filepath.Join(lockDir, "polecat-pool.lock"))
	ctx, cancel := context.WithTimeout(context.Background(), poolDecisionLockTimeout)
	defer cancel()
	locked, err := lock.TryLockContext(ctx, 25*time.Millisecond)
	if err != nil {
		return nil, fmt.Errorf("acquiring polecat pool lock: %w", err)
	}
	if !locked {
		return nil, fmt.Errorf("polecat pool lock busy for %s", poolDecisionLockTimeout)
	}
	return lock, nil
}

// poolBeadLookup reads the type and labels the sling guards need. A var so
// tests can drive them without a live database.
var poolBeadLookup = func(stores slingStores, townRoot, beadID string) (poolBead, error) {
	issue, err := stores.show(townRoot, beadID)
	if err != nil {
		return poolBead{}, err
	}
	return poolBead{ID: issue.ID, Type: issue.Type, Labels: issue.Labels}, nil
}

// poolBeadLabelAdd attaches a label to a bead. A var so tests can watch the
// write the spec dispatcher makes without a live database.
var poolBeadLabelAdd = func(townRoot, beadID, label string) error {
	return pinnedBd(resolveBeadDirFromTownRoot(townRoot, beadID)).Update(beadID, beads.UpdateOptions{AddLabels: []string{label}})
}

// poolBeadLabelRemove takes a label off a bead, beside poolBeadLabelAdd and
// through the same pinned store, so the spec dispatcher's drop of a stale split
// label writes to the bead's own database. A var so tests can watch the write
// without a live database.
var poolBeadLabelRemove = func(townRoot, beadID, label string) error {
	return pinnedBd(resolveBeadDirFromTownRoot(townRoot, beadID)).Update(beadID, beads.UpdateOptions{RemoveLabels: []string{label}})
}

// poolRouter is the pool decision for one town with its collaborators
// explicit: the town's polecat_pool, the town root the seats mid-landing are
// read from, the tmux sessions it counts, each polecat's own bead state, the
// work beads the landing seats are confirmed with, the seat claims, and the
// clock. poolRouterFor wires the real ones; the free functions below are thin
// wrappers over it.
type poolRouter struct {
	// townRoot anchors the occupancy reads that live outside tmux: the seats
	// mid-landing (poolOccupiedSessions). Empty is a router with no town to
	// read, which counts live sessions alone.
	townRoot string
	// pool returns the town's polecat_pool, nil when none is configured or the
	// settings cannot be read.
	pool        func() *config.PolecatPool
	sessions    func() sessionLister
	disposition polecatDispositionFunc
	work        poolSeatWorkFunc
	seats       *poolSeatLedger
	now         func() time.Time
}

// poolRouterFor wires the pool decision to the town on disk, the tmux server,
// bd (each polecat's own state, and the work beads a landing seat is confirmed
// with), and the seat claim of the spawn asking. Every store it opens comes
// from stores, so the sling that spawned counts the seat decision's bd calls on
// its trace (gt-h3bka5).
func poolRouterFor(stores slingStores, townRoot string, store *poolSeatClaimStore) *poolRouter {
	return poolRouterForWith(townRoot, store, func(dir string) beads.Client { return stores.open(dir) })
}

// poolRouterForWith is poolRouterFor with the store for a directory passed in,
// so a test can run the router over a fake. The seat reads go through one
// poolSeatBatch: two bd calls per rig, however many polecat directories the rig
// holds, where the per-seat read spent two on every one (gt-ckz0r). The batch
// lives as long as the router, which is one routing decision: route reads the
// seats once, under the seat lock, and each spawn builds its own router. Nothing
// carries a read into the next decision, so a seat that changed since is seen
// there (gt-rcktb).
func poolRouterForWith(townRoot string, store *poolSeatClaimStore, storeFor func(dir string) beads.Client) *poolRouter {
	batch := newPoolSeatBatch(townRoot,
		func(rigName string) beads.Client { return storeFor(filepath.Join(townRoot, rigName)) },
		func(bd beads.Client, id string) (*beads.Issue, error) { return bd.Show(id) })
	return &poolRouter{
		townRoot: townRoot,
		pool: func() *config.PolecatPool {
			ts, err := config.LoadOrCreateTownSettings(config.TownSettingsPath(townRoot))
			if err != nil || ts == nil {
				return nil
			}
			return ts.PolecatPool
		},
		sessions:    newPoolSessionLister,
		disposition: batch.disposition,
		work:        func(ids []string) (map[string]*beads.Issue, error) { return storeFor(townRoot).ShowMultiple(ids) },
		seats:       poolSeatLedgerFor(townRoot, store),
		now:         time.Now,
	}
}

// peekPolecatPoolAgent is the pool decision without the side effects:
// `gt sling --dry-run` must print the route it would take — a refusal included,
// since that is the route a live sling would take — without claiming a seat. It
// gets a store nothing else reads, because a preview must leave the pool's
// state alone.
func peekPolecatPoolAgent(townRoot, requested string) (agent, reason string, err error) {
	return poolRouterFor(slingStores{}, townRoot, newPoolSeatClaimStore()).route(requested, false)
}

// errPoolBackpressure identifies a pool refusal so callers and tests can match
// it with errors.Is without parsing the message.
var errPoolBackpressure = errors.New("polecat pool backpressure")

// poolBackpressureError is the typed refusal: the pool's seat is at its cap. The message leads with `sling refused:`, the marker that tells
// an automatic dispatcher to defer the bead instead of failing it (internal/
// dispatch/refusal.go), and carries the pool's own reason line.
//
// There is no flag that spawns past the cap, deliberately (gt-4lbz). An
// automated path that carries --force for the safety guards it also needs opens
// the cap with that same flag, so a cap that --force opens is a cap no
// automated path is actually held by: that is the spawn (a 4th flash session
// on a seat capped at 3) this guard exists to stop. Capacity is a property of
// the town, so it is raised where it is declared — the seat's cap in
// polecat_pool.seats, or polecat_pool.max_total when the town's total is what
// held it — which the pool reads on every sling.
type poolBackpressureError struct {
	Reason string
	// Raise is the polecat_pool key the operator raises to spawn: a seat's cap
	// or max_total for the town's total. Empty is the seat map, the place a
	// seat cap is declared.
	Raise string
}

func (e *poolBackpressureError) Error() string {
	raise := e.Raise
	if raise == "" {
		raise = "polecat_pool.seats"
	}
	return dispatch.SlingRefusalMarker + " " + e.Reason + "; raise " + raise + " to spawn"
}

func (e *poolBackpressureError) Unwrap() error { return errPoolBackpressure }

// poolUncountedFallback is the agent a decision falls back to when it cannot
// count something it decides from: the one the caller asked for, else the first
// seat by name that is open (a cap above 0, outside its closed window at now,
// and not pinned-only), else none, which leaves the caller's own default agent
// to run. The reason line names whichever it was, so a fallback never reads as
// a deliberate route.
func poolUncountedFallback(pool *config.PolecatPool, requested string, now time.Time) (agent, name string) {
	if requested != "" {
		return requested, requested
	}
	for _, a := range poolSeatAgents(pool) {
		if pool.Seats[a].Cap > 0 && !poolSeatClosedAt(pool, a, now) && !poolSeatPinnedOnly(pool, a) {
			return a, a
		}
	}
	return "", "the default agent"
}

// occupied is the count the pool decides from, read in full: the live sessions
// and the seats mid-landing, read through this router's sources and the pool as
// it is read now. A dry run decides from it — it takes no lock, so splitting the
// read buys it nothing — and route keeps it for a town with no pool. A live
// sling never passes it to begin: begin runs it under the seat-decision lock,
// and that would put the count's bd reads inside the lock (gt-crkhv).
func (r *poolRouter) occupied() func() ([]poolSession, error) {
	return func() ([]poolSession, error) {
		return poolOccupiedSessions(r.lister(), r.townRoot, r.disposition, r.work, r.pool(), r.now, sandboxSeatDeathsFor(r.townRoot))
	}
}

// seatSnapshot reads the seat picture a live sling counts from, before the
// seat-decision lock: the pool's occupied seats and the seats their own state
// releases (poolSeatSnapshotWith — the same picture the spec dispatcher's roster
// builds for its tick). The count under the lock then lists the town's sessions
// and carries this picture into it (snapshotOccupied), so the lock spans the
// cheap sources only (gt-crkhv).
//
// The read has to happen here because it is the slow half of the count: a bd
// round trip per rig for the seats' agent beads and their assigned work, plus
// one for the landing seats' work beads. Taken under the lock it would
// serialize concurrent slings (gt-crkhv, gt-u0zq0).
//
// A picture that cannot be read degrades the count to the live sessions alone,
// which can admit a sling past the cap while a seat is mid-landing, the same gap
// as gt-3o7zk.
//
// The count and the claim stay one atom (gt-8o35b). The count is still taken
// under the lock, and what it must be atomic against is a live session: a sling
// that starts a session and drops its claim in the window between an unlocked
// read and the lock would otherwise be counted by neither. That listing is the
// lock's own, so the window stays closed.
//
// Where the picture is older than the lock, the age can only cost a seat for one
// decision, never free one: a seat the picture read held is carried into the
// count even if it freed since, and a seat it read free stays released only for
// the session it read (releasedAt), so a session that appeared since counts.
// What the window is too short for is a seat whose session dies and whose
// submission records in it — the seat its restart takes again, and the window
// the dispatcher's roster runs for a whole tick (gt-0axfg).
func (r *poolRouter) seatSnapshot() (poolSeatSnapshot, error) {
	return poolSeatSnapshotWith(r.lister(), r.townRoot, r.disposition, r.work, r.pool(), r.now)
}

// lister is the tmux source this router's seat reads take sessions from: the
// router's sessions, read through the sling's census (censusLister), so the
// seat decision and the admission probe each sandboxed seat once.
func (r *poolRouter) lister() sessionLister {
	return recordRoleListerFor(r.townRoot, censusLister{r.sessions()})
}

// recordRoleListerFor wraps lister in recordRoleLister, so a sandboxed seat
// whose GT_ROLE read fails with an error other than not-found is answered from
// its record (gt-cv3tf8). No town, no record to read.
func recordRoleListerFor(townRoot string, lister sessionLister) sessionLister {
	if townRoot == "" {
		return lister
	}
	return recordRoleLister{sessionLister: lister, townRoot: townRoot}
}

// poolSeatSnapshot is the seat picture of one spec dispatch tick: the roster's
// occupied seats, the seats its read released, and when it was read.
type poolSeatSnapshot struct {
	// sessions are the roster's occupied seats.
	sessions []poolSession
	// released names the seats ("rig/polecat") whose session the roster's
	// polecat-state read found no longer spending one (polecatSeatOccupied):
	// an idle-pr-open seat, or one holding only preserved commits.
	released map[string]bool
	// at is when the roster was read. A session created after it is not the
	// one the roster released.
	at time.Time
	// probed is how many seats the roster's dead-hooked walk ran the full seat
	// state read (the worktree probe) for. It is logged with the tick, so a
	// read that stopped probing seats no hook holds shows it (gt-gg9hv.73).
	probed int
}

// releasedAt reports whether s is a session the roster released: its seat was
// released and the session existed when the roster read it. A zero creation
// time is an unknown one and does not count as released.
func (p poolSeatSnapshot) releasedAt(s poolSession) bool {
	return s.rig != "" && s.polecat != "" && p.released[s.rig+"/"+s.polecat] &&
		!s.created.IsZero() && s.created.Before(p.at)
}

// releasedSeatRecorder wraps a disposition and notes every seat it reports free
// (poolSeatStateOccupied), so the tick's slings count the same seats free
// (snapshotOccupied) without another bd read.
func releasedSeatRecorder(disposition polecatDispositionFunc) (polecatDispositionFunc, func() map[string]bool) {
	var mu sync.Mutex
	released := map[string]bool{}
	if disposition == nil {
		return nil, func() map[string]bool { return released }
	}
	recorder := func(rigName, polecatName string) (poolSeatState, error) {
		state, err := disposition(rigName, polecatName)
		if !poolSeatStateOccupied(state, err) {
			mu.Lock()
			released[rigName+"/"+polecatName] = true
			mu.Unlock()
		}
		return state, err
	}
	return recorder, func() map[string]bool {
		mu.Lock()
		defer mu.Unlock()
		out := make(map[string]bool, len(released))
		for k := range released {
			out[k] = true
		}
		return out
	}
}

// snapshotOccupied is the occupancy read of a sling the spec dispatcher runs:
// the live polecat sessions (a tmux listing, no bd read) less the seats the
// tick's roster released, plus the roster's dead-hooked and mid-landing seats
// that no session accounts for. A session new since the roster counts. The
// snapshot's own live sessions and claims are dropped: the listing replaces the
// former and the ledger appends the latter under the decision lock (gt-t8q5).
//
// The listing is read through the same dead-seat answer as the roster
// (deadSandbox), so a seat the roster counted dead-hooked is not read back as
// live here (gt-tj446). A seat the roster read live whose session the answer
// now drops as dead is carried as dead-hooked: the roster's own dead read would
// list it on a fresh read, and dropping it would count the seat nowhere while
// its bead is still hooked (gt-0axfg). A seat the roster released is not
// carried: the roster read its bead terminal and counts it free.
//
// A zero snapshot is the count of a live sling whose picture could not be read:
// the live sessions alone, with nothing to release or carry (poolRouter.route).
func snapshotOccupied(snapshot poolSeatSnapshot, seatAgent poolSeatAgentFunc, lister func() sessionLister, deadSandbox sandboxSeatDeadFunc, now func() time.Time) func() ([]poolSession, error) {
	return func() ([]poolSession, error) {
		listed, err := listPolecatSessionsWith(lister(), seatAgent, nil, now())
		if err != nil {
			return nil, &poolOccupancyError{sessions: true, err: err}
		}
		kept, deadSeats := partitionDeadSandboxSeats(listed, deadSandbox)
		live := kept[:0:0]
		for _, s := range kept {
			if !snapshot.releasedAt(s) {
				live = append(live, s)
			}
		}
		seats := liveSeatKeys(live)
		out := live
		for _, s := range snapshot.sessions {
			if carried, ok := snapshot.carryForward(s, deadSeats, seats); ok {
				out = append(out, carried)
			}
		}
		return out, nil
	}
}

// carryForward reports whether one of the roster's seats joins the result of
// snapshotOccupied, and returns it as it should count.
//
// A seat the roster read live joins only as the dead-hooked seat a fresh dead
// read would list: the listing must now answer it dead and the roster must not
// have released it (gt-0axfg). Otherwise the listing already holds it or the
// roster counted it free. A seat the roster already counted dead-hooked or
// mid-landing joins unless a live session has taken it since.
func (p poolSeatSnapshot) carryForward(s poolSession, deadSeats, liveSeats map[string]bool) (poolSession, bool) {
	seat := s.seatKey()
	if !s.deadHooked && !s.landing {
		if !deadSeats[seat] || p.releasedAt(s) {
			return poolSession{}, false
		}
		s.deadHooked = true
	}
	if liveSeats[seat] {
		return poolSession{}, false
	}
	return s, true
}

// seatKey names the pool seat a session holds, "rig/polecat", or "" when the
// session names none.
func (s poolSession) seatKey() string {
	if s.rig == "" || s.polecat == "" {
		return ""
	}
	return s.rig + "/" + s.polecat
}

// route decides the route. live distinguishes a sling that will spawn from a
// dry run: only a live sling claims a seat.
//
// The count it decides from is the pool's occupied seats: the live sessions and
// the seats mid-landing (poolOccupiedSessions, the same source the dispatch
// picture reads), plus the claims other slings hold — the sessions and claims
// read inside the one seat-decision lock begin takes (gt-8o35b). A polecat that
// submitted and left its seat to land still holds it, so a second sling admits
// into a full pool only when the pool has room (gt-3o7zk).
//
// A live sling decides from a seat picture read before that lock (seatSnapshot),
// carried by snapshotOccupied, so the lock covers no bd read (gt-crkhv). The
// spec dispatcher passes its tick's roster to routeWith instead: the same split,
// taken one tick earlier.
//
// A picture that cannot be read degrades the count to the live sessions alone
// rather than reading it again under the lock: that count is the cheap half of
// the same picture (snapshotOccupied over a zero snapshot), and the reason names
// the failed picture so a degraded route never reads as a counted one.
func (r *poolRouter) route(requested string, live bool) (agent, reason string, err error) {
	if !live || r.pool() == nil {
		return r.routeWith(requested, live, r.occupied())
	}
	snapshot, snapErr := r.seatSnapshot()
	if snapErr != nil {
		return r.routeWithNotice(requested, true,
			snapshotOccupied(poolSeatSnapshot{}, poolSeatAgentFor(r.townRoot), r.lister, sandboxSeatDeathsFor(r.townRoot), r.now),
			"pool: cannot read the seat picture ("+snapErr.Error()+"), counting live sessions only")
	}
	return r.routeWith(requested, true, snapshotOccupied(snapshot, poolSeatAgentFor(r.townRoot), r.lister, sandboxSeatDeathsFor(r.townRoot), r.now))
}

// routeWith is route over a given occupancy read. The spec dispatcher passes
// snapshotOccupied over the roster it already read, so a dispatched sling
// spends no seat reads of its own; route passes snapshotOccupied over the
// picture it read before the lock.
func (r *poolRouter) routeWith(requested string, live bool, occupied func() ([]poolSession, error)) (agent, reason string, err error) {
	return r.routeWithNotice(requested, live, occupied, "")
}

// routeWithNotice is routeWith with a notice of a read the decision could not
// make. The notice opens the reason, and the refusal message is built from that
// reason, so a route taken from a degraded count says so wherever its decision
// is read. An empty notice is routeWith.
func (r *poolRouter) routeWithNotice(requested string, live bool, occupied func() ([]poolSession, error), notice string) (agent, reason string, err error) {
	pool := r.pool()
	if pool == nil {
		return "", "", nil
	}
	// No release of a previous claim before counting: the store is this
	// spawn's, and a spawn makes one decision. A claim from an earlier spawn
	// was dropped by StartSession or the rollback that ended it, and
	// claimSessions skips this store's own claim anyway.
	sessions, seat, seatErr := r.seats.begin(live, occupied)
	defer seat.done()
	if seatErr != nil {
		// A seat the pool does not own is not the pool's to override on a
		// failed read any more than it is the pool's to admit (gt-67fj): the
		// request stands untouched, same as choosePoolAgent. Both failure
		// paths — an occupancy read and a claims read — take it.
		if !poolOwnsAgent(pool, requested) {
			return "", "", nil
		}
		// A town whose seats cannot be counted is not a town at its cap, so
		// the cap stays off here — a refusal would otherwise stop every sling
		// on a tmux hiccup — and the reason names the read that failed rather
		// than passing an unknown count off as a clean one (gt-t8q5, gt-67fj).
		// No seat is claimed on either path.
		fallback, named := poolUncountedFallback(pool, requested, r.now())
		var oe *poolOccupancyError
		if errors.As(seatErr, &oe) {
			what := "count seats"
			if oe.sessions {
				what = "list sessions"
			}
			return fallback,
				withPoolNotice(notice, "pool: cannot "+what+" ("+seatErr.Error()+"), using "+named), nil
		}
		return fallback,
			withPoolNotice(notice, "pool: cannot read seat claims ("+seatErr.Error()+"), using "+named), nil
	}
	agent, reason, refused, raise := choosePoolAgent(pool, requested, sessions, r.now())
	if live && !refused {
		// The claim names the bead this spawn is for, so the roster counts the
		// running sling and the seat its claim holds once (gt-75fma5). A store
		// the caller never handed a bead writes a claim with none.
		bead := ""
		if r.seats.store != nil {
			bead = r.seats.store.bead
		}
		seat.claimFor(agent, pool, bead)
	}
	if seat.note != "" {
		reason = fmt.Sprintf("%s [%s]", reason, seat.note)
	}
	reason = withPoolNotice(notice, reason)
	if refused {
		return agent, reason, &poolBackpressureError{Reason: reason, Raise: raise}
	}
	return agent, reason, nil
}

// withPoolNotice puts a decision's notice in front of its reason.
func withPoolNotice(notice, reason string) string {
	if notice == "" {
		return reason
	}
	if reason == "" {
		return notice
	}
	return notice + "; " + reason
}
