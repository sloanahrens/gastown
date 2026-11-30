package cmd

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/steveyegge/gastown/internal/agentpause"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/daemon"
	"github.com/steveyegge/gastown/internal/deadseats"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/seatfacts"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/supervisor"
	"github.com/steveyegge/gastown/internal/tmux"
)

// The town's polecat-seat picture: which seats a spawn could take. The spec
// dispatcher's roster and the pool's own admission read the same helpers, so
// a seat one process calls taken is taken in the other. It lived in
// daemon_dispatch.go until the idle-seat dispatch check was deleted
// (gt-rwp7z.3); the picture itself outlives the patrol.

// sandboxDeadSamples is the patrol's configured dead-sample threshold: the
// number of consecutive dead samples its intent record has to reach before the
// patrol acts on it. The roster's dead-seat read confirms at the same count, so
// a seat the patrol is still waiting on stays live here (gt-4rxdi). An
// unreadable block reads as the compiled default, which is the count the patrol
// itself falls back to.
func sandboxDeadSamples(townRoot string) int {
	cfg, err := daemon.ReadPatrolConfig(townRoot)
	if err != nil {
		return deadseats.DefaultSamples
	}
	return daemon.PatrolScanDeadSamples(cfg)
}

// poolSeatSessions lists the seats the pool counts as taken: the live polecat
// sessions, the seats whose session is gone while their bead is still hooked
// (gt-tldj4), the in-flight seat claims a sling writes before its session
// exists (gt-t8q5), and the seats mid-landing (gt-thy6r).
//
// All of them belong in the count. The pool's own admission path counts sessions
// and claims (choosePoolAgent), so a picture taken from live sessions alone can
// name a seat free that the very next sling refuses (gt-59o9). A crashed seat
// waiting for its supervised restart is the same lie one step earlier: its
// session is gone but the polecat is coming back within minutes, so dropping
// the seat lets the restart itself push the town past its cap (gt-tldj4). A
// seat mid-landing is the lie one stage later: the polecat that ran `gt done`
// has no session and has dropped its claim, so an accounting that read live
// sessions alone would sling a second bead into a pool class that was still
// occupied (gt-2z8k1). The seat is not free until the landing worker records
// the result.
//
// A seat can appear in more than one source at once — the seconds between
// `gt done` writing its Submitted record and the session exiting leave it live
// and mid-landing together (gt-xmcyk). Each source skips the seats an earlier
// one already named, so a seat is one seat however many of them describe it.
func poolSeatSessions(t sessionLister, townRoot string, pool *config.PolecatPool) ([]poolSession, error) {
	return poolSeatSessionsWith(t, townRoot, poolDispositionFor(townRoot), poolSeatWorkFor(townRoot), pool)
}

// poolSeatSessionsWith is poolSeatSessions with the town's reads explicit: the
// per-seat polecat-state read (listPolecatSessions' disposition) and the
// batched work-bead read the landing seats are confirmed with. A caller with
// no town to read (a test) passes nil for both of them.
func poolSeatSessionsWith(t sessionLister, townRoot string, disposition polecatDispositionFunc, work poolSeatWorkFunc, pool *config.PolecatPool) ([]poolSession, error) {
	sessions, _, err := poolSeatSessionsProbedWith(t, townRoot, disposition, work, pool)
	return sessions, err
}

// poolSeatSessionsProbedWith is poolSeatSessionsWith with the number of seats
// its dead-hooked walk ran the full state read (the worktree probe) for. The
// roster logs it, so a tick that stopped probing worktrees no seat holds shows
// it next to the tick's timing (gt-gg9hv.73).
func poolSeatSessionsProbedWith(t sessionLister, townRoot string, disposition polecatDispositionFunc, work poolSeatWorkFunc, pool *config.PolecatPool) ([]poolSession, int, error) {
	sessions, probed, err := poolOccupiedSessionsProbed(t, townRoot, disposition, work, pool, time.Now, sandboxSeatDeathsFor(townRoot))
	if err != nil {
		return nil, probed, err
	}
	claims, err := poolSeatClaimSessions(townRoot, "")
	if err != nil {
		// A claim set that cannot be read is not an empty claim set: reading it
		// as one is what makes the picture lie (gt-t8q5).
		return nil, probed, err
	}
	// A sling's claim and the seat its spawn already hooks are one seat
	// (gt-il6mm7): withSeatClaims leaves out the claim a seat covers.
	return withSeatClaims(sessions, claims), probed, nil
}

// poolOccupiedSessions lists the seats the pool already holds: the live polecat
// sessions, the seats whose session is gone while their bead is still hooked
// (gt-tldj4), and the seats mid-landing (gt-thy6r). It is the one occupancy
// source the pool's own admission decision (poolRouter.route) and the spec
// dispatcher's roster both read, so a seat one counts as taken is taken in the
// other — admission that counted live sessions alone admits past the cap while
// a seat is mid-landing (gt-3o7zk), and a crashed polecat waiting for its
// supervised restart would let a restart push the town over the cap (gt-tldj4).
//
// The seat claims are deliberately not folded in here: route decides from the
// claims it reads under the seat-decision lock (poolSeatLedger.begin), and
// poolSeatSessionsWith appends the reader's own view of them
// (poolSeatClaimSessions). Counting a claim here as well would fill two seats
// with one.
//
// A failure carries which read failed (poolOccupancyError), so a caller can
// keep its own words for a lister it cannot talk to without parsing the error.
//
// deadSandbox is the liveness read a live session is dropped by (gt-tj446): a
// sandbox seat the patrol has recorded as dead is not a working seat, and the
// dead read below then counts it as held while its bead is hooked.
func poolOccupiedSessions(t sessionLister, townRoot string, disposition polecatDispositionFunc, work poolSeatWorkFunc, pool *config.PolecatPool, now func() time.Time, deadSandbox sandboxSeatDeadFunc) ([]poolSession, error) {
	sessions, _, err := poolOccupiedSessionsProbed(t, townRoot, disposition, work, pool, now, deadSandbox)
	return sessions, err
}

// poolOccupiedSessionsProbed is poolOccupiedSessions with the number of seats
// the dead-hooked walk probed returned beside the seats (gt-gg9hv.73). A failure
// before the walk reports 0, since the walk then ran for no seat; the landing
// read runs first (gt-ejojbn), so its own failure is one of those.
func poolOccupiedSessionsProbed(t sessionLister, townRoot string, disposition polecatDispositionFunc, work poolSeatWorkFunc, pool *config.PolecatPool, now func() time.Time, deadSandbox sandboxSeatDeadFunc) ([]poolSession, int, error) {
	// One record read serves both seat reads of the picture, so the seat-class
	// read and the landed read see the same answer for a seat and warn once.
	seatRecords := poolSeatRecordFor(townRoot)
	live, err := listPolecatSessionsWith(t, poolSeatAgentFrom(seatRecords, townRoot), disposition, now())
	if err != nil {
		return nil, 0, &poolOccupancyError{sessions: true, err: err}
	}
	live = withoutDeadSandboxSeats(live, deadSandbox)
	// The landing read comes first: a bead the batch does not hold is confirmed
	// through the town store, which routes it to the database it lives in. Read
	// after the dead-hooked walk, it would find the bead already in the tick's
	// ledger and never reach the town, so this order keeps the landing read's
	// own routed read (gt-ejojbn).
	landing, err := poolLandingSessions(townRoot, pool, work, live)
	if err != nil {
		return nil, 0, &poolOccupancyError{err: err}
	}
	dead, probed, err := poolDeadHookedSessions(townRoot, pool, disposition, live, now())
	if err != nil {
		return nil, probed, &poolOccupancyError{err: err}
	}
	// A sessionless seat can be read two ways — the dead walk reads its agent
	// bead, the landing read confirms its intent record against its work bead —
	// and it is one seat. The landing read owns it when it names it: it carries
	// the work bead the roster matches running slings against (gt-75fma5).
	dead = withoutSeatsNamed(dead, landing)
	occupied, err := withoutLandedSeats(townRoot, seatRecords, append(append(live, dead...), landing...))
	if err != nil {
		return nil, probed, &poolOccupancyError{err: err}
	}
	// A submitted sandbox seat runs no worker, so it holds no cap slot whether
	// or not its sandbox record exists: the cap bounds running agents
	// (gt-nmqgwt). Another dead-hooked sandbox seat that runs nothing is freed
	// only when its record read answers false with no error, since an
	// unreadable registry is not evidence the seat is free (gt-z276ne).
	if townRoot != "" {
		occupied = withoutSandboxlessSeats(occupied, poolSandboxAgentRead(townRoot, os.Stderr), poolSandboxRecordRead(townRoot))
	}
	return occupied, probed, nil
}

// poolSeatRecordFunc reads one seat's intent record for the pool's occupancy
// decision. The seat's class (poolSeatAgentFrom) and whether its submitted work
// is landed (withoutLandedSeats) share one read of it, so both answer a record
// that cannot be read the same way: the zero record and the error, with the
// failure reported once (poolSeatRecordTo). Every caller holds the seat on that
// answer: an unreadable record is not a seat known to be free.
type poolSeatRecordFunc func(rigName, polecatName string) (intent.Record, error)

// poolSeatRecordFor is the seat-record read a caller in townRoot wants, its
// warnings on stderr; nil when there is no town to read (a test), which holds
// every seat.
func poolSeatRecordFor(townRoot string) poolSeatRecordFunc {
	return poolSeatRecordTo(townRoot, os.Stderr)
}

// poolSeatRecordTo is poolSeatRecordFor with the writer its warning goes to.
// The warning names the seat and says it is held, which is what both users of
// this read do with the failure. It is written once per read: a reader serves
// one occupancy read, so a bad record warns once per read rather than once per
// session, and a picture that reads the same seat for its class and for its
// landing warns once (gt-5h87d7).
func poolSeatRecordTo(townRoot string, warnOut io.Writer) poolSeatRecordFunc {
	if townRoot == "" {
		return nil
	}
	warn := &onceWriter{w: warnOut}
	return func(rigName, polecatName string) (intent.Record, error) {
		rec, err := intent.Read(townRoot, polecatIntentSeat(rigName, polecatName))
		if err != nil {
			fmt.Fprintf(warn, "warning: %s/%s's seat record cannot be read, holding its seat: %v\n",
				rigName, polecatName, err)
			return intent.Record{}, err
		}
		return rec, nil
	}
}

// poolSeatRecord reads one seat's record through a reader that may be nil: a
// caller with no town to read has no record, which holds the seat.
func poolSeatRecord(read poolSeatRecordFunc, rigName, polecatName string) (intent.Record, error) {
	if read == nil {
		return intent.Record{}, errors.New("no town to read the seat's record from")
	}
	return read(rigName, polecatName)
}

// withoutLandedSeats drops the polecat seats whose submitted work is recorded
// as landed (gt-jhz3t0). Every occupancy source — a live session, a dead hook,
// a seat mid-landing — passes through this one filter, so a landed seat is free
// whichever of them named it. A landing seat is already decided by
// poolLandingSessions and is kept as it is. A seat that names no polecat holds
// nothing this check reads, and is kept.
//
// The record is read through read, the same reader the seat-class read uses
// (poolSeatAgentFrom), so the two cannot disagree about a record that cannot be
// read: the seat is not known to be landed, so it is kept and counts, and the
// read has already reported the failure once (poolSeatRecordTo) rather than
// holding the seat silently. A landing log that cannot be read is an error, as
// it is for a seat mid-landing.
func withoutLandedSeats(townRoot string, read poolSeatRecordFunc, sessions []poolSession) ([]poolSession, error) {
	out := make([]poolSession, 0, len(sessions))
	for _, s := range sessions {
		if s.landing || s.rig == "" || s.polecat == "" {
			out = append(out, s)
			continue
		}
		if s.agentWorking {
			// A stale landed record does not free a seat the agent bead says is
			// working: the list reads it as WORKING too (gt-v5n2be).
			out = append(out, s)
			continue
		}
		rec, err := poolSeatRecord(read, s.rig, s.polecat)
		if err != nil {
			out = append(out, s)
			continue
		}
		landed, err := polecat.SubmissionLanded(townRoot, s.rig, rec)
		if err != nil {
			return nil, fmt.Errorf("reading the landing record of %s/%s: %w", s.rig, s.polecat, err)
		}
		if !landed {
			out = append(out, s)
		}
	}
	return out, nil
}

// withoutSeatsNamed drops the seats named by named, so a seat two reads
// describe is one seat. A seat that names no polecat holds nothing to match.
func withoutSeatsNamed(seats, named []poolSession) []poolSession {
	if len(named) == 0 {
		return seats
	}
	keys := liveSeatKeys(named)
	out := seats[:0:0]
	for _, s := range seats {
		if s.rig != "" && s.polecat != "" && keys[s.rig+"/"+s.polecat] {
			continue
		}
		out = append(out, s)
	}
	return out
}

// liveSeatKeys names the seats a live session already accounts for, keyed
// "rig/polecat". The seat sources that enumerate seats another way (the dead
// and the landing reads) skip these, so a seat stays one seat. A session that
// names no seat — a witness, refinery or crew session, or a claim, which
// carries no GT_ROLE — contributes nothing: it holds no pool seat.
func liveSeatKeys(live []poolSession) map[string]bool {
	seats := make(map[string]bool, len(live))
	for _, s := range live {
		if s.rig != "" && s.polecat != "" {
			seats[s.rig+"/"+s.polecat] = true
		}
	}
	return seats
}

// poolSeatBatch answers the seat reads of one tick from one batched read per
// rig: the rig's assigned work, which also answers the agent beads it carries
// (gt-u8rbh, gt-4efmk). The per-seat read spends two bd calls on every polecat
// directory, idle ones included. A polecat the batch did not answer, or a rig
// whose batch failed, is read per seat through the rig's own store, so a
// failure costs calls and never changes a seat's count. It holds what it read:
// build one per tick.
//
// A bead is answered from the batch only in a form the seat read can use whole:
// an agent bead is complete (listedAgentBeadComplete) or read live by id, and an
// id two rigs' lists carry is answered in a fixed order (heldIssue).
//
// A rig is read the first time one of its seats is asked about, unless readRigs
// reads it first: the roster calls that with the rigs its seat read will ask
// about, so the tick pays their bd calls at once instead of one rig after
// another (gt-0mzpm). Rigs are independent — each reads its own directory and
// its own store — so the reads run on separate goroutines. rigSlot makes each
// rig's slot under mu, and the rig's read fills that slot once and closes its
// ready channel; a batch handed out before its read has finished is not yet in
// the snapshot, so heldIssue never looks at one mid-read.
type poolSeatBatch struct {
	townRoot string
	store    func(rigName string) beads.Client
	show     func(bd beads.Client, id string) (*beads.Issue, error)
	// bound is how many rigs readRigs reads at once; zero is poolSeatRigReads.
	bound int
	// shadow is where the dead-hooked read's shadow lines go; nil is os.Stderr,
	// the stream the seat-record warning writes.
	shadow io.Writer

	mu   sync.Mutex
	rigs map[string]*rigSeatBatch
	// shadowed is the seats whose hook the shadow window has compared, so one
	// seat logs at most once per batch — one occupancy read.
	shadowed map[string]bool
}

// poolSeatRigReads is how many rigs the roster reads at once. Dolt answers
// every one of them, so the fan-out is a bound on load as much as a width: four
// reads overlap the roster's bd calls without asking a busy Dolt for more
// (gt-0mzpm). Lower it if the phase does not fall by a third.
const poolSeatRigReads = 4

// rigSeatBatch is one rig's reads. store is the rig's client, which the
// per-seat fallback reads too. assigned and held come from the rig's work list,
// and are nil when that read failed; agents is nil when no agent bead was
// answered. A rig whose work list failed falls back to the per-seat reads: its
// agent beads cost one batch and its assignments one live read each. held holds
// the work beads by id — those the list returned, plus the hook and source-issue
// beads a later batch added — and an id it does not hold is read live, as the
// per-seat read does.
type rigSeatBatch struct {
	store beads.Client
	// once runs the rig's read, so the fan-out and a seat's lazy read of the
	// same rig share one store and one read rather than racing two.
	once sync.Once
	// ready is closed when the read has finished. heldIssue searches a rig only
	// after this, so it never reads a batch a read is still filling.
	ready chan struct{}
	// err is the read's failure to list the rig's polecat directories, which
	// leaves the batches empty and readRigs reports. Every other failed read
	// keeps its per-seat fallback instead (read).
	err      error
	asked    map[string]bool         // agent bead ids the batch answered (found or not)
	agents   map[string]*beads.Issue // the agent beads that exist among them
	parsed   map[string]parsedAgent  // each agent bead's parse, once, by id
	assigned map[string]*beads.Issue // assignee -> the issue GetAssignedIssue picks
	held     map[string]*beads.Issue // work, hook and source-issue beads, by id

	// seatMu guards seats, the bead half disposition read for each seat. A later
	// ask about the same seat continues from it rather than reading the same
	// beads again for the seat the dead-hooked walk then probes (gt-gg9hv.73).
	seatMu sync.Mutex
	seats  map[string]poolSeatBeadRead
}

// parsedAgent is one batched agent bead's parse: what a live read of the bead
// would have returned. The batch parses each bead once and answers both the
// references it follows (readSourceIssues) and the seat read itself (agentBead)
// from that parse.
type parsedAgent struct {
	fields *beads.AgentFields
	err    error
}

// assignedStatuses are the statuses GetAssignedIssue considers, most preferred
// first. The batch asks bd for all three in one comma-separated list.
var assignedStatuses = []string{string(beads.StatusOpen), string(beads.StatusInProgress), beads.StatusHooked}

// newPoolSeatBatch builds the batch over the stores store returns, and show,
// the by-id read the hook reference follows.
func newPoolSeatBatch(townRoot string, store func(rigName string) beads.Client, show func(bd beads.Client, id string) (*beads.Issue, error)) *poolSeatBatch {
	return &poolSeatBatch{townRoot: townRoot, store: store, show: show, bound: poolSeatRigReads, rigs: map[string]*rigSeatBatch{}}
}

// seatReads is the polecat's seat reads this batch answers for rigName: the
// rig's batched agent beads, assigned work and held beads, with the per-seat
// read behind them for whatever the batch did not answer.
func (b *poolSeatBatch) seatReads(rigName string) poolSeatReads {
	rb := b.rig(rigName)
	reads := poolSeatReads{
		agentBead: func(_ beads.Client, id string) (*beads.Issue, *beads.AgentFields, error) {
			return beads.GetAgentBead(rb.store, id)
		},
		assigned: func(_ assignedIssueLookup, rig, name string) polecatActiveWorkEvidence {
			return poolAssignedWorkEvidence(rb.store, rig, name)
		},
		show: func(_ beads.Client, id string) (*beads.Issue, error) { return b.show(rb.store, id) },
	}
	if rb.agents != nil {
		reads.agentBead = rb.agentBead(reads.agentBead)
	}
	if rb.assigned != nil {
		reads.assigned = func(_ assignedIssueLookup, rig, name string) polecatActiveWorkEvidence {
			return assessPolecatAssignedIssueWork(rb.assigned[rig+"/polecats/"+name])
		}
	}
	reads.show = func(_ beads.Client, id string) (*beads.Issue, error) {
		if issue, ok := rb.held[id]; ok {
			return issue, nil
		}
		return b.show(rb.store, id)
	}
	return reads
}

// disposition is the polecatDispositionFunc the batch answers. The seat read it
// makes is kept in the cache, so the same batch asks the beads about a seat
// once: a seat already in the cache answers from that read rather than a second
// one (gt-ac14z9). A seat whose intent record names a different work bead is read
// once more with that bead in place of the agent bead's hook; the batch's lists
// still answer the agent bead and its assigned work, and the chosen bead is read
// by id from the batch's held beads or the rig's store (gt-ejojbn).
//
// Both branches hold the seat's bead read in hand, so a comparison of the
// seat's hook needs no second read of the beads: each logs the seat's shadow
// line before it returns, and shadowSeatHook logs a seat once per batch, so the
// evidence P1.7 reads comes from this call alone.
func (b *poolSeatBatch) disposition(rigName, polecatName string) (poolSeatState, error) {
	rb := b.rig(rigName)
	reads := b.seatReads(rigName)
	rb.seatMu.Lock()
	seat, ok := rb.seats[polecatName]
	rb.seatMu.Unlock()
	if ok {
		b.shadowSeatHook(rigName, polecatName, seat.hookBead)
		return poolPolecatSeatStateFromBeadRead(b.townRoot, rigName, polecatName, reads, rb.store, seat)
	}
	seat, bd, err := poolReadSeatBeads(b.townRoot, rigName, polecatName, reads)
	if err != nil {
		return poolSeatState{}, err
	}
	// The window compares the agent bead's own hook with the record, so it reads
	// the seat before the record's work bead replaces that hook.
	b.shadowSeatHook(rigName, polecatName, seat.hookBead)
	seat, bd, err = b.seatWorkBeadRead(rigName, polecatName, reads, seat, bd)
	if err != nil {
		return poolSeatState{}, err
	}
	rb.seatMu.Lock()
	if rb.seats == nil {
		rb.seats = make(map[string]poolSeatBeadRead)
	}
	rb.seats[polecatName] = seat
	rb.seatMu.Unlock()
	return poolPolecatSeatStateFromBeadRead(b.townRoot, rigName, polecatName, reads, bd, seat)
}

// seatWorkBeadRead re-reads the seat with the work bead its intent record names
// in place of the agent bead's hook_bead, so the count holds a sessionless seat
// on the record's work_bead (gt-ejojbn). poolSeatWorkBead makes the choice
// (gt-lsrs78); when it answers no bead the count keeps the agent bead's hook,
// since the record's work_bead is written only at submission and an empty one
// never means the seat holds no work (ruled 11-30). The record is a file, so the
// bead it names is checked for a bead id's shape before it is read as one; a
// value that is not is refused as an unreadable record, which holds the seat. A
// record that cannot be read is an error, so the read fails closed instead of
// settling on the bead's hook; a town with no root has no record and keeps the
// bead's answer.
func (b *poolSeatBatch) seatWorkBeadRead(rigName, polecatName string, reads poolSeatReads, seat poolSeatBeadRead, bd beads.Client) (poolSeatBeadRead, beads.Client, error) {
	if b.townRoot == "" {
		return seat, bd, nil
	}
	facts, readErr := seatfacts.Read(b.townRoot, polecatIntentSeat(rigName, polecatName))
	workBead, err := poolSeatWorkBead(facts, readErr, seat.hookBead)
	if err != nil {
		return poolSeatBeadRead{}, bd, err
	}
	if facts.WorkBead != "" && !beads.IsValidBeadID(facts.WorkBead) {
		return poolSeatBeadRead{}, bd, fmt.Errorf("intent record for %s/%s names work bead %q, not a bead id", rigName, polecatName, facts.WorkBead)
	}
	if workBead == "" {
		workBead = seat.hookBead
	}
	if workBead == seat.hookBead {
		return seat, bd, nil
	}
	reads.agentBead = hookBeadAs(reads.agentBead, workBead)
	return poolReadSeatBeads(b.townRoot, rigName, polecatName, reads)
}

// hookBeadAs answers the agent bead read with hook_bead set to hook, so the seat
// read folds the chosen work bead exactly as it folds the bead's own hook. The
// fields are copied: the batch answers the parsed bead itself, and another seat
// reads the same parse.
func hookBeadAs(read func(bd beads.Client, id string) (*beads.Issue, *beads.AgentFields, error), hook string) func(bd beads.Client, id string) (*beads.Issue, *beads.AgentFields, error) {
	return func(bd beads.Client, id string) (*beads.Issue, *beads.AgentFields, error) {
		issue, fields, err := read(bd, id)
		if err != nil || fields == nil {
			return issue, fields, err
		}
		chosen := *fields
		chosen.HookBead = hook
		return issue, &chosen, nil
	}
}

// shadowSeatHook logs where a sessionless seat's intent record and its agent
// bead name different work beads, as `agentbead_shadow: <rig>/<name> hook
// intent=<v> bead=<v>`. The count reads the record's work_bead since gt-ejojbn;
// the line is kept as the window's evidence until its own bead removes the
// logging. The batch logs a seat at most once however often it is asked about
// it, so the window reads as a set of disagreeing seats rather than a tally of
// reads.
//
// A record that cannot be read is logged rather than skipped: the seat's two
// sources could not be compared, which is not the same as agreeing. A record
// that does not exist is not compared at all: Read answers it as the zero
// facts, and an empty work_bead is not a value a missing file states.
func (b *poolSeatBatch) shadowSeatHook(rigName, polecatName, beadHook string) {
	if b.townRoot == "" {
		return // no town, no record to read against
	}
	key := rigName + "/" + polecatName
	b.mu.Lock()
	if b.shadowed == nil {
		b.shadowed = make(map[string]bool)
	}
	logged := b.shadowed[key]
	b.shadowed[key] = true
	b.mu.Unlock()
	if logged {
		return
	}
	facts, err := seatfacts.Read(b.townRoot, polecatIntentSeat(rigName, polecatName))
	if err != nil {
		fmt.Fprintf(b.shadowOut(), "agentbead_shadow: %s record unreadable, hook not compared: %v\n", key, err)
		return
	}
	if facts.WorkBead == beadHook {
		return
	}
	if facts.WorkBead == "" {
		// Read answers a missing record as zero facts, so only the file's
		// existence tells a record that names no work bead from no record.
		if _, statErr := os.Stat(polecatIntentSeat(rigName, polecatName).Path(b.townRoot)); errors.Is(statErr, os.ErrNotExist) {
			return
		}
	}
	fmt.Fprintf(b.shadowOut(), "agentbead_shadow: %s hook intent=%s bead=%s\n", key, facts.WorkBead, beadHook)
}

// shadowOut is where the shadow window writes: the writer a test set, or the
// stderr the seat-record warning uses.
func (b *poolSeatBatch) shadowOut() io.Writer {
	if b.shadow != nil {
		return b.shadow
	}
	return os.Stderr
}

// landingWork is the poolSeatWorkFunc the landing seats are confirmed with: the
// beads the tick's batch already holds, and one town-level ShowMultiple for the
// rest. A landing bead is live work in its rig's database, so a rig whose work
// list the tick has already read answers it with no read of its own (gt-4efmk).
// A rig the tick has not asked about yet is not searched — the landing read runs
// before every seat is asked, so which rigs are in the batch depends on the seat
// order — and its bead, like one of another database (an hq- bead slung from the
// town), is read by town, which routes it. The saving is therefore only for the
// rigs already reached; a tick that reaches none of them pays the town read, as
// before.
func (b *poolSeatBatch) landingWork(town beads.Client) poolSeatWorkFunc {
	return func(ids []string) (map[string]*beads.Issue, error) {
		out := make(map[string]*beads.Issue, len(ids))
		var rest []string
		for _, id := range ids {
			if issue, ok := b.heldIssue(id); ok {
				out[id] = issue
				continue
			}
			rest = append(rest, id)
		}
		if len(rest) == 0 {
			return out, nil
		}
		more, err := town.ShowMultiple(rest)
		if err != nil {
			// A bead that could not be read is not a bead that landed.
			return nil, err
		}
		for id, issue := range more {
			out[id] = issue
		}
		return out, nil
	}
}

// heldIssue answers a bead id from the batches made so far. One bead is one
// bead whichever rig's list carried it, so the rigs are searched in name order:
// a bead two rigs hold is answered by the same rig on every run, where a walk
// over the map would answer by whichever rig the iteration reached first. A rig
// whose read is still running is not searched: its batch is not made yet. A
// slot with no ready channel is one no read was started for, so nothing is in
// flight and its fields are read as they are.
func (b *poolSeatBatch) heldIssue(id string) (*beads.Issue, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	names := make([]string, 0, len(b.rigs))
	for name := range b.rigs {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		rb := b.rigs[name]
		if rb.ready != nil {
			select {
			case <-rb.ready:
			default:
				// The read has not finished, so this rig's batch is not made yet.
				continue
			}
		}
		if issue, ok := rb.held[id]; ok {
			return issue, true
		}
	}
	return nil, false
}

// rig reads a rig's batches the first time one of its polecats is asked about,
// or answers it from readRigs' read when that came first. The read and the
// store it reads through run once, so a rig the fan-out and a seat read both
// reach is read once.
func (b *poolSeatBatch) rig(rigName string) *rigSeatBatch {
	rb := b.rigSlot(rigName)
	rb.once.Do(func() {
		rb.store = b.store(rigName)
		rb.err = rb.read(b.townRoot, rigName)
		close(rb.ready)
	})
	return rb
}

// rigSlot is the rig's slot, made the first time it is asked for, once however
// many readers ask at once. The map is guarded by b.mu because readRigs fills it
// from several goroutines; the slot's store and batches are filled by its read,
// outside the lock, since the store call reaches the caller's own wiring.
func (b *poolSeatBatch) rigSlot(rigName string) *rigSeatBatch {
	b.mu.Lock()
	defer b.mu.Unlock()
	if rb, ok := b.rigs[rigName]; ok {
		return rb
	}
	rb := &rigSeatBatch{ready: make(chan struct{})}
	b.rigs[rigName] = rb
	return rb
}

// readRigs reads each named rig's batches concurrently, at most bound at a
// time, and returns after every one has finished. It is the roster's fan-out:
// the seat read would otherwise ask the batch about each rig in turn and pay
// that rig's bd calls there (gt-0mzpm). Call it before the seats are read; a
// rig it did not name stays lazily read by rig.
//
// A rig whose polecat directory cannot be listed is reported by the first rig
// in name order, so the roster reports what a sequential walk would have
// reached first however the concurrent reads finish; the sequential read
// reports that same error through its dead-hooked walk. A read that fails any
// other way is the per-seat fallback's business and is not an error here.
func (b *poolSeatBatch) readRigs(rigNames []string) error {
	names := make([]string, 0, len(rigNames))
	seen := make(map[string]bool, len(rigNames))
	for _, name := range rigNames {
		if name != "" && !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	sort.Strings(names)
	workers := b.bound
	if workers <= 0 {
		workers = poolSeatRigReads
	}
	if workers > len(names) {
		workers = len(names)
	}
	if workers > 1 {
		sem := make(chan struct{}, workers)
		var wg sync.WaitGroup
		for _, name := range names {
			wg.Add(1)
			sem <- struct{}{}
			go func(rigName string) {
				defer wg.Done()
				defer func() { <-sem }()
				b.rig(rigName)
			}(name)
		}
		wg.Wait()
	} else {
		for _, name := range names {
			b.rig(name)
		}
	}
	// Every read above has finished, so rig answers from the same once and
	// hands back that read's error; the first name that failed is the one a
	// sequential walk would have reported.
	for _, name := range names {
		if err := b.rig(name).err; err != nil {
			return err
		}
	}
	return nil
}

// read fills the rig's batches from its polecat directories and its store. Its
// error is the directory listing's alone: a rig whose polecats cannot be listed
// has no batch, and readRigs reports it. Every failed bd read leaves its batch
// nil instead, so the per-seat read answers that part.
func (rb *rigSeatBatch) read(townRoot, rigName string) error {
	names, err := listPolecatDirectoryNames(filepath.Join(townRoot, rigName))
	if err != nil {
		return fmt.Errorf("listing polecats in %s: %w", rigName, err)
	}
	if len(names) == 0 {
		return nil
	}
	prefix := beads.GetPrefixForRig(townRoot, rigName)
	ids := make([]string, 0, len(names))
	for _, name := range names {
		ids = append(ids, beads.PolecatBeadIDWithPrefix(prefix, rigName, name))
	}
	// The work list is made first, so the agent beads it carries cost no read
	// of their own: an agent bead is a bead like any other, filed open and
	// carrying its fields in the description the list returns.
	work, err := rb.store.List(beads.ListOptions{Status: strings.Join(assignedStatuses, ","), Priority: -1})
	if err == nil {
		rb.assigned = assignedByAssignee(work)
		rb.held = make(map[string]*beads.Issue, len(work))
		for _, issue := range work {
			rb.held[issue.ID] = issue
		}
	}
	rb.readAgents(ids)
	rb.readSourceIssues()
	return nil
}

// readAgents answers the polecats' agent beads from the work list and, for the
// beads that list does not carry — one filed closed, deferred or pinned, none
// of which an assigned-work list asks for, or one whose list record is not
// whole (listedAgentBeadComplete) — one ShowMultiple. An agent bead the batch
// asked for and did not find does not exist; one it could not ask about goes to
// the live per-seat read, so a failed read costs calls and never changes a
// seat's count.
func (rb *rigSeatBatch) readAgents(ids []string) {
	agents := make(map[string]*beads.Issue, len(ids))
	asked := make(map[string]bool, len(ids))
	var missing []string
	for _, id := range ids {
		if issue, ok := rb.held[id]; ok && listedAgentBeadComplete(issue) {
			agents[id] = issue
			asked[id] = true
			continue
		}
		missing = append(missing, id)
	}
	if len(missing) > 0 {
		if found, err := rb.store.ShowMultiple(missing); err == nil {
			for _, id := range missing {
				asked[id] = true
			}
			for id, issue := range found {
				agents[id] = issue
			}
		}
	}
	if len(asked) == 0 {
		return
	}
	rb.asked = asked
	rb.agents = agents
	rb.parsed = make(map[string]parsedAgent, len(agents))
	for id, agent := range agents {
		// The shared agent-bead read, over a store that holds this one issue,
		// so the bead is validated and parsed exactly as a live read would.
		_, fields, err := beads.GetAgentBead(heldIssueStore{Client: rb.store, issue: agent}, id)
		rb.parsed[id] = parsedAgent{fields: fields, err: err}
	}
}

// rosterAgentField is one description key the seat read takes from an agent
// bead, and whether a whole record always carries the line: always marks the
// keys beads.FormatAgentDescription writes on every agent bead, whatever their
// value ("hook_bead: null" is a line an idle agent has); the rest are written
// only when they carry a value, so their absence is not a gap.
type rosterAgentField struct {
	key    string
	always bool
}

// rosterAgentFields is the one list of description keys the seat read takes
// from an agent bead (poolPolecatSeatStateWith and readSourceIssues): the role
// and state it reads the disposition from, the hook and source-issue references
// it follows, and the cleanup, MR, branch and agent facts it feeds the
// workstate classifier. A field the seat read starts taking is added here, and
// listedAgentBeadComplete gates on the list, so there is no second list to
// drift.
var rosterAgentFields = []rosterAgentField{
	{key: "role_type", always: true},
	{key: "rig", always: true},
	{key: "agent_state", always: true},
	{key: "hook_bead", always: true},
	{key: "cleanup_status", always: true},
	{key: "active_mr", always: true},
	{key: "notification_level", always: true},
	{key: "agent"},
	{key: "branch"},
	{key: "last_source_issue"},
	{key: "mr_failed"},
	{key: "push_failed"},
}

// listedAgentBeadComplete reports whether a work-list record is one the seat
// read can answer whole: an agent bead whose id and status are set, whose
// description parses a role and a state, and which carries every line a whole
// agent description has (rosterAgentFields). A record that lost a line was
// truncated, and answering from it would read the hook, the agent or the state
// as empty and the seat as free, so readAgents asks the store for that bead by
// id instead. TestListedAgentBeadCarriesTheShowFields holds a recorded bd list
// and bd show of one bead to this: the list form is whole.
func listedAgentBeadComplete(issue *beads.Issue) bool {
	if issue == nil || !beads.IsAgentBead(issue) {
		return false
	}
	if strings.TrimSpace(issue.ID) == "" || strings.TrimSpace(issue.Status) == "" {
		return false
	}
	fields := beads.ParseAgentFields(issue.Description)
	if strings.TrimSpace(fields.RoleType) == "" || strings.TrimSpace(fields.AgentState) == "" {
		return false
	}
	present := agentDescriptionKeys(issue.Description)
	for _, field := range rosterAgentFields {
		if field.always && !present[field.key] {
			return false
		}
	}
	// The always-written lines prove the record reaches notification_level, not
	// that it reaches the end: the lines after it are written only when they
	// carry a value, so a cut there loses a value and leaves no gap. Two checks
	// stand in for the end. The last line must be a whole "key: value" line of
	// a key an agent description holds (a cut inside a line, or in anything but
	// a known line, fails it), and a seat that is live (an agent_state other than
	// idle, done or nuked) always records its agent, so a live record without
	// one lost it. A cut exactly between two optional lines of a dormant seat is
	// the one loss neither can see; the recorded list and show of one bead
	// (TestListedAgentBeadCarriesTheShowFields) are the evidence the list form
	// returns the description whole.
	if !endsOnAKnownLine(issue.Description) {
		return false
	}
	if agentStateIsLive(fields.AgentState) && !present["agent"] {
		return false
	}
	return true
}

// endsOnAKnownLine reports whether the last non-empty line of an agent
// description is a whole "key: value" line of a key the seat read knows.
func endsOnAKnownLine(description string) bool {
	lines := strings.Split(strings.TrimRight(description, " \t\r\n"), "\n")
	last := strings.TrimSpace(lines[len(lines)-1])
	key, value, ok := strings.Cut(last, ":")
	if !ok || strings.TrimSpace(value) == "" {
		return false
	}
	return knownAgentKeys()[strings.ToLower(strings.TrimSpace(key))]
}

// knownAgentKeys is every key beads.FormatAgentDescription can write, found by
// formatting a description whose every string field is set and every flag true. The list comes from
// the formatter, so a key it starts writing is known here without an edit.
var knownAgentKeys = sync.OnceValue(func() map[string]bool {
	var fields beads.AgentFields
	v := reflect.ValueOf(&fields).Elem()
	for i := 0; i < v.NumField(); i++ {
		switch f := v.Field(i); {
		case !f.CanSet():
		case f.Kind() == reflect.String:
			f.SetString("x")
		case f.Kind() == reflect.Bool:
			f.SetBool(true)
		}
	}
	return agentDescriptionKeys(beads.FormatAgentDescription("t", &fields))
})

// agentStateIsLive reports whether an agent_state names a seat that is doing or
// about to do work, one whose agent line a whole record always carries.
func agentStateIsLive(state string) bool {
	switch beads.AgentState(strings.TrimSpace(state)) {
	case beads.AgentStateIdle, beads.AgentStateDone, beads.AgentStateNuked, "":
		return false
	}
	return true
}

// agentDescriptionKeys names the keys an agent description's lines carry, in
// the lower-case form beads.ParseAgentFields reads them by.
func agentDescriptionKeys(description string) map[string]bool {
	keys := map[string]bool{}
	for _, line := range strings.Split(description, "\n") {
		key, _, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		keys[strings.ToLower(strings.TrimSpace(key))] = true
	}
	return keys
}

// readSourceIssues reads the beads the polecats' hook references and source-issue
// hints name, so the seat read answers them from the batch. The work list holds
// every live one (open, in progress or hooked), so only the rest, the closed
// ones a polecat last worked, cost a read: one batched read for them, which a
// failure leaves out so each is read live. A rig whose agent beads did not batch
// reads nothing here.
func (rb *rigSeatBatch) readSourceIssues() {
	if rb.agents == nil {
		return
	}
	if rb.held == nil {
		rb.held = map[string]*beads.Issue{}
	}
	var missing []string
	seen := map[string]bool{}
	for id := range rb.agents {
		read := rb.parsed[id]
		if read.err != nil || read.fields == nil {
			continue
		}
		// The same two references the seat read follows, named the same way, so
		// each one it reads is one the batch already holds or asks for.
		for _, ref := range []string{agentSourceIssueHint("", read.fields), strings.TrimSpace(read.fields.HookBead)} {
			if ref == "" || seen[ref] {
				continue
			}
			seen[ref] = true
			if _, ok := rb.held[ref]; !ok {
				missing = append(missing, ref)
			}
		}
	}
	if len(missing) == 0 {
		return
	}
	if issues, err := rb.store.ShowMultiple(missing); err == nil {
		for id, issue := range issues {
			rb.held[id] = issue
		}
	}
}

// assignedByAssignee keys each assignee to the issue GetAssignedIssue picks for
// it: the first of the most-preferred status.
func assignedByAssignee(work []*beads.Issue) map[string]*beads.Issue {
	out := map[string]*beads.Issue{}
	for _, status := range assignedStatuses {
		for _, issue := range work {
			if issue.Status != status || issue.Assignee == "" {
				continue
			}
			if _, taken := out[issue.Assignee]; !taken {
				out[issue.Assignee] = issue
			}
		}
	}
	return out
}

// agentBead is the agent-bead read answered from the batch. An agent bead the
// batch asked for and did not find does not exist, which beads.GetAgentBead
// reports as no bead and no error; one it did not ask for goes to live.
func (rb *rigSeatBatch) agentBead(live func(bd beads.Client, agentID string) (*beads.Issue, *beads.AgentFields, error)) func(bd beads.Client, agentID string) (*beads.Issue, *beads.AgentFields, error) {
	return func(bd beads.Client, agentID string) (*beads.Issue, *beads.AgentFields, error) {
		if !rb.asked[agentID] {
			return live(bd, agentID)
		}
		issue, ok := rb.agents[agentID]
		if !ok {
			return nil, nil, nil
		}
		// The parse the batch already made, which is what a live read of the
		// bead returns: validated and parsed the same way, once.
		read := rb.parsed[agentID]
		if read.err != nil {
			return nil, nil, read.err
		}
		return issue, read.fields, nil
	}
}

// heldIssueStore answers Show with the batched issue, so beads.GetAgentBead
// validates and parses it the way a live read does. beads has no exported
// parser for an issue already in hand.
type heldIssueStore struct {
	beads.Client
	issue *beads.Issue
}

func (s heldIssueStore) Show(string) (*beads.Issue, error) { return s.issue, nil }

// poolOwnsSeats reports whether the pool names a seat for a sessionless polecat
// to be counted on: a seat map.
func poolOwnsSeats(pool *config.PolecatPool) bool {
	return pool != nil && len(pool.Seats) > 0
}

// polecatIntentSeat is the intent-record key of a polecat seat, built through
// the same constructor the writers use (supervisor.SeatFor), so the reader of a
// seat's record names it the way the writer does.
func polecatIntentSeat(rigName, polecatName string) intent.Seat {
	return supervisor.IntentSeat(supervisor.SeatFor(rigName, constants.RolePolecat, polecatName))
}

// slungAgent is the agent a sessionless seat is counted on: the one its sling
// recorded (intent.MarkSlung), or fallback when the record names none.
//
// fallback is unrecordedSeatAgent. A seat slung before the record existed, or
// one a sling left on the role default (which the record stores as no agent at
// all), is counted on it (gt-2q283).
func slungAgent(rec intent.Record, fallback string) string {
	if agent := strings.TrimSpace(rec.Agent); agent != "" {
		return agent
	}
	return fallback
}

// poolSeatAgentFunc reads the agent a seat's record names. It is the pool's one
// read of that fact for a live seat too: a sandboxed seat's GT_AGENT cannot be
// read from the host, while the record outlives any session (gt-5h87d7). An
// error means the record cannot be read.
type poolSeatAgentFunc func(rigName, polecatName string) (string, error)

// poolSeatAgentFor is the seat-record read a caller in townRoot wants, its
// warnings on stderr; nil when there is no town to read (a test), which leaves
// every seat unrecorded.
func poolSeatAgentFor(townRoot string) poolSeatAgentFunc {
	return poolSeatAgentTo(townRoot, os.Stderr)
}

// poolSeatAgentTo is poolSeatAgentFor with the writer its warning goes to.
//
// The record is the one source for a live seat's class. A record that names no
// agent leaves the agent empty, which the roster counts as unrecorded and
// never on a class the record does not say (gt-mukgk). A record that does not
// exist is different: the seat is live, so it holds a seat the pool must
// count, and nothing in the town says which class it is. That seat is counted
// under config.UnknownSeatAgent, which fills no seat and keeps its place in
// the pool's total, rather than on no class at all, which would leave its seat
// uncounted against every cap.
//
// A record that cannot be read is returned as the error, which
// listPolecatSessionsWith counts under config.UnknownSeatAgent. It comes through
// poolSeatRecordTo, so the landed read (withoutLandedSeats) reads the same
// record through the same reader and reports its failure the same way.
func poolSeatAgentTo(townRoot string, warnOut io.Writer) poolSeatAgentFunc {
	return poolSeatAgentFrom(poolSeatRecordTo(townRoot, warnOut), townRoot)
}

// poolSeatAgentFrom is poolSeatAgentTo over a record read the caller already
// holds, so an occupancy read that asks for a seat's class and for its landing
// pays one read of its record and one warning about it.
func poolSeatAgentFrom(read poolSeatRecordFunc, townRoot string) poolSeatAgentFunc {
	if read == nil {
		return nil
	}
	return func(rigName, polecatName string) (string, error) {
		rec, err := poolSeatRecord(read, rigName, polecatName)
		if err != nil {
			return "", err
		}
		if agent := strings.TrimSpace(rec.Agent); agent != "" {
			return agent, nil
		}
		// Read answers an empty record for a file that does not exist, so a
		// live seat with no record reaches here too: its class is unknown.
		if _, statErr := os.Stat(polecatIntentSeat(rigName, polecatName).Path(townRoot)); errors.Is(statErr, os.ErrNotExist) {
			return config.UnknownSeatAgent, nil
		}
		return "", nil
	}
}

// poolSeatAgent answers one seat's agent through a reader that may be nil: a
// caller with no town to read counts the seat as unrecorded.
func poolSeatAgent(read poolSeatAgentFunc, rigName, polecatName string) (string, error) {
	if read == nil {
		return "", nil
	}
	return read(rigName, polecatName)
}

// polecatStarter is the one SessionManager verb restartPolecatOnSlungAgent
// needs, so the start paths can be tested without tmux.
type polecatStarter interface {
	Start(name string, opts polecat.SessionStartOptions) error
}

// seatBackendResolver resolves the session backend for the agent a seat is
// restarted on. Tests inject one, so the restart needs neither town settings
// nor a tmux client.
type seatBackendResolver func(agent string) (session.Backend, error)

// townSeatBackend resolves a seat's backend from the town settings the way the
// spawn path does (sessionBackendForAgent): the agent's seat in
// polecat_pool.seats picks sandbox or host, and an agent that is no seat gets
// the host's tmux. An unreadable settings file, or an openshell backend that
// cannot be built, is an error: the restart refuses rather than start a
// sandboxed seat on the host unfenced (gt-da3ea). A missing settings file reads
// as the defaults, and nothing is written.
func townSeatBackend(townRoot string, host *tmux.Tmux) seatBackendResolver {
	return func(agent string) (session.Backend, error) {
		ts, err := config.LoadOrCreateTownSettings(config.TownSettingsPath(townRoot))
		if err != nil {
			return nil, fmt.Errorf("loading town settings to pick the session backend for %q: %w", agent, err)
		}
		return sessionBackendForAgent(ts, townRoot, agent, host)
	}
}

// restartPolecatOnSlungAgent starts a polecat session on the agent the seat's
// intent record says it was slung on (intent.MarkSlung), so a seat slung on
// deepseek-flash does not come back as the polecat role default. A seat with
// no record, or a record naming no agent, starts with opts as given: the role
// default, as before. opts.Agent, when set, wins over the record.
//
// The backend follows that agent too, so a sandboxed seat never starts on host
// tmux (gt-da3ea). backendFor answers the error that refuses such a restart.
func restartPolecatOnSlungAgent(mgr polecatStarter, backendFor seatBackendResolver, townRoot, rigName, polecatName string, opts polecat.SessionStartOptions) error {
	if opts.Agent == "" && townRoot != "" {
		// An unreadable record reads as one that names no agent (Read's
		// fail-closed record carries none), so the error is not acted on.
		rec, _ := intent.Read(townRoot, polecatIntentSeat(rigName, polecatName))
		opts.Agent = slungAgent(rec, "")
	}
	// A restart with no town root has no settings to read, so no seat map
	// names a sandboxed seat: the session manager's tmux default stands.
	// With a town root every seat reads the settings, since only they say
	// whether the agent is sandboxed (townSeatBackend).
	if opts.Backend == nil && townRoot != "" {
		backend, err := backendFor(opts.Agent)
		if err != nil {
			return fmt.Errorf("resolving the session backend for %s/%s: %w", rigName, polecatName, err)
		}
		opts.Backend = backend
	}
	return mgr.Start(polecatName, opts)
}

// unrecordedSeatAgent returns, per rig, the agent a sessionless seat with no
// recorded agent is counted on. Such a seat is dead-hooked and waiting for its
// supervised restart, or mid-landing, and the restart starts it on the polecat
// role default (restartPolecatOnSlungAgent), so that is the seat it holds.
//
// A map of several seats resolves the role default the way the restart does,
// rig then town (config.ResolveRoleAgentName). PolecatPool.UnrecordedAgent
// answers config.UnknownSeatAgent there, which fills no seat and lets the
// dispatcher sling a second polecat onto the seat the restart brings back. A
// pool with no seat map, or one seat, keeps UnrecordedAgent.
//
// The role default read returns no error: config.ResolveRoleAgentName answers
// a name for unreadable settings too, as the restart resolves them, and the
// result it discards is isRoleSpecific, not an error.
//
// A role default that is no seat in the map is not a seat the restart fills
// either, so the seat is counted under config.UnknownSeatAgent as in
// PolecatPool.UnrecordedAgent: it counts toward max_total, fills no seat, and
// the tick lists it.
func unrecordedSeatAgent(townRoot string, pool *config.PolecatPool) func(rigName string) string {
	if pool == nil || len(pool.Seats) < 2 {
		agent := pool.UnrecordedAgent()
		return func(string) string { return agent }
	}
	byRig := map[string]string{}
	return func(rigName string) string {
		agent, ok := byRig[rigName]
		if !ok {
			agent, _ = config.ResolveRoleAgentName(constants.RolePolecat, townRoot, filepath.Join(townRoot, rigName))
			if _, isSeat := pool.Seats[agent]; !isSeat {
				agent = config.UnknownSeatAgent
			}
			byRig[rigName] = agent
		}
		return agent
	}
}

// poolDeadHookedSessions lists the sessionless seats whose measured read still
// counts toward capacity: a polecat that crashed with work in flight and whose
// supervised restart is due (gt-tldj4), and since gt-v5n2be any sessionless
// seat `gt polecat list` counts, which is the seat most likely to hold unsaved
// work. Such a seat keeps holding the pool's seat while it waits — the
// supervisor brings the polecat back within minutes, so dropping the seat in
// the gap is what let a restart push the town past its cap (the 4/3 on
// 2026-10-04: sapphire's session died at 18:06 with gt-rwp7z.10 still hooked,
// the roster read 2/3 at 18:07 and slung a fourth polecat, and the restart at
// 18:08 made that four).
//
// Seats are enumerated the way `gt polecat list` and the capacity snapshot
// enumerate them — the polecat directories under each rig (listPolecatDirectoryNames)
// — less the seats a live session already accounts for. The decision is the
// shared seat-state read (polecatDispositionFunc), so a seat whose bead is
// terminal, or whose work names nothing live — the bead assigned to it and the
// hook reference its agent bead carries, read the way the list path reads both
// (gt-bc9b6) — is not counted here any more than it is by a live session
// (gt-b9ud0).
//
// Every sessionless directory is read, hooked or not, so the pool counts what
// `gt polecat list` counts for it: a dead seat whose git check failed is the
// seat most likely to hold unsaved work, and handing its slot to a new session
// is the failure this walk exists to prevent (gt-v5n2be, decision A). The seat
// is freed only on a measured answer that it does not count, which is what the
// list frees it on too; a probe that fails counts the seat as occupied.
//
// The probe is the expensive half of this read and the list pays one per dead
// directory as well, so the walk runs each directory's full read at most once
// per pass. The seat's disposition is its whole read: one answer says whether
// the seat counts and which work it holds (gt-j8elkb). The agentbead_shadow
// comparison runs from that full read (gt-9h7c2n). The count returned beside
// the seats is how many ran the full read, which the roster logs.
//
// A seat whose state read fails is not proven free, so it stays counted, and
// the first such read error is returned beside the seats: a sling that counted
// the seat free on a failed read would take an occupied seat.
//
// The seat is rendered on the agent it was slung on, read from the seat's
// intent record (intent.MarkSlung) — a dead seat's tmux session is what carried
// its GT_AGENT, and the record is the copy that outlives it. A seat whose
// record names no agent keeps the seat its restart lands on
// (unrecordedSeatAgent): the pool's own seat, which is what every dead seat was
// counted on before the record existed, and the polecat role default in a map
// of several seats. A seat slung before then, or one a sling left on the role
// default, reads as it did (gt-2q283).
//
// The agent read is best-effort where the seat-state read above is not: it
// decides only which seat the polecat is counted against, never whether it
// counts, so a record that cannot be read falls back rather than failing the
// picture. The fallback is a real seat, which can only over-count it — a
// refused sling rather than an admitted one.
//
// A seat parked longer than agentpause.ParkedSeatRelease stops holding its seat:
// it comes back as a parkedStale session instead of a dead-hooked one, which the
// roster lists apart from Live and poolHeldCount does not count (gt-t7k92).
func poolDeadHookedSessions(townRoot string, pool *config.PolecatPool, disposition polecatDispositionFunc, live []poolSession, now time.Time) ([]poolSession, int, error) {
	if townRoot == "" || !poolOwnsSeats(pool) {
		return nil, 0, nil
	}
	fallback := unrecordedSeatAgent(townRoot, pool)
	liveSeats := liveSeatKeys(live)
	rigs, err := knownRigNames(townRoot)
	if err != nil {
		return nil, 0, err
	}
	var out []poolSession
	var readErr error
	probed := 0
	for _, rigName := range rigs {
		names, err := listPolecatDirectoryNames(filepath.Join(townRoot, rigName))
		if err != nil {
			return nil, probed, fmt.Errorf("listing polecats in %s: %w", rigName, err)
		}
		for _, name := range names {
			if liveSeats[rigName+"/"+name] {
				continue
			}
			// Every sessionless seat is read, through its disposition alone. A
			// seat with no disposition to read it is a seam not wired, which
			// must not pass as an empty walk. A town whose seats are all live
			// never reaches this: the walk has nothing to read them for.
			if disposition == nil {
				return nil, probed, errors.New("the dead-hooked walk needs a seat disposition")
			}
			state, err := disposition(rigName, name)
			if err != nil {
				// A seat whose state cannot be read is not proven free: it
				// stays counted, and the error goes back beside the seats.
				if readErr == nil {
					readErr = fmt.Errorf("reading the state of %s/%s: %w", rigName, name, err)
				}
				out = append(out, deadHookedSeat(townRoot, rigName, name, fallback(rigName), "", deadClassUnread, false, now))
				continue
			}
			probed++
			if !poolDeadSeatCounted(state) {
				continue
			}
			out = append(out, deadHookedSeat(townRoot, rigName, name, fallback(rigName), state.HookedBead, deadSeatClass(state), seatRunsNothing(state, nil), now))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out, probed, readErr
}

// poolDeadSeatCounted reports whether a sessionless seat holds the pool's
// seat: unless its dead read was measured and says it does not count toward
// capacity. A read that never reached a disposition (no agent bead, an early
// return) has DeadRead false, and that zero value counts the seat rather than
// freeing it.
func poolDeadSeatCounted(state poolSeatState) bool {
	return !state.DeadRead || state.DeadDisposition.CountsTowardCapacity
}

// deadClassUnread and deadClassWorking are the dead-hooked classes that are not
// a reuse status (gt-fp32o8): unread when the state read failed or never
// measured the seat, working when the disposition reads WORKING.
const (
	deadClassUnread  = "unread"
	deadClassWorking = "working"
)

// deadSeatClass is the disposition class a counted dead-hooked seat names. A
// WORKING verdict is working even when the disposition still carries a reuse
// status, which belongs to the bead the seat held before it was re-slung. A
// measured seat with no reuse status is named by its verdict, and a seat with
// neither is unread: no class is named without a measurement.
func deadSeatClass(state poolSeatState) string {
	d := state.DeadDisposition
	switch {
	case !state.DeadRead:
		return deadClassUnread
	case d.Verdict == polecat.WorkstateVerdictWorking:
		return deadClassWorking
	case d.ReuseStatus != "":
		return d.ReuseStatus
	case d.Verdict != "":
		return strings.ToLower(d.Verdict)
	default:
		return deadClassUnread
	}
}

// deadHookedSeat is the dead-hooked session a seat counts as. The seat's own
// record is read here, once the seat is counted: only an occupant's agent is
// worth a read. hookedBead is the live work the seat's disposition read names
// for its hook, so a running sling for that bead and this seat count once
// (gt-75fma5); a seat whose disposition could not be read passes "". class is
// the seat's disposition class as deadSeatClass names it, and a seat whose
// state read failed passes deadClassUnread. runsNothing is the seat's measured
// answer from seatRunsNothing, false for a seat whose read failed.
func deadHookedSeat(townRoot, rigName, name, fallbackAgent, hookedBead, class string, runsNothing bool, now time.Time) poolSession {
	rec, _ := intent.Read(townRoot, polecatIntentSeat(rigName, name))
	stale := parkedStale(townRoot, rigName, name, now)
	return poolSession{
		name:        "dead/" + rigName + "/" + name,
		agent:       slungAgent(rec, fallbackAgent),
		sandbox:     session.PolecatSessionName(beads.GetPrefixForRig(townRoot, rigName), name),
		rig:         rigName,
		polecat:     name,
		deadHooked:  !stale,
		deadClass:   class,
		parkedStale: stale,
		hookedBead:  hookedBead,
		runsNothing: runsNothing,
	}
}

// parkedStale reports whether the seat was parked more than
// agentpause.ParkedSeatRelease before now. A seat that is not parked, or whose
// park time cannot be read or is unset, is not stale: it keeps counting, as it
// did before the release. The daemon's release line asks the same
// agentpause.ParkedStale, so the two never disagree.
func parkedStale(townRoot, rig, name string, now time.Time) bool {
	_, st, err := agentpause.IsPaused(townRoot, rig, constants.RolePolecat, name)
	return err == nil && agentpause.ParkedStale(st, now)
}

// poolOccupancyError labels a poolOccupiedSessions failure by the read that
// produced it: sessions distinguishes a session list the pool could not read
// from landing seats it could not confirm. Error and Unwrap delegate to the
// underlying error, so a caller that does not care about the source sees the
// failure it would have seen directly.
type poolOccupancyError struct {
	sessions bool
	err      error
}

func (e *poolOccupancyError) Error() string { return e.err.Error() }
func (e *poolOccupancyError) Unwrap() error { return e.err }

// poolSeatWorkFunc reads work beads by ID in one call, keyed by ID. Missing
// IDs are left out (beads.Client.ShowMultiple). It is the batched read the
// landing seats are confirmed with; nil is a caller with no store to read.
type poolSeatWorkFunc func(ids []string) (map[string]*beads.Issue, error)

// poolSeatWorkFor is the batched work-bead read a caller in townRoot wants, or
// nil when there is no town to read. The town's client routes each ID to its
// own database, so a landing seat's bead is read wherever it lives (a bead
// slung from the town carries the hq- prefix).
func poolSeatWorkFor(townRoot string) poolSeatWorkFunc {
	if townRoot == "" {
		return nil
	}
	return func(ids []string) (map[string]*beads.Issue, error) {
		return beads.New(townRoot).ShowMultiple(ids)
	}
}

// poolLandingSessions lists the seats mid-landing as occupants of the pool's
// seat: the polecats whose work bead still carries gt:ready-to-land and whose
// session is gone because `gt done` ended it.
//
// The seat's intent record is the cheap half of the signal, and the reason
// this costs no store call in the common case: it is a small JSON file per
// seat under .runtime/agents, written by `gt done` (desired=submitted) and
// cleared by the landing worker when it records the result, or by the next
// sling onto the seat. The record alone is not trusted — it can outlive a
// submission that was pulled back for rework, and the patrol scan corrects
// that a tick later (gt-xs1ni) — so the seats it names are confirmed against
// the bead in ONE batched read, and a seat whose bead no longer reads as
// submitted is a free seat.
//
// A record whose polecat directory is gone is left out, the way townhealth
// reads the same directory: the seat is gone, and its record outlived it.
//
// A record for a seat live names is left out too (gt-xmcyk): `gt done` writes
// the record before its session exits, so for those seconds one seat is live
// and mid-landing at once, and counting both read 4/3 on a full pool and
// refused the tick a seat (2026-10-04 19:17:35). Live already holds the seat;
// the record adds nothing while it does.
//
// pool is the seat the town's polecats run, and the record's own agent field is
// the agent the seat was slung on — which is the seat a landing polecat is
// counted against, whatever the pool runs (gt-2q283). A record that names no
// agent, from a seat slung before that field existed, keeps the seat its
// restart lands on (unrecordedSeatAgent), the pool's own seat as it read then.
// A nil pool (or one with no agent) owns no seat, so nothing
// is rendered and no bead is read.
func poolLandingSessions(townRoot string, pool *config.PolecatPool, work poolSeatWorkFunc, live []poolSession) ([]poolSession, error) {
	if townRoot == "" || !poolOwnsSeats(pool) || work == nil {
		return nil, nil
	}
	fallback := unrecordedSeatAgent(townRoot, pool)
	liveSeats := liveSeatKeys(live)

	type landing struct {
		rig, name, bead, agent string
		record                 intent.Record
	}
	var candidates []landing
	dir := filepath.Join(constants.TownRuntimePath(townRoot), "agents")
	err := filepath.WalkDir(dir, func(path string, e os.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) && path == dir {
				// No seat has ever recorded an intent: nothing is mid-landing.
				return filepath.SkipDir
			}
			return err
		}
		if e.IsDir() || filepath.Ext(path) != ".json" {
			return nil
		}
		rig, name, ok := polecatSeatRecord(dir, path)
		if !ok {
			return nil
		}
		rec, rerr := intent.ReadPath(path)
		if rerr != nil {
			// A record that cannot be read is not a seat that is free: the
			// picture fails rather than undersell the occupied seats, as the
			// claim set does (gt-t8q5).
			return fmt.Errorf("reading intent record for %s/%s: %w", rig, name, rerr)
		}
		if !rec.Submitted() || rec.WorkBead == "" {
			// A submission with no bead names nothing to confirm: it holds no
			// seat.
			return nil
		}
		if _, serr := os.Stat(filepath.Join(townRoot, rig, "polecats", name)); serr != nil {
			return nil // the seat is gone; the record outlived it
		}
		if liveSeats[rig+"/"+name] {
			return nil // a live session already holds the seat
		}
		candidates = append(candidates, landing{
			rig:    rig,
			name:   name,
			bead:   rec.WorkBead,
			agent:  slungAgent(rec, fallback(rig)),
			record: rec,
		})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("reading landing seats from %s: %w", dir, err)
	}
	if len(candidates) == 0 {
		return nil, nil
	}

	ids := make([]string, 0, len(candidates))
	seen := make(map[string]struct{}, len(candidates))
	for _, c := range candidates {
		if _, ok := seen[c.bead]; ok {
			continue
		}
		seen[c.bead] = struct{}{}
		ids = append(ids, c.bead)
	}
	sort.Strings(ids)
	issues, err := work(ids)
	if err != nil {
		// A bead that could not be read is not a bead that landed.
		return nil, fmt.Errorf("reading landing seats' work beads: %w", err)
	}

	out := make([]poolSession, 0, len(candidates))
	for _, c := range candidates {
		if !polecat.IsSubmittedWork(issues[c.bead]) {
			continue // the bead no longer waits to land: the seat is free
		}
		// The landing log decides a seat whose bead still carries the label: a
		// landing recorded before the label came off is the landing's, not a
		// submission still waiting (gt-jhz3t0). An unreadable log fails the
		// picture, as an unreadable record does above.
		landed, err := polecat.SubmissionLanded(townRoot, c.rig, c.record)
		if err != nil {
			return nil, fmt.Errorf("reading the landing record of %s/%s: %w", c.rig, c.name, err)
		}
		if landed {
			continue
		}
		// created is left zero on purpose: a landing seat is not a spawn, and
		// the spec dispatcher's stagger (min_spawn_gap) must not arm from a
		// submission.
		out = append(out, poolSession{name: "landing/" + c.rig + "/" + c.name, agent: c.agent, rig: c.rig, polecat: c.name, landing: true, hookedBead: c.bead})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out, nil
}

// polecatSeatRecord splits an intent record's path under dir
// ("<rig>/polecat.<name>.json") into the rig and polecat it names, reporting
// ok=false for a record that is not a polecat's — a witness, refinery or
// crew seat holds no pool seat.
func polecatSeatRecord(dir, path string) (rigName, polecatName string, ok bool) {
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return "", "", false
	}
	rigName = filepath.Dir(rel)
	stem := strings.TrimSuffix(filepath.Base(rel), ".json")
	role, name, named := strings.Cut(stem, ".")
	if rigName == "." || !named || role != constants.RolePolecat || name == "" || strings.Contains(name, ".") {
		return "", "", false
	}
	return rigName, name, true
}

// knownRigNames reads the rig registry.
func knownRigNames(townRoot string) ([]string, error) {
	rigsConfig, err := config.LoadRigsConfig(constants.MayorRigsPath(townRoot))
	if err != nil {
		return nil, fmt.Errorf("loading the rig registry: %w", err)
	}
	names := make([]string, 0, len(rigsConfig.Rigs))
	for name := range rigsConfig.Rigs {
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}
