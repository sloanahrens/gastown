// Package seatfacts reads the facts a seat's intent record holds and compares
// them with the agent bead the same facts are mirrored onto. A reader that
// decides something about a seat (restart it, count it against a cap, end its
// sandbox) is moved from the bead to the record only after the shadow window
// shows the two sources agree, and this package is both halves of that
// comparison (docs/plans/2026-11-15-agent-bead-retirement-plan.md, P1.5).
//
// It is a leaf: it imports internal/intent and internal/patrolscan, neither of
// which may import it back.
package seatfacts

import (
	"fmt"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/patrolscan"
)

// Facts is what one seat's intent record says about its work and the turn that
// ended on it: the part of the record that the agent bead mirrors today.
type Facts struct {
	// TurnState is the record's turn_state — done, stuck or awaiting-gate —
	// and "" when no turn's facts are recorded.
	TurnState string
	// ExitType is the gt done exit status the turn ended with.
	ExitType string
	// CleanupStatus is the git state the seat last reported.
	CleanupStatus string
	// WorkBead is the bead waiting to land: the agent bead's hook_bead.
	WorkBead string
	// LastWorkBead is the bead the last turn ran on: the agent bead's
	// last_source_issue.
	LastWorkBead string
	// Agent is the agent the seat was slung on, the record's agent field.
	Agent string
	// SlungBead is the bead the seat's current session was slung on, and ""
	// when no sling is recorded.
	SlungBead string
	// TurnEndedAt is when the turn on the record ended, and the zero time while
	// the sling is open.
	TurnEndedAt time.Time
	// Desired is the record's desired state, with an absent value read as
	// run, as intent.Record.EffectiveDesired reads it.
	Desired intent.Desired
	// Held reports whether nothing may kill or restart the seat.
	Held bool
	// UpdatedAt is when the intent record was last written, and the zero time
	// for a seat with no record, so a reader that builds an agent record from
	// these facts has the record's own write time.
	UpdatedAt time.Time
}

// Read returns the facts of the seat's intent record under townRoot. It fails
// closed, the way every intent reader does: a record that exists but cannot be
// read or parsed returns the held facts and the error, never facts a caller
// could read as a free seat. A seat with no record is the zero facts — desired
// run, not held — and no error.
func Read(townRoot string, s intent.Seat) (Facts, error) {
	rec, err := intent.Read(townRoot, s)
	if err != nil {
		return Facts{Desired: intent.DesiredPark, Held: true},
			fmt.Errorf("reading seat facts for %s: %w", s, err)
	}
	return Facts{
		TurnState:     rec.TurnState,
		ExitType:      rec.ExitType,
		CleanupStatus: rec.CleanupStatus,
		WorkBead:      rec.WorkBead,
		LastWorkBead:  rec.LastWorkBead,
		Agent:         rec.Agent,
		SlungBead:     rec.SlungBead,
		TurnEndedAt:   rec.TurnEndedAt,
		Desired:       rec.EffectiveDesired(),
		Held:          rec.Held(),
		UpdatedAt:     rec.UpdatedAt,
	}, nil
}

// The states State answers with. They equal beads.AgentStateWorking and
// beads.AgentStateDone; this package imports nothing new, so they are spelled
// out here.
const (
	stateWorking = "working"
	stateDone    = "done"
)

// State answers from the facts of one record what state the seat is in and
// which work bead it holds. The first rule that matches wins:
//
//  1. TurnState is set: that state, on WorkBead, which may be empty.
//  2. SlungBead is set and TurnEndedAt is zero: working, on WorkBead when it is
//     set and otherwise on SlungBead.
//  3. WorkBead is set: done, on WorkBead.
//  4. Otherwise the record is silent: "", "" and answered false.
//
// answered is false only for a silent record, so a caller can tell a record
// that says nothing about the seat from one that says it is done.
func State(f Facts) (state, workBead string, answered bool) {
	switch {
	case f.TurnState != "":
		return f.TurnState, f.WorkBead, true
	case f.SlungBead != "" && f.TurnEndedAt.IsZero():
		if f.WorkBead != "" {
			return stateWorking, f.WorkBead, true
		}
		return stateWorking, f.SlungBead, true
	case f.WorkBead != "":
		return stateDone, f.WorkBead, true
	}
	return "", "", false
}

// Silence returns the one-line reason State found no answer in f, and "" when
// State answers, so a caller that falls back to the agent bead can log why.
func Silence(f Facts) string {
	if _, _, answered := State(f); answered {
		return ""
	}
	// A sling whose turn ended with no turn_state is silent for a different
	// reason than a record with no facts at all: name the bead and the instant,
	// in UTC so lines from seats in different zones compare.
	if f.SlungBead != "" && !f.TurnEndedAt.IsZero() {
		return fmt.Sprintf("slung_bead %s but turn ended at %s with no turn_state",
			f.SlungBead, f.TurnEndedAt.UTC().Format(time.RFC3339))
	}
	// State reads these three facts in this order; name the empty ones in it.
	var empty []string
	if f.TurnState == "" {
		empty = append(empty, "turn_state empty")
	}
	if f.SlungBead == "" {
		empty = append(empty, "slung_bead empty")
	}
	if f.WorkBead == "" {
		empty = append(empty, "work_bead empty")
	}
	return strings.Join(empty, ", ")
}

// Disagreement is one fact the intent record and the agent bead answer
// differently.
type Disagreement struct {
	// Field names the fact in the intent record's vocabulary, the one that
	// survives the bead's retirement, so a shadow log line says which of the
	// reader's facts will change when the reader moves onto the record.
	Field string
	// Intent is the value read from the intent record.
	Intent string
	// Bead is the value read from the agent bead.
	Bead string
}

// Disagreements returns every fact on which the intent record and the agent
// bead differ, in a fixed order: exit_type, cleanup_status, work_bead (the
// bead's hook_bead), last_work_bead (the bead's last_source_issue) and
// turn_state (the bead's agent_state). Two equal records — including two empty
// ones — return nothing.
//
// TurnState is compared with the bead's agent_state only when the two are the
// same fact: when the bead's state is one a turn ends in (done, stuck or
// awaiting-gate) or when the record has a turn_state to compare. A bead in
// another state (working, paused, spawning, ...) records something a finished
// turn does not, so it is left alone unless the record says a turn has ended —
// a record whose turn ended while the bead still says the seat is working is
// exactly the drift the shadow window exists to find.
//
// Values are compared as written. A value that differs only in case or
// surrounding space is a disagreement, because moving a reader onto the record
// would change the value it reads.
func Disagreements(f Facts, a patrolscan.AgentRecord) []Disagreement {
	var out []Disagreement
	compare := func(field, fromIntent, fromBead string) {
		if fromIntent != fromBead {
			out = append(out, Disagreement{Field: field, Intent: fromIntent, Bead: fromBead})
		}
	}
	compare("exit_type", f.ExitType, a.ExitType)
	compare("cleanup_status", f.CleanupStatus, a.CleanupStatus)
	compare("work_bead", f.WorkBead, a.HookBead)
	compare("last_work_bead", f.LastWorkBead, a.LastSourceIssue)
	if f.TurnState != "" || isTurnEndState(a.State) {
		compare("turn_state", f.TurnState, a.State)
	}
	return out
}

// isTurnEndState reports whether an agent bead's agent_state is one a turn
// ends in. The comparison ignores case and surrounding space, the way
// patrolscan reads the same field when it asks whether a seat stopped on an
// escalation.
func isTurnEndState(state string) bool {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "done", "stuck", "awaiting-gate":
		return true
	}
	return false
}
