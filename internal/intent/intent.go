// Package intent owns the per-seat intent record: one small JSON file per
// seat under the town runtime directory that says what the town wants that
// seat to be doing, and holds the evidence the supervisor needs to decide
// whether it is doing it (ADR 0003).
//
//	<town>/.runtime/agents/<rig>/<role>[.<name>].json   rig-level seats
//	<town>/.runtime/agents/<role>[.<name>].json         town-level seats
//
// It is the file the pause marker has always lived in. The pause fields
// (paused, reason, paused_at, paused_by, prior_agent_state) keep their names
// and meaning, so every existing reader — Go and the stuck-agent dog's shell —
// keeps working; the intent fields sit beside them. "paused" is always
// written and always equals Held(), because the shell reads a missing value
// as paused.
//
// The record never depends on Dolt: it is read and written with plain file
// I/O, so liveness decisions work when the store is down. It is the one
// record of a seat: agent beads, the store's per-seat copy, no longer exist,
// their rows deleted once the readers moved here.
//
// Every reader fails CLOSED. A record that exists but cannot be read or
// parsed reads as held (parked and frozen) and returns an error: the callers
// are don't-touch guards, and a seat left alone for one tick is recoverable
// where a restart of a seat the operator parked is not.
package intent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofrs/flock"
	"github.com/steveyegge/gastown/internal/atomicfile"
)

// Version is the record schema version written by this package.
const Version = 1

// Desired is what the town wants a seat to be doing.
type Desired string

const (
	// DesiredRun: the seat should have a live session. The zero value of a
	// record (no file) means run.
	DesiredRun Desired = "run"
	// DesiredStop: the seat's session was ended on purpose (idle reap,
	// patrol disabled) and nothing needs it until work is dispatched.
	DesiredStop Desired = "stop"
	// DesiredPark: the operator parked the seat. Nothing kills or restarts
	// it until it is resumed.
	DesiredPark Desired = "park"
	// DesiredSubmitted: the seat's work is on origin waiting for the landing
	// worker and its session ended on purpose (gt done). Nothing restarts it:
	// a new session would find finished work and re-run the gate on it. It is
	// not a hold, so Kill still works and cleanup after the landing is
	// unaffected. Dispatching new work to the seat clears it (ClearSubmitted).
	DesiredSubmitted Desired = "submitted"
)

// Seat names one agent seat. Rig is empty for town-level seats (deacon,
// dogs); Name is empty for singletons (witness, refinery, deacon).
type Seat struct {
	Rig  string
	Role string
	Name string
}

// stem is <role>[.<name>], the file name without its extension.
func (s Seat) stem() string {
	if s.Name == "" {
		return s.Role
	}
	return s.Role + "." + s.Name
}

// Path returns the seat's record path under townRoot.
func (s Seat) Path(townRoot string) string {
	return filepath.Join(townRoot, ".runtime", "agents", s.Rig, s.stem()+".json")
}

// lockPath returns the flock path for the seat's record. It lives outside
// the agents directory so that directory holds only records.
func (s Seat) lockPath(townRoot string) string {
	return filepath.Join(townRoot, ".runtime", "locks", "intent", s.Rig, s.stem()+".lock")
}

// String renders the seat as rig/role/name, dropping empty parts.
func (s Seat) String() string {
	parts := make([]string, 0, 3)
	for _, p := range []string{s.Rig, s.Role, s.Name} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, "/")
}

// Progress is the last liveness sample for a seat, persisted so that stall
// evidence survives any number of daemon restarts. internal/liveness writes
// it; nothing else interprets it.
type Progress struct {
	// SessionCreated identifies the session incarnation the sample belongs
	// to; a sample from another incarnation is never compared.
	SessionCreated  time.Time `json:"session_created,omitempty"`
	PaneHash        string    `json:"pane_hash,omitempty"`
	TranscriptPath  string    `json:"transcript_path,omitempty"`
	TranscriptMtime time.Time `json:"transcript_mtime,omitempty"`
	TranscriptBytes int64     `json:"transcript_bytes,omitempty"`
	HeartbeatCycle  int64     `json:"heartbeat_cycle,omitempty"`
	HasHeartbeat    bool      `json:"has_heartbeat,omitempty"`
	// SampledAt is when this sample was taken.
	SampledAt time.Time `json:"sampled_at,omitempty"`
	// ChangedAt is the last sample at which any evidence changed.
	ChangedAt time.Time `json:"changed_at,omitempty"`
	// DeadSamples counts consecutive samples that found the seat dead, so a
	// restart can require more than one observation without a tracker in
	// memory.
	DeadSamples int `json:"dead_samples,omitempty"`
}

// Action records the last supervisor action on the seat.
type Action struct {
	Verb    string `json:"verb"`
	Reason  string `json:"reason,omitempty"`
	Actor   string `json:"actor,omitempty"`
	Outcome string `json:"outcome,omitempty"`
	// Detail explains a refusal or failure.
	Detail string    `json:"detail,omitempty"`
	At     time.Time `json:"at"`
}

// Record is the per-seat intent record.
type Record struct {
	Version       int     `json:"version,omitempty"`
	Desired       Desired `json:"desired,omitempty"`
	WorkBead      string  `json:"work_bead,omitempty"`
	IncarnationID string  `json:"incarnation_id,omitempty"`
	// Restarts are the times of restarts inside the budget window; the
	// supervisor prunes stamps older than its window when it records one.
	Restarts   []time.Time `json:"restarts,omitempty"`
	Frozen     bool        `json:"frozen,omitempty"`
	Actor      string      `json:"actor,omitempty"`
	UpdatedAt  time.Time   `json:"updated_at,omitempty"`
	LastAction *Action     `json:"last_action,omitempty"`
	Progress   *Progress   `json:"progress,omitempty"`

	// Starting has one stamp per running start, taken and given back by Restart and Respawn.
	// LastAction cannot carry it: a kill or refusal overwrites it mid-start.
	Starting []time.Time `json:"starting,omitempty"`

	// SubmittedAt is when MarkSubmitted recorded WorkBead. UpdatedAt moves on
	// any change to the record, so it cannot tell one submission from a later
	// one; this can. Each clear of WorkBead in this package clears it too.
	SubmittedAt time.Time `json:"submitted_at,omitempty"`

	// Agent is the agent this seat was slung on, recorded when a sling starts
	// its session (MarkSlung). The session's GT_AGENT dies with the session, so
	// this is the seat's only surviving statement of which agent it runs, and
	// the thing a reader counts a sessionless seat by.
	Agent string `json:"agent,omitempty"`

	// SandboxOwed is set when a kill of a stalled seat stopped its session but
	// the sandbox removal failed: the release still owes that removal and its
	// retire to stop (patrolscan's FinishStalledRelease). It lives here, not in
	// the daemon's memory, so a daemon restart keeps the debt, and MarkSlung
	// clears it, so a new session on the seat never inherits it.
	SandboxOwed bool `json:"sandbox_owed,omitempty"`

	// The sling facts: SlungBead, SlungAt and TurnEndedAt. MarkSlung clears them.
	SlungBead   string    `json:"slung_bead,omitempty"`
	SlungAt     time.Time `json:"slung_at,omitempty"`
	TurnEndedAt time.Time `json:"turn_ended_at,omitempty"`

	// Revived is when patrol scan last revived the seat for each work bead,
	// keyed by bead id (RecordRevived). It is its own field because
	// LastAction is one slot that every supervisor action overwrites, and the
	// rule's 30-minute cooldown must outlive a later kill or restart.
	Revived map[string]time.Time `json:"revived,omitempty"`

	// The finished-turn facts MarkTurnEnded records. They describe
	// the session that ended, so MarkSlung clears the first three when new work
	// is slung and keeps LastWorkBead, which is history.
	//
	// TurnState is the agent state the turn ended as: beads.AgentStateDone,
	// AgentStateStuck or AgentStateAwaitingGate, and empty when no turn's facts
	// are recorded.
	TurnState string `json:"turn_state,omitempty"`
	// ExitType is the status the turn ended with: done.ExitCompleted,
	// ExitDeferred or ExitEscalated.
	ExitType string `json:"exit_type,omitempty"`
	// CleanupStatus is the git state the seat last reported:
	// polecat.CleanupClean, CleanupUncommitted, CleanupStash or CleanupUnpushed.
	CleanupStatus string `json:"cleanup_status,omitempty"`
	// LastWorkBead is the bead the turn ended on. Unlike WorkBead, which is the
	// work now waiting to land and goes when the seat is reused, this survives a
	// sling: it says what the seat did last.
	LastWorkBead string `json:"last_work_bead,omitempty"`

	// The pause marker fields, unchanged in name and meaning. Paused is
	// always serialized and always equals Held().
	Paused          bool      `json:"paused"`
	Reason          string    `json:"reason,omitempty"`
	PausedAt        time.Time `json:"paused_at"`
	PausedBy        string    `json:"paused_by,omitempty"`
	PriorAgentState string    `json:"prior_agent_state,omitempty"`
}

// EffectiveDesired returns Desired, with the absent value read as run.
func (r Record) EffectiveDesired() Desired {
	if r.Desired == "" {
		return DesiredRun
	}
	return r.Desired
}

// Held reports whether nothing may kill or restart the seat: the operator
// parked it, or the supervisor froze it. Paused is not consulted: it is the
// serialized copy of this answer, and a record read from disk with paused
// set has already been normalized to desired=park.
func (r Record) Held() bool {
	return r.Frozen || r.Desired == DesiredPark
}

// HoldReason explains a hold in one phrase, or "" when the seat is free.
func (r Record) HoldReason() string {
	if !r.Held() {
		return ""
	}
	kind := "parked"
	if r.Frozen {
		kind = "frozen"
	}
	if strings.TrimSpace(r.Reason) == "" {
		return kind
	}
	return kind + ": " + r.Reason
}

// Submitted reports whether the seat's work is submitted for landing, so its
// dead session is not a crash and must not be restarted.
func (r Record) Submitted() bool {
	return r.Desired == DesiredSubmitted
}

// MarkSubmitted records that the seat's work bead was submitted for landing.
// A hold is left alone: an operator park or a freeze still wins.
func MarkSubmitted(townRoot string, s Seat, workBead, actor string, now time.Time) error {
	_, err := Update(townRoot, s, func(r *Record) error {
		if r.Held() {
			return nil
		}
		r.Desired = DesiredSubmitted
		r.WorkBead = workBead
		r.SubmittedAt = now.UTC()
		r.Progress = nil
		r.Actor, r.UpdatedAt = actor, now.UTC()
		return nil
	})
	return err
}

// TurnEnd is the set of facts gt done has to record when a seat's turn ends:
// what the turn ended as, the exit status, the git state the session reported
// and the bead the turn was working on.
type TurnEnd struct {
	TurnState     string
	ExitType      string
	CleanupStatus string
	WorkBead      string
}

// MarkTurnEnded records the facts of the turn that has just ended (see TurnEnd).
// It sets TurnState, ExitType and CleanupStatus and puts e.WorkBead in
// LastWorkBead; WorkBead, which is the work waiting to land, is left alone.
//
// Unlike MarkSubmitted, a hold does not stop this write: these are observations
// of what the session did, not a desired state, so a seat the operator parked
// still records its turn's end, and the park itself (desired, frozen, pause
// fields) is left exactly as it was.
func MarkTurnEnded(townRoot string, s Seat, e TurnEnd, actor string, now time.Time) error {
	_, err := Update(townRoot, s, func(r *Record) error {
		r.TurnState = e.TurnState
		r.ExitType = e.ExitType
		r.CleanupStatus = e.CleanupStatus
		r.LastWorkBead = e.WorkBead
		r.Actor, r.UpdatedAt = actor, now.UTC()
		return nil
	})
	return err
}

// SetCleanupStatus records the git state a seat's session reported, changing
// only CleanupStatus and UpdatedAt. It is the write for a cleanup status found
// after the turn's own facts were recorded — a push that failed late, or a
// stalled seat the overrun guard stopped — so those facts, and the Actor that
// recorded them, are left as they were. It writes on a held seat the way
// MarkTurnEnded does.
//
// The actor argument is part of the signature gt-chcarg specified; this write
// records no actor.
func SetCleanupStatus(townRoot string, s Seat, status, actor string, now time.Time) error {
	_, err := Update(townRoot, s, func(r *Record) error {
		r.CleanupStatus = status
		r.UpdatedAt = now.UTC()
		return nil
	})
	return err
}

// errTurnEndIgnored makes Update skip the write when the note does not apply.
var errTurnEndIgnored = errors.New("turn end does not apply")

// turnEndApplies reports whether a turn that ended at ended may be recorded on
// r: only a slung seat's turn, later than the sling and any turn end recorded.
func turnEndApplies(r *Record, ended time.Time) bool {
	return !r.SlungAt.IsZero() && ended.After(r.SlungAt) && ended.After(r.TurnEndedAt)
}

// IngestTurnEnd records a bead note's turn end once: only when the seat was
// slung and ended is after SlungAt and TurnEndedAt, writing MarkTurnEnded's
// four facts (or the cleanup status alone) and TurnEndedAt, held record included.
func IngestTurnEnd(townRoot string, s Seat, e TurnEnd, ended time.Time, actor string, now time.Time) error {
	_, err := Update(townRoot, s, func(r *Record) error {
		// Update reads a broken record as the held one, so check it again
		// under the lock: an unreadable record is an error, not a no-op.
		if _, err := Read(townRoot, s); err != nil {
			return err
		}
		if !turnEndApplies(r, ended) {
			return errTurnEndIgnored
		}
		if e.TurnState != "" || e.ExitType != "" {
			r.TurnState, r.ExitType, r.CleanupStatus, r.LastWorkBead = e.TurnState, e.ExitType, e.CleanupStatus, e.WorkBead
			r.Actor, r.UpdatedAt = actor, now.UTC()
		} else {
			r.CleanupStatus = e.CleanupStatus
		}
		r.TurnEndedAt = ended.UTC()
		return nil
	})
	if errors.Is(err, errTurnEndIgnored) {
		return nil
	}
	return err
}

// errClearTurnEndNoMatch makes Update skip the write when the record does not
// read as the stuck exit being cleared.
var errClearTurnEndNoMatch = errors.New("stuck exit does not match the record")

// ClearTurnEnd zeroes TurnState and ExitType when the record still reads as the
// stuck exit the daemon cleared; TurnEndedAt stays, so a later note with the
// same ended time does not restore them. Any other record, and an absent one, is
// not written; an unreadable record is an error.
func ClearTurnEnd(townRoot string, s Seat, exit, actor string, now time.Time) error {
	_, err := Update(townRoot, s, func(r *Record) error {
		// Update reads a broken record as held, so catch it under the lock.
		if _, err := Read(townRoot, s); err != nil {
			return err
		}
		if !strings.EqualFold(strings.TrimSpace(r.TurnState), "stuck") || !strings.EqualFold(strings.TrimSpace(r.ExitType), strings.TrimSpace(exit)) {
			return errClearTurnEndNoMatch
		}
		r.TurnState, r.ExitType = "", ""
		r.Actor, r.UpdatedAt = actor, now.UTC()
		return nil
	})
	if errors.Is(err, errClearTurnEndNoMatch) {
		return nil
	}
	return err
}

// errResumedNoMatch makes Update skip a record that is not a resumed turn.
var errResumedNoMatch = errors.New("record is not a resumed turn")

// MarkResumed records that a restarted session runs the seat's slung bead
// again: a record not held, naming a slung bead and still carrying turn facts
// gets SlungAt=now and its turn facts cleared, so an older turn-end note no
// longer applies (turnEndApplies), and every other field stays. Any other
// record, and an absent one, is not written; an unreadable one is an error.
func MarkResumed(townRoot string, s Seat, actor string, now time.Time) error {
	_, err := Update(townRoot, s, func(r *Record) error {
		// Update reads a broken record as held, so catch it under the lock.
		if _, err := Read(townRoot, s); err != nil {
			return err
		}
		if r.Held() || r.SlungBead == "" || (r.TurnState == "" && r.TurnEndedAt.IsZero()) {
			return errResumedNoMatch
		}
		r.SlungAt, r.TurnEndedAt = now.UTC(), time.Time{}
		r.TurnState, r.ExitType = "", ""
		r.Actor, r.UpdatedAt = actor, now.UTC()
		return nil
	})
	if errors.Is(err, errResumedNoMatch) {
		return nil
	}
	return err
}

// ClearSubmitted returns a submitted seat to run when new work is dispatched
// to it. A seat in any other state is left as it is.
func ClearSubmitted(townRoot string, s Seat, actor string, now time.Time) error {
	rec, err := Read(townRoot, s)
	if err != nil || !rec.Submitted() {
		return err
	}
	_, err = Update(townRoot, s, func(r *Record) error {
		if !r.Submitted() {
			return nil
		}
		r.Desired = DesiredRun
		r.WorkBead = ""
		r.SubmittedAt = time.Time{}
		r.Actor, r.UpdatedAt = actor, now.UTC()
		return nil
	})
	return err
}

// MarkSlung records the agent a sling is starting this seat's session on. The
// session carries the agent as GT_AGENT and takes it away when it ends, so the
// record is what is left to say which agent a seat runs when the seat has no
// session at all — mid-landing after `gt done`, or waiting for its supervised
// restart. A reader that counts the pool's seats per agent (the spec
// dispatcher's roster) has nothing else to read them from.
//
// An empty agent is recorded as it is: the seat runs the polecat role default
// then, and a reader falls back to that same default for it.
//
// A hold is left alone, the way MarkSubmitted leaves one: an operator park or a
// freeze still wins.
func MarkSlung(townRoot string, s Seat, agent, actor string, now time.Time) error {
	return markSlung(townRoot, s, agent, "", actor, now)
}

// markSlung is what a sling writes on an unheld record: the agent, nothing of
// the previous session, and the trimmed bead when one claims the seat. A blank
// bead leaves the slung bead and time empty. MarkSlung and RecordClaim share
// it, so a claim takes every fact a sling takes.
func markSlung(townRoot string, s Seat, agent, bead, actor string, now time.Time) error {
	bead = strings.TrimSpace(bead)
	_, err := Update(townRoot, s, func(r *Record) error {
		if r.Held() {
			return nil
		}
		r.Agent = strings.TrimSpace(agent)
		// A sling starts a new session, so the stall evidence is the previous
		// session's and is dropped, as a kill, MarkIdle and MarkSubmitted do.
		// The sandbox debt of a stalled release is the previous session's too.
		r.Progress = nil
		r.SandboxOwed = false
		// The finished-turn facts describe the session that ended, so they go
		// with it: a reader must never see the previous turn's "done" on the
		// seat's new one. LastWorkBead is what the seat did, not what it is
		// doing, and stays. The slung bead and turn end go with it too.
		r.SlungBead, r.SlungAt, r.TurnEndedAt = "", time.Time{}, time.Time{}
		r.TurnState, r.ExitType, r.CleanupStatus = "", "", ""
		// The work the previous session submitted is no longer waiting to land
		// on this seat: it was reused, so a reader that falls back to the agent
		// bead for a session with no turn facts must not answer with the bead
		// the last session already finished.
		r.WorkBead, r.SubmittedAt = "", time.Time{}
		if bead != "" {
			r.SlungBead, r.SlungAt = bead, now.UTC()
		}
		r.Actor, r.UpdatedAt = actor, now.UTC()
		return nil
	})
	return err
}

// RecordClaim claims the seat for a bead in one write: everything MarkSlung
// records for a new session, and then the trimmed bead as SlungBead and now as
// SlungAt, so the seat is taken from the moment it is allocated. A blank bead
// records the agent with no slung bead. A held record is left as it is.
func RecordClaim(townRoot string, s Seat, agent, bead, actor string, now time.Time) error {
	return markSlung(townRoot, s, agent, bead, actor, now)
}

// errClearClaimNoMatch makes Update skip a record that does not carry the claim.
var errClearClaimNoMatch = errors.New("claim does not match the record")

// ClearClaim clears SlungBead and SlungAt when the record still carries bead as
// an open, unheld claim, answering whether it did; a blank bead and an
// unreadable record are errors.
func ClearClaim(townRoot string, s Seat, bead, actor string, now time.Time) (bool, error) {
	bead = strings.TrimSpace(bead)
	if bead == "" {
		return false, errors.New("clearing a claim: empty bead id")
	}
	cleared := false
	_, err := Update(townRoot, s, func(r *Record) error {
		// Update reads a broken record as held, so catch it under the lock.
		if _, err := Read(townRoot, s); err != nil {
			return err
		}
		if r.Held() || r.TurnState != "" || r.SlungBead != bead {
			return errClearClaimNoMatch
		}
		r.SlungBead, r.SlungAt = "", time.Time{}
		r.Actor, r.UpdatedAt = actor, now.UTC()
		cleared = true
		return nil
	})
	if errors.Is(err, errClearClaimNoMatch) {
		return false, nil
	}
	return cleared, err
}

// RecordSlungBead records the bead a sling starts the seat's session on, so a
// reader can name a working or escalated seat's bead before submission. An
// empty or blank bead is refused with nothing written; a held record is left
// as it is. Otherwise SlungBead and SlungAt are set and TurnEndedAt zeroed.
func RecordSlungBead(townRoot string, s Seat, bead, actor string, now time.Time) error {
	bead = strings.TrimSpace(bead)
	if bead == "" {
		return errors.New("recording the slung bead: empty bead id")
	}
	_, err := Update(townRoot, s, func(r *Record) error {
		if r.Held() {
			return nil
		}
		r.SlungBead, r.SlungAt, r.TurnEndedAt = bead, now.UTC(), time.Time{}
		r.Actor, r.UpdatedAt = actor, now.UTC()
		return nil
	})
	return err
}

// The revival memory RecordRevived keeps: the patrol's cooldown needs a stamp
// for 30 minutes and nothing older, and the cap bounds a seat that churns
// through beads.
const (
	revivedRetention  = 24 * time.Hour
	revivedMaxEntries = 8
)

// RecordRevived records that patrol scan revived the seat for bead at at. The
// stamp is the rule's own memory, not the last action, so every other field —
// LastAction, WorkBead, Restarts — is left as it is. Entries older than 24
// hours are dropped and at most 8 beads are kept.
func RecordRevived(townRoot string, s Seat, bead string, at time.Time) error {
	bead = strings.TrimSpace(bead)
	if bead == "" {
		return errors.New("recording a revival: empty bead id")
	}
	_, err := Update(townRoot, s, func(r *Record) error {
		if r.Revived == nil {
			r.Revived = map[string]time.Time{}
		}
		for id, when := range r.Revived {
			if at.Sub(when) > revivedRetention {
				delete(r.Revived, id)
			}
		}
		r.Revived[bead] = at.UTC()
		r.UpdatedAt = at.UTC()
		for len(r.Revived) > revivedMaxEntries {
			oldest, oldestAt := "", time.Time{}
			for id, when := range r.Revived {
				if oldest == "" || when.Before(oldestAt) {
					oldest, oldestAt = id, when
				}
			}
			delete(r.Revived, oldest)
		}
		return nil
	})
	return err
}

// MarkSandboxOwed records whether a stalled release of the seat still owes its
// sandbox removal (see SandboxOwed). It writes only when the value changes, so
// a seat with no debt costs no write.
func MarkSandboxOwed(townRoot string, s Seat, owed bool, actor string, now time.Time) error {
	rec, err := Read(townRoot, s)
	if err != nil || rec.SandboxOwed == owed {
		return err
	}
	_, err = Update(townRoot, s, func(r *Record) error {
		r.SandboxOwed = owed
		r.Actor, r.UpdatedAt = actor, now.UTC()
		return nil
	})
	return err
}

// MarkIdle retires a seat whose session ended without submitting and which
// holds no work: nothing needs it, so the record goes to stop and its stall
// evidence is dropped. An open sling (SlungBead set, TurnEndedAt zero) gets
// TurnEndedAt stamped with now, so the seat stops reading as working on the
// slung bead; SlungBead and SlungAt stay. A hold, a landing wait and an
// already-stopped seat are left as they are. Dispatching work to the seat
// clears it (Respawn sets run). It reports whether it changed the record.
func MarkIdle(townRoot string, s Seat, actor string, now time.Time) (bool, error) {
	rec, err := Read(townRoot, s)
	if err != nil || rec.Held() || rec.Submitted() || rec.EffectiveDesired() == DesiredStop {
		return false, err
	}
	changed := false
	_, err = Update(townRoot, s, func(r *Record) error {
		if r.Held() || r.Submitted() || r.EffectiveDesired() == DesiredStop {
			return nil
		}
		r.Desired = DesiredStop
		r.WorkBead = ""
		r.SubmittedAt = time.Time{}
		r.Progress = nil
		if r.SlungBead != "" && r.TurnEndedAt.IsZero() {
			r.TurnEndedAt = now.UTC()
		}
		r.Actor, r.UpdatedAt = actor, now.UTC()
		changed = true
		return nil
	})
	return changed, err
}

// ClearLanded ends a submitted seat's wait once workBead is no longer waiting
// to land: the landing worker finished it (landed it, or handed it back as
// rework), or a detector found the wait over without the worker — a landing
// pulled out of band leaves the record saying submitted while the bead asks
// for the work back. The seat goes to stop, so nothing reads
// "submitted" for a bead that is no longer waiting and nothing restarts a
// session that has no work. A seat that is not submitted, or is submitted for
// a different bead, is left as it is. It reports whether it changed the
// record.
func ClearLanded(townRoot string, s Seat, workBead, actor string, now time.Time) (bool, error) {
	rec, err := Read(townRoot, s)
	if err != nil || !rec.Submitted() || (rec.WorkBead != "" && rec.WorkBead != workBead) {
		return false, err
	}
	changed := false
	_, err = Update(townRoot, s, func(r *Record) error {
		if !r.Submitted() || (r.WorkBead != "" && r.WorkBead != workBead) {
			return nil
		}
		r.Desired = DesiredStop
		r.WorkBead = ""
		r.SubmittedAt = time.Time{}
		r.Actor, r.UpdatedAt = actor, now.UTC()
		changed = true
		return nil
	})
	return changed, err
}

// RestartsSince counts restarts at or after since.
func (r Record) RestartsSince(since time.Time) int {
	n := 0
	for _, t := range r.Restarts {
		if !t.Before(since) {
			n++
		}
	}
	return n
}

// StartWindow is how long a start stamp counts as in flight; an older one is a dead start.
const StartWindow = 30 * time.Minute

// StartInFlight reports whether a start stamp is younger than StartWindow at now.
func (r Record) StartInFlight(now time.Time) bool {
	for _, t := range r.Starting {
		if now.Sub(t) < StartWindow {
			return true
		}
	}
	return false
}

// unreadableReason and malformedReason name a record that could not be read.
// They are shown verbatim by gt status and scanner logs.
const (
	unreadableReason = "unreadable intent record (treated as parked)"
	malformedReason  = "malformed intent record (treated as parked)"
)

// failClosed is the record a reader sees when the file exists but cannot be
// read or parsed.
func failClosed(reason string) Record {
	return Record{Desired: DesiredPark, Frozen: true, Paused: true, Reason: reason}
}

// Read returns the seat's record. An absent file is an empty record (run, not
// held) and no error. A file that exists but cannot be read or parsed returns
// the fail-closed held record and an error.
func Read(townRoot string, s Seat) (Record, error) {
	return readPath(s.Path(townRoot))
}

// ReadPath reads a record by path, with Read's fail-closed contract. It
// exists for callers that walk the agents directory.
func ReadPath(path string) (Record, error) {
	return readPath(path)
}

func readPath(path string) (Record, error) {
	data, err := os.ReadFile(path) //nolint:gosec // G304: path built from the town root
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Record{}, nil
		}
		return failClosed(unreadableReason), fmt.Errorf("reading intent record %q: %w", path, err)
	}
	var r Record
	if err := json.Unmarshal(data, &r); err != nil {
		return failClosed(malformedReason), fmt.Errorf("malformed intent record %q: %w", path, err)
	}
	// A paused flag the intent fields do not explain — a pause marker written
	// before the intent record existed, or a hand edit — is a park: the flag
	// is what the shell dog reads, so Go must not read the seat as free.
	if r.Paused && !r.Held() {
		r.Desired = DesiredPark
	}
	return r, nil
}

// Exists reports whether the seat has an intent record: true when a record is
// present and parses, false and no error when it is absent (including one
// removed while being read), and an error when it is present but unreadable or
// malformed, or the stat fails for another reason.
func Exists(townRoot string, s Seat) (bool, error) {
	path := s.Path(townRoot)
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("statting intent record %q: %w", path, err)
	}
	// Read directly rather than through readPath: a record removed between
	// the stat and the read is gone, and a caller that refuses a removal on a
	// present record must not read that as present.
	data, err := os.ReadFile(path) //nolint:gosec // G304: path built from the town root
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("reading intent record %q: %w", path, err)
	}
	var r Record
	if err := json.Unmarshal(data, &r); err != nil {
		return false, fmt.Errorf("malformed intent record %q: %w", path, err)
	}
	return true, nil
}

// lockTimeout bounds the wait for a seat's record lock.
const lockTimeout = 10 * time.Second

// lockRecord takes the seat's exclusive record lock and returns its release.
// Remove takes it too, so a delete cannot land between a writer's read and its
// write and be undone by the record that writer puts back.
func lockRecord(townRoot string, s Seat) (func(), error) {
	lockPath := s.lockPath(townRoot)
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		return nil, fmt.Errorf("intent lock dir: %w", err)
	}
	fl := flock.New(lockPath)
	deadline := time.Now().Add(lockTimeout)
	for {
		ok, err := fl.TryLock()
		if err != nil {
			return nil, fmt.Errorf("intent lock %q: %w", lockPath, err)
		}
		if ok {
			break
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("intent lock %q: timed out after %s", lockPath, lockTimeout)
		}
		time.Sleep(5 * time.Millisecond)
	}
	return func() { _ = fl.Unlock() }, nil
}

// Remove deletes the seat's record, so a seat that is gone leaves nothing
// behind for the readers that walk the agents directory. An absent
// record is not an error: the paths that end a seat do not all write one
// first. The lock file stays, empty and outside the agents directory, which
// holds records alone.
func Remove(townRoot string, s Seat) error {
	unlock, err := lockRecord(townRoot, s)
	if err != nil {
		return err
	}
	defer unlock()

	path := s.Path(townRoot)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("removing intent record %q: %w", path, err)
	}
	return nil
}

// Update applies fn to the seat's record under an exclusive lock and writes
// the result atomically. An absent record starts empty; a record that cannot
// be read or parsed starts as the fail-closed held record, so a mutator that
// does not deliberately clear the hold keeps it. If fn returns an error
// nothing is written.
func Update(townRoot string, s Seat, fn func(*Record) error) (Record, error) {
	unlock, err := lockRecord(townRoot, s)
	if err != nil {
		return Record{}, err
	}
	defer unlock()

	path := s.Path(townRoot)
	rec, _ := readPath(path) // a broken record starts as the held one
	if err := fn(&rec); err != nil {
		return rec, err
	}
	rec.Version = Version
	rec.Paused = rec.Held()
	if err := atomicfile.EnsureDirAndWriteJSONWithPerm(path, rec, 0o644); err != nil {
		return rec, fmt.Errorf("writing intent record %q: %w", path, err)
	}
	return rec, nil
}
