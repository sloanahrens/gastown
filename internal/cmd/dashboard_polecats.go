package cmd

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/daemon"
	"github.com/steveyegge/gastown/internal/dashboard"
	"github.com/steveyegge/gastown/internal/events"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/landings"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/storypoints"
	"github.com/steveyegge/gastown/internal/tmux"
)

// dashLandings reads every rig's landings file and keeps the records until a
// file changes, so the om panel and the polecat panel share one read.
type dashLandings struct {
	townRoot string

	mu     sync.Mutex
	stamps map[string]fileStamp
	// failed holds the paths whose last read failed; their stamps are not
	// remembered, so the next get reads them again and a good read drops them.
	failed map[string]bool
	recs   []omRecord
}

func newDashLandings(townRoot string) *dashLandings {
	return &dashLandings{townRoot: townRoot, stamps: map[string]fileStamp{}}
}

// get returns every landing record, re-reading only when a file's size or
// modification time moved, or its last read failed.
func (l *dashLandings) get() []omRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	rigs, _ := knownRigNames(l.townRoot)
	var paths []string
	for _, rig := range append([]string{"hq"}, rigs...) {
		if path, err := landings.Path(l.townRoot, rig); err == nil {
			paths = append(paths, path)
		}
	}
	changed := len(paths) != len(l.stamps)
	next := make(map[string]fileStamp, len(paths))
	for _, p := range paths {
		st, _ := stampFile(p)
		next[p] = st
		if old, ok := l.stamps[p]; !ok || old != st || l.failed[p] {
			changed = true
		}
	}
	if changed {
		var recs []omRecord
		failed := make(map[string]bool)
		for _, p := range paths {
			got, err := loadOMRecords(p)
			recs = append(recs, got...)
			if err != nil {
				// Keep what it yielded, remember the failure, forget the stamp.
				failed[p] = true
				delete(next, p)
			}
		}
		l.recs, l.stamps, l.failed = recs, next, failed
	}
	return l.recs
}

// unread names every landings file whose last read failed, sorted, so the
// Landings feed says its figures may be short (gt-jpiyd4).
func (l *dashLandings) unread() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for p := range l.failed {
		out = append(out, filepath.Base(p)+" landings file")
	}
	sort.Strings(out)
	return out
}

// markLandingsUnread appends names to tr.Unread; the Trend closure calls it
// with recs.unread() after recs.get() (gt-jpiyd4).
func markLandingsUnread(tr *dashboard.Trend, names []string) {
	tr.Unread = append(tr.Unread, names...)
}

// dashLabelsShown are the labels worth a badge: the ones that say a bead is
// waiting on someone or somewhere, not the bookkeeping ones.
var dashLabelsShown = map[string]bool{
	"needs-human": true, "needs-overseer": true, "needs-operator": true,
	"deferred": true, "failed": true,
}

func dashBadgeLabels(labels []string) []string {
	var out []string
	for _, l := range labels {
		if n := strings.TrimPrefix(l, "gt:"); dashLabelsShown[n] {
			out = append(out, n)
		}
	}
	return out
}

// dashSeat is one polecat as the town's own inventory sees it, with the work
// bead the inventory found assigned to it.
type dashSeat struct {
	Rig, Name string
	Session   string
	RigParked bool // the polecat's rig is parked
	Item      polecatInventoryItem
	Issue     *beads.Issue // the assigned work, nil when it holds none
	// HookedAt is when Issue was dispatched: the same clock the overrun guard
	// judges (events.DispatchStart), so the Age column and the guard's nudge
	// and stop thresholds cannot disagree (gt-tzbtf). It is the bead's first
	// dispatch since its last run-end event (the seat's gt done, a hand close,
	// or the guard's stop), not the sling that reached this seat, so a bead
	// handed between seats keeps one age. A bead the events log does not
	// dispatch falls back to the agent bead's last write, which gt sling makes
	// as it hooks the bead and which can only read short; zero when the agent
	// bead is missing or undated (gt-jwmxo).
	HookedAt time.Time
	// Sandbox is the seat's liveness where the host tmux cannot see it: a
	// sandboxed seat's session lives inside its sandbox (gt-43k7c).
	Sandbox dashSandboxSeat
	// Kept is the submitted time of the bead the daemon keeps this seat for,
	// until the jev_rules battery has asked about it; nil when the daemon keeps
	// nothing for the seat (gt-ddg96x).
	Kept *time.Time
}

// dashSandboxSeat is a sandboxed seat's liveness as the town answers it. The
// host tmux never lists the seat's session, so absence from the host listing
// says nothing about the seat.
type dashSandboxSeat struct {
	// Seat is true when the agent's seat runs in a sandbox, from the town's seat
	// settings.
	Seat bool
	// Sampled is true once the patrol has recorded a liveness sample for the
	// seat. Before that the town has no answer for it, and a session the host
	// cannot see is a question rather than a death.
	Sampled bool
	// Unknown is true when the town's seat settings could not be read, so
	// nothing says whether the seat is a sandbox seat at all.
	Unknown bool
}

// dashPolecatInputs is everything the polecat table is built from, so the
// join is a pure function a test can drive.
type dashPolecatInputs struct {
	Now      time.Time
	Seats    []dashSeat
	Ready    map[string]bool      // beads submitted and waiting to land
	Sessions map[string]time.Time // tmux session -> last window activity
	// Heartbeats is a sandboxed seat's session heartbeat, keyed by session name.
	// It clocks only a running seat the host tmux neither lists nor clocks.
	Heartbeats map[string]time.Time
	// SessionsKnown is false when tmux could not be read. The session list is
	// then empty by failure, not by fact, and a polecat with work and no
	// session is unknown, not stalled.
	SessionsKnown bool
	Records       []omRecord
}

// dashPolecatState maps the town's inventory state to the dashboard's and adds
// one rule of its own: a seat the daemon keeps for the jev_rules battery reads
// kept (jev) when it holds no bead, so a seat slung again reads as the
// inventory has it. Where that rule falls among the others is the order of the
// switch below.
func dashPolecatState(item polecatInventoryItem, hasWork, ready, kept bool, labels []string) (state, reason string) {
	d := item.Disposition
	switch {
	case hasWork && hasAnyLabel(labels, "needs-human", "gt:needs-human", "needs-overseer", "gt:needs-overseer", "needs-operator", "gt:needs-operator"):
		return dashPersonState(labels)
	case hasWork && ready:
		return dashboard.StateQueued, "submitted for landing"
	case kept && !hasWork:
		return dashboard.StateKept, "the daemon keeps this seat until the jev_rules battery has asked about its submission"
	}
	switch item.State {
	case polecat.StateWorking:
		return dashboard.StateWorking, d.Reason
	case polecat.StateSubmitted:
		return dashboard.StateQueued, d.Reason
	case polecat.StateSpawning:
		return dashboard.StateSpawning, d.Reason
	case polecat.StateStalled, polecat.StateStuck, polecat.StateZombie:
		return dashboard.StateStalled, "assigned work and no live session"
	case polecat.StateReviewNeeded:
		return dashboard.StateReviewNeeded, d.Reason
	}
	switch {
	case d.ReuseStatus == polecat.WorkstateReuseStatusParked:
		return dashboard.StateParked, d.Reason
	case item.Spawning:
		// A seat inside its spawn grace is still starting: its git facts come
		// from a host worktree that may be a leftover of an earlier run, so
		// they do not read it as recovery yet (gt-915m14).
		return dashboard.StateSpawning, "inside its spawn grace"
	case d.NeedsRecovery:
		if d.Reason == "cleanup-unknown" && item.GitStateSource != polecat.GitStateSourceLive {
			return dashboard.StateRecovery, dashUnmeasuredGitReason(item)
		}
		return dashboard.StateRecovery, d.Reason
	}
	return dashboard.StateIdle, ""
}

// dashUnmeasuredGitReason says why a finished seat with no recorded cleanup
// status reads recovery and names the command that measures its git state: a
// probe that never ran (or failed) cannot clear the missing status, so the seat
// is not reusable, and the bare cleanup-unknown hint would not say that its git
// facts are simply unmeasured (gt-bk2wkh). A measured seat keeps its own reason.
func dashUnmeasuredGitReason(item polecatInventoryItem) string {
	why := strings.TrimSpace(item.GitStateReason)
	if why == "" {
		why = "no worktree path to probe"
	}
	return fmt.Sprintf("git state not measured (%s); gt polecat check-recovery %s/%s reads it live", why, item.Rig, item.Name)
}

// dashPersonState names the person a person label points at, so the row says
// who must act rather than that someone must (gt-slmaz): the overseer's label
// first, then the operator's, and the old needs-human label a bead may still
// carry (gt-zjel5) reads as the person hold it always has.
func dashPersonState(labels []string) (state, reason string) {
	switch {
	case hasAnyLabel(labels, "needs-overseer", "gt:needs-overseer"):
		return dashboard.StateNeedsOverseer, "the bead is labeled needs-overseer"
	case hasAnyLabel(labels, "needs-operator", "gt:needs-operator"):
		return dashboard.StateNeedsOperator, "the bead is labeled needs-operator"
	}
	return dashboard.StateNeedsHuman, "the bead is labeled needs-human"
}

// dashPolecatStateSince is when a seat entered the state it is in, for the one
// state the hook time does not date: a bead submitted for landing entered
// queued at its last write, the label write gt done makes, which is the wait
// the Landings panel ages from the same field. Every other state answers nil,
// and the page reads the hub's hook time (gt-iv7jf). A last write that does not
// parse answers an error, so the caller reports the hook fallback instead of
// letting it happen silently (gt-uqmdg). A kept seat is dated by the submit its
// record holds (gt-ddg96x); a record with no submit stamp answers an error, so
// the kept row names the missing read instead of showing no clock unexplained.
func dashPolecatStateSince(state string, issue *beads.Issue, kept *time.Time) (*time.Time, error) {
	if state == dashboard.StateKept {
		if kept == nil || kept.IsZero() {
			return nil, errors.New("the kept seat's submit time is missing from its record")
		}
		return kept, nil
	}
	if state != dashboard.StateQueued || issue == nil {
		return nil, nil
	}
	at, err := time.Parse(time.RFC3339, issue.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &at, nil
}

// buildDashPolecats joins the seats with their session, bead and record.
func buildDashPolecats(in dashPolecatInputs) []dashboard.Polecat {
	type rec struct {
		landed, approved int
		scoreSum         float64
		scoreN           int
	}
	record := map[string]*rec{}
	since := in.Now.Add(-24 * time.Hour)
	for _, r := range in.Records {
		parts := strings.Split(r.Branch, "/")
		if len(parts) < 3 || parts[0] != "polecat" || r.LandedAt.Before(since) {
			continue
		}
		k := r.Rig + "/" + parts[1]
		if record[k] == nil {
			record[k] = &rec{}
		}
		x := record[k]
		x.landed++
		if omOutcome(r.OMVerdict) == "approved" {
			x.approved++
			if r.OMScore > 0 {
				x.scoreSum += r.OMScore
				x.scoreN++
			}
		}
	}

	out := make([]dashboard.Polecat, 0, len(in.Seats))
	for _, s := range in.Seats {
		p := dashboard.Polecat{Rig: s.Rig, Name: s.Name, RigParked: s.RigParked, Agent: s.Item.Agent, CountsTowardCapacity: s.Item.Disposition.CountsTowardCapacity}
		p.RejectCount = dashSeatRejectCount(s.Issue)
		if x := record[s.Rig+"/"+s.Name]; x != nil {
			p.Landed24h, p.Approved24h = x.landed, x.approved
			if x.scoreN > 0 {
				v := x.scoreSum / float64(x.scoreN)
				p.AvgScore24h = &v
			}
		}
		if at, ok := in.Sessions[s.Session]; ok {
			p.HasSession = true
			at := at
			p.LastActive = &at
		} else if s.Item.SessionRunning {
			// The session is up where the host tmux neither lists nor clocks it
			// (inside a sandbox), so the row says it has one. Its last activity is
			// the seat's heartbeat when it has one, and unknown (nil) otherwise,
			// never zero (gt-43k7c, gt-09j5gz).
			p.HasSession = true
			if at, ok := in.Heartbeats[s.Session]; ok && !at.IsZero() {
				p.LastActive = &at
				p.LastActiveBy = "heartbeat"
			}
		}
		var labels []string
		hasWork := s.Issue != nil
		if hasWork {
			p.Bead = s.Issue.ID
			p.Title = s.Issue.Title
			p.Description = truncateRunes(dashBeadSummary(s.Issue.Description), dashboard.DescriptionCap)
			pr := s.Issue.Priority
			p.Priority = &pr
			labels = s.Issue.Labels
			p.Labels = dashBadgeLabels(labels)
			// The badge labels drop the estimate, so the seat carries it on its own.
			if n, ok := storypoints.EstimateOf(labels); ok {
				p.SPEstimate = &n
			}
			// The seat's record of the hook dates the bead for the pane when
			// the feed has no dispatch line for it (gt-jwmxo).
			if !s.HookedAt.IsZero() {
				at := s.HookedAt
				p.Hooked = &at
			}
		}
		p.State, p.Reason = dashPolecatState(s.Item, hasWork, hasWork && in.Ready[p.Bead], s.Kept != nil, labels)
		at, err := dashPolecatStateSince(p.State, s.Issue, s.Kept)
		switch {
		case err != nil && p.State == dashboard.StateKept:
			// The kept seat's submit time is unread, so its wait has no clock:
			// the row says which read failed rather than dropping it (gt-ddg96x).
			p.Reason = "the kept seat's submit time could not be read: " + err.Error()
		case err != nil:
			// The bead's last write could not be read, so the queued wait has no
			// clock of its own and the page dates it from the hook: say so rather
			// than let the fallback pass as the submit time (gt-uqmdg).
			p.Reason = "the bead's last write could not be read, so the queued wait is dated from the hook"
		case at != nil:
			p.StateSince = at
		}
		if !in.SessionsKnown && p.State == dashboard.StateStalled {
			p.State, p.Reason = dashboard.StateUnknown, "tmux could not be read, so stalled cannot be told from working"
		}
		if s.Sandbox.Seat && hasWork && !s.Sandbox.Sampled && p.State == dashboard.StateStalled {
			// A sandbox seat the patrol has not sampled yet: no session the host
			// can see says nothing about it, so the seat is starting (gt-43k7c).
			p.State, p.Reason = dashboard.StateSpawning, "sandbox seat starting: no liveness sample yet"
		}
		if s.Sandbox.Unknown && hasWork && p.State == dashboard.StateStalled {
			// The seat settings could not be read: a seat the host tmux cannot see
			// may be a sandbox seat that is alive, so stalled cannot be told apart.
			p.State, p.Reason = dashboard.StateUnknown, "seat settings could not be read, so stalled cannot be told from a sandbox seat starting"
		}
		p.Hints = dashPolecatHints(s.Rig, s.Name, p.Bead, p.State)
		out = append(out, p)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if ri, rj := dashStateRank(out[i].State), dashStateRank(out[j].State); ri != rj {
			return ri < rj
		}
		return out[i].Rig+"/"+out[i].Name < out[j].Rig+"/"+out[j].Name
	})
	return out
}

// dashSeatRejectCount is the rework round a seat row carries: how many times
// the bead it holds was refused for review. The notes ride the issue the row
// already reads for its description, so the count costs no bead read of its
// own. A seat whose bead record was not read has no notes to count and keeps
// an empty count, so the row is built as before (gt-k9s5lv).
func dashSeatRejectCount(issue *beads.Issue) int {
	if issue == nil {
		return 0
	}
	return land.CountRejections(issue.Notes)
}

// dashBeadSummary is what a seat's hover says about its bead: the description
// without the dispatcher's attachment lines, cut to the body of its "## Goal"
// section (up to the next "## " heading) or, with no such section, to its first
// paragraph (gt-dhc6o).
func dashBeadSummary(desc string) string {
	lines := strings.Split(strings.TrimSpace(beads.StripAttachmentFields(desc)), "\n")
	for i, l := range lines {
		if !strings.EqualFold(strings.TrimSpace(l), "## Goal") {
			continue
		}
		rest := lines[i+1:]
		for j, l := range rest {
			if strings.HasPrefix(strings.TrimSpace(l), "## ") {
				rest = rest[:j]
				break
			}
		}
		return strings.TrimSpace(strings.Join(rest, "\n"))
	}
	for i, l := range lines {
		if strings.TrimSpace(l) == "" {
			lines = lines[:i]
			break
		}
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func hasAnyLabel(labels []string, want ...string) bool {
	for _, l := range labels {
		for _, w := range want {
			if l == w {
				return true
			}
		}
	}
	return false
}

// dashStateRank orders the table: what needs a look first, idle last.
func dashStateRank(state string) int {
	switch state {
	case dashboard.StateNeedsHuman, dashboard.StateNeedsOverseer, dashboard.StateNeedsOperator:
		return 0
	case dashboard.StateStalled, dashboard.StateUnknown:
		return 1
	case dashboard.StateReviewNeeded, dashboard.StateRecovery:
		return 2
	case dashboard.StateQuiet:
		return 3
	case dashboard.StateWorking, dashboard.StateSpawning:
		return 4
	case dashboard.StateGating:
		return 5
	case dashboard.StateQueued, dashboard.StateKept:
		return 6
	case dashboard.StateParked:
		return 7
	}
	return 8
}

// dashSeatKey is what a cached classification depends on: the seat's spawn
// grace clock, the work assigned to the polecat, whether its session is up,
// whether it is inside its spawn grace window, and the seat's field record its
// row is built from. The grace is a function of time alone, so without it a
// polecat that just left its grace would keep the "spawning" reading until the
// ttl. The record is hashed whole, so a field added to it later needs no edit
// here; no record hashes the empty struct. The id is quoted so its free text
// cannot spell a separator and pass for another part.
func dashSeatKey(clock, now time.Time, grace time.Duration, activeID string, running bool, fields ...any) string {
	inGrace := !clock.IsZero() && now.Sub(clock) < grace
	var record any = struct{}{}
	if len(fields) > 0 && fields[0] != nil {
		record = fields[0]
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		// Cannot fail for strings and bools; the printed form still covers every field.
		encoded = []byte(fmt.Sprintf("%#v", record))
	}
	sum := sha256.Sum256(encoded)
	return fmt.Sprintf("%d:%q:%t:%t:%s", clock.UnixNano(), activeID, running, inGrace, hex.EncodeToString(sum[:]))
}

// dashSeatCache keeps a polecat's classification between refreshes. The
// classification includes a live git probe of its worktree (the same one gt
// polecat list pays per seat), and an idle polecat's worktree does not change
// on its own, so the result is reused until the seat's clock, its agent
// fields, its assigned work or its session changes, or ttl passes.
type dashSeatCache struct {
	ttl time.Duration
	now func() time.Time

	// refusals is the bd sql refusal memory every rig store this cache opens
	// shares, so a merge-request read the gateway refused is sent once for the
	// cache's life, not once per poll (gt-pcrz0u).
	refusals *beads.SQLRefusalMemory
	// storeOpts are added to every rig store the cache opens. Production sets
	// none; a test answers the store's bd runner through it.
	storeOpts []beads.Option
	// seatRead answers a seat's fields; nil is the town's seat reader.
	seatRead seatFieldsReader
	// clockRead answers a seat's intent record; nil reads the town's record.
	clockRead func(townRoot, rigName, polecatName string) (intent.Record, error)

	mu sync.Mutex
	m  map[string]dashSeatCached
}

type dashSeatCached struct {
	key  string
	at   time.Time
	item polecatInventoryItem
}

func newDashSeatCache() *dashSeatCache {
	return &dashSeatCache{ttl: 5 * time.Minute, now: time.Now, refusals: &beads.SQLRefusalMemory{}, m: map[string]dashSeatCached{}}
}

// openBeads opens a rig's bead store through the cache's refusal memory, so
// every poll's store shares one memory (gt-pcrz0u).
func (c *dashSeatCache) openBeads(rigPath string) *beads.Beads {
	return c.refusals.Open(rigPath, c.storeOpts...)
}

func (c *dashSeatCache) get(id, key string) (polecatInventoryItem, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[id]
	if !ok || e.key != key || c.now().Sub(e.at) >= c.ttl {
		return polecatInventoryItem{}, false
	}
	return e.item, true
}

func (c *dashSeatCache) put(id, key string, item polecatInventoryItem) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m[id] = dashSeatCached{key: key, at: c.now(), item: item}
}

// dashHookTime is when the seat's held bead went out: the clock the panel's Age
// and the overrun guard share. It is the bead's dispatch (gt-tzbtf), dated with
// the submission the bead's last READY TO LAND block records when that
// submission ended the run the dispatch began: a rework slung after a landing
// rejection is dated from its re-sling, not from the dispatch it was submitted
// on, and shows the same age the guard judges it by (gt-chd44). A bead the
// event log does not date falls back to agentUpdated, the seat's agent bead.
// The clock is the one dispatches.Starts read for this poll, so an unreadable
// log has already failed the poll. A seat the guard restarted on the run is
// dated from the restart the guard adopted for it (daemon.OverrunRestartClock),
// the same clock the guard stops it on (gt-y9lkx).
func dashHookTime(townRoot string, agentUpdated time.Time, bead *beads.Issue, dispatched map[string]time.Time, dispatches *events.DispatchReader) time.Time {
	at, ok := dispatched[bead.ID]
	if sub := land.ReadyBlockTime(bead.Notes); !sub.IsZero() {
		at, ok = dispatches.StartSince(bead.ID, sub)
	}
	if ok {
		return daemon.OverrunRestartClock(townRoot, bead.ID, at)
	}
	return agentUpdated
}

// dashSeats classifies every polecat the town has with the same inventory and
// environment gt polecat list uses, so the dashboard and the CLI agree on what
// a polecat is doing. (The capacity accounting's counts-only environment
// reports a parked or finished polecat as stalled, which is right for counting
// seats and wrong for describing them.) Sessions are the tmux names read once
// by the caller, plus the sandbox registry's, which the host tmux cannot see
// (gt-43k7c). A rig whose beads cannot be read is an error, not a rig of
// idle polecats: a store that is down must not read as a quiet town. kept is
// the seats the daemon keeps for the jev_rules battery, by rig/name, read by
// dashKeptSeats; a seat in it carries its submitted time (gt-ddg96x).
func dashSeats(townRoot string, sessionNames []string, sessionsKnown bool, cache *dashSeatCache, dispatches *events.DispatchReader, lister sessionLister, kept map[string]time.Time) ([]dashSeat, error) {
	return dashSeatsWith(townRoot, sessionNames, sessionsKnown, cache, dispatches, lister, kept, cache.openBeads)
}

// dashSeatsWith is dashSeats with the rig's bead store injected, the seam a
// test answers the store's reads through: the unit tier starts no bd
// (docs/testing.md, "The rules"). dashSeats passes the cache's store. The
// caller-injected lister is the same seam for sessions.
func dashSeatsWith(townRoot string, sessionNames []string, sessionsKnown bool, cache *dashSeatCache, dispatches *events.DispatchReader, lister sessionLister, kept map[string]time.Time, openBeads func(rigPath string) *beads.Beads) ([]dashSeat, error) {
	rigs, err := knownRigNames(townRoot)
	if err != nil {
		return nil, err
	}
	// The dispatch clock the overrun guard judges, kept by the panel's reader
	// across polls: an unreadable events log is an error, not a town where no
	// bead was ever dispatched, so the seats read as unavailable rather than as
	// young. It is read before the session and sandbox probes, so a town whose
	// clock cannot be read costs no live read.
	dispatched, err := dispatches.Starts()
	if err != nil {
		return nil, err
	}
	reg := townRegistry()
	// The lister proves which seats have a live session. The agent a row names
	// is read from the seat's intent record (see polecatSeatAgent), not from
	// the session environment.
	host := newPolecatSessionSetFromNames(reg, lister, sessionNames)
	sessions := dashSeatSessions(host, reg, session.ListSandboxSessions(townRoot), sandboxSeatDeathsFor(townRoot))
	sandboxAgents, sandboxErr := dashSandboxSeatAgents(townRoot)
	spawnWindow := polecatSpawnGraceWindow(townRoot)
	seatRead := cache.seatRead
	if seatRead == nil {
		seatRead = townSeatAgentFields
	}
	clockRead := cache.clockRead
	if clockRead == nil {
		clockRead = func(townRoot, rig, name string) (intent.Record, error) {
			return intent.Read(townRoot, polecatIntentSeat(rig, name))
		}
	}
	// The grace and the cache's ttl share one clock, so a test injects both.
	now := cache.now()
	var seats []dashSeat
	for _, rig := range rigs {
		rigPath := filepath.Join(townRoot, rig)
		rigParked := IsRigParked(townRoot, rig)
		names, err := listPolecatDirectoryNames(rigPath)
		if err != nil {
			return nil, err
		}
		if len(names) == 0 {
			continue
		}
		rigBeads := openBeads(rigPath)
		agents, err := beads.ListAgentBeads(rigBeads)
		if err != nil {
			return nil, err
		}
		prefix := beads.GetPrefixForRig(townRoot, rig)
		agentBeadID := func(name string) string { return beads.PolecatBeadIDWithPrefix(prefix, rig, name) }
		// One read per seat, from its intent record with nil bead fields, feeds
		// the hook map and the row: the agent bead dates the row but answers no
		// seat field. A failed read keeps no fields and its error goes to the
		// row. The record is held in the seat-input carrier so this file names
		// no agent-field type.
		fieldsBySeat := make(map[string]polecatSeat, len(names))
		seatErrs := make(map[string]error)
		hooks := make(map[string]string, len(names))
		for _, name := range names {
			fields, err := seatRead(townRoot, rig, name, nil)
			if err != nil {
				seatErrs[name] = err
				continue
			}
			fieldsBySeat[name] = polecatSeat{fields: fields}
			if fields != nil {
				if hook := strings.TrimSpace(fields.HookBead); hook != "" {
					hooks[name] = hook
				}
			}
		}
		active, err := listActivePolecatWorkByName(rigBeads, rig, hooks)
		if err != nil {
			return nil, err
		}
		// The merge-request index is one query per rig, and only a polecat
		// that must be re-classified needs it.
		var mrIndex polecatMRIndex
		mrLoaded := false
		for _, name := range names {
			agentBead := agents[agentBeadID(name)]
			_, running := sessions.session(rig, name)
			activeID := ""
			if active[name] != nil {
				activeID = active[name].ID
			}
			// The agent bead's last write is the dispatch time's fallback when
			// the events log holds no dispatch for the bead (gt-tzbtf). The
			// grace and the cache key take the seat's record clock instead: its
			// sling, else its last write, else the bead's last write for a
			// silent record; an unreadable record gives no grace.
			beadUpdated := polecat.AgentBeadUpdatedAt(agentBead)
			clock := beadUpdated
			if rec, recErr := clockRead(townRoot, rig, name); recErr != nil {
				clock = time.Time{}
			} else if !rec.SlungAt.IsZero() {
				clock = rec.SlungAt
			} else if !rec.UpdatedAt.IsZero() {
				clock = rec.UpdatedAt
			}
			var hookedAt time.Time
			if activeID != "" {
				hookedAt = dashHookTime(townRoot, beadUpdated, active[name], dispatched, dispatches)
			}
			// One record feeds both the key and the row, so a field changing
			// without the record's clock still rebuilds the row.
			fields, seatErr := fieldsBySeat[name].fields, seatErrs[name]
			key := dashSeatKey(clock, now, spawnWindow, activeID, running, fields)
			id := rig + "/" + name
			// A classification made without a session list is not the polecat's:
			// it is neither read from nor written to the cache. A record read
			// that failed is not cached either, so the next poll asks again.
			item, ok := polecatInventoryItem{}, false
			if sessionsKnown && seatErr == nil {
				item, ok = cache.get(id, key)
			}
			if !ok {
				if !mrLoaded {
					mrIndex, _ = loadPolecatMRIndex(rigBeads, rig)
					mrLoaded = true
				}
				env := polecatListInventoryEnv(rigPath, rig, name, mrIndex, polecatActiveMRReader{index: mrIndex, bd: rigBeads},
					polecatSpawnFacts{UpdatedAt: clock, Grace: spawnWindow, Now: now})
				if seatErr != nil {
					item = buildPolecatInventoryItemFromEvidence(rig, name, fields, polecatActiveWorkLookupError(seatErr), sessions, env)
				} else {
					item = buildPolecatInventoryItem(rig, name, fields, active[name], sessions, env)
				}
				if sessionsKnown && seatErr == nil {
					cache.put(id, key, item)
				}
			}
			// The agent is read from the seat's intent record on every poll and
			// never taken from the cache, so a model switch shows as soon as
			// the new sling records it. The read fails soft to an empty agent,
			// which the row already renders as a dash.
			item.Agent = polecatSeatAgent(townRoot, rig, name)
			sandbox := dashSandboxStatus(sandboxAgents, sandboxErr, item.Agent, func() bool { return dashSandboxSampled(townRoot, rig, name) })
			var keptAt *time.Time
			if at, ok := kept[id]; ok {
				keptAt = &at
			}
			seats = append(seats, dashSeat{Rig: rig, Name: name, Session: session.PolecatSessionName(reg.PrefixForRig(rig), name), RigParked: rigParked, Item: item, Issue: active[name], HookedAt: hookedAt, Sandbox: sandbox, Kept: keptAt})
		}
	}
	return seats, nil
}

// dashKeptSeats is the seats the daemon keeps for the jev_rules battery, by
// rig/name, each at the submitted time its record holds (gt-ddg96x). The record
// is the daemon's own fact that it is keeping the seat, so the dashboard reads
// it rather than guessing from git. A record that cannot be read, or a store
// that cannot be listed, is an error: a seat whose record is unread would read
// as the recovery it is kept from, and the caller must not decide on that.
func dashKeptSeats(townRoot string) (map[string]time.Time, error) {
	seats, bad, err := daemon.PendingSandboxSeatEnds(townRoot)
	if err != nil {
		return nil, err
	}
	if len(bad) > 0 {
		return nil, fmt.Errorf("%d sandbox seat-end record(s) cannot be read, so the seats they keep cannot be told apart: %s", len(bad), strings.Join(bad, ", "))
	}
	kept := make(map[string]time.Time, len(seats))
	for _, s := range seats {
		kept[s.Rig+"/"+s.Name] = s.Submitted
	}
	return kept, nil
}

// dashSeatSessions is the live-session set the polecat table classifies seats
// with: the host tmux's sessions plus the sandbox registry's, minus the seats
// the patrol has recorded dead. gt polecat list counts the registry's
// sessions, and the host listing cannot see a session inside a sandbox, so a
// set built from the host names alone reads every live sandbox seat as
// sessionless (gt-43k7c).
//
// The registry's entries carry liveness alone — no agent, no creation time — so
// a poll costs no exec into a sandbox. The seat's agent comes from its intent
// record (see polecatSeatAgent), so a sandboxed seat names the one its sling
// recorded.
func dashSeatSessions(host polecatSessionSet, reg *session.PrefixRegistry, sandboxNames []string, dead sandboxSeatDeadFunc) polecatSessionSet {
	sessions := make(polecatSessionSet, len(host)+len(sandboxNames))
	for key, entry := range host {
		sessions[key] = entry
	}
	for key, entry := range newPolecatSessionSet(reg, sandboxNames) {
		if _, ok := sessions[key]; !ok {
			sessions[key] = entry
		}
	}
	if dead == nil {
		return sessions
	}
	for key, entry := range sessions {
		rigName, polecatName, ok := strings.Cut(key, polecatSessionKeySep)
		if ok && dead(entry.Name, rigName, polecatName) {
			delete(sessions, key)
		}
	}
	return sessions
}

// dashSandboxSeatAgents names the agents whose seats run in a sandbox, from the
// town's seat settings — the read the inventory's sandbox git probe makes. When
// the settings cannot be read it returns the error, and the caller marks every
// seat's sandbox status unknown rather than deriving a state from a failed read.
func dashSandboxSeatAgents(townRoot string) (map[string]bool, error) {
	ts, err := config.LoadOrCreateTownSettings(config.TownSettingsPath(townRoot))
	if err != nil {
		return nil, err
	}
	seats, err := config.Seats(ts, nil)
	if err != nil {
		return nil, err
	}
	agents := map[string]bool{}
	for _, seat := range seats {
		if seat.Backend == config.BackendOpenShell {
			agents[seat.Agent] = true
		}
	}
	return agents, nil
}

// dashSandboxStatus is a seat's sandbox standing from the town's seat settings:
// unknown when they could not be read, a sandbox seat (sampled or not) when its
// agent is one, otherwise a host seat. sampled is asked only for a sandbox seat.
func dashSandboxStatus(agents map[string]bool, agentsErr error, agent string, sampled func() bool) dashSandboxSeat {
	st := dashSandboxSeat{Unknown: agentsErr != nil}
	if agents[agent] {
		st.Seat, st.Sampled = true, sampled()
	}
	return st
}

// dashSandboxSampled reports whether the patrol has recorded a liveness sample
// for a sandbox seat. A missing record is "no sample yet" (the intent reader
// returns an empty record for it), and until a sample exists a session the host
// cannot see is not yet a stall. A record that exists but cannot be read counts
// as sampled: the seat must not read as starting forever on a bad file.
func dashSandboxSampled(townRoot, rigName, polecatName string) bool {
	rec, err := intent.Read(townRoot, polecatIntentSeat(rigName, polecatName))
	if err != nil {
		return true
	}
	return rec.Progress != nil
}

// dashSessions is the tmux sessions' last activity, and whether the read
// worked. A town with no tmux server is a working read of no sessions; only a
// failed read is not known.
func dashSessions() (map[string]time.Time, bool) {
	m, err := tmux.NewTmux().ListWindowActivity()
	if err != nil {
		return nil, false
	}
	return m, true
}
