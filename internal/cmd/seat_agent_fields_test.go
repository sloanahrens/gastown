package cmd

import (
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/seatfacts"
	"github.com/steveyegge/gastown/internal/session"
)

const seatAgentFieldsTestSeat = "gastown/polecats/ember"

// TestSeatAgentFieldsRecord: the record answers the fields, and the sandbox
// record answers the branch, empty when there is none.
func TestSeatAgentFieldsRecord(t *testing.T) {
	t.Parallel()
	facts := seatfacts.Facts{TurnState: "done", ExitType: "COMPLETED", CleanupStatus: "clean", WorkBead: "gt-hook", LastWorkBead: "gt-last", Agent: "claude-sonnet"}
	base := beads.AgentFields{AgentState: "done", HookBead: "gt-hook", ExitType: "COMPLETED", CleanupStatus: "clean", Agent: "claude-sonnet", LastSourceIssue: "gt-last"}
	for _, tc := range []struct {
		name    string
		sandbox session.SandboxRecord
		found   bool
		branch  string
	}{
		{"the sandbox record's branch", session.SandboxRecord{Branch: "polecat/ember/gt-hook"}, true, "polecat/ember/gt-hook"},
		{"no sandbox record", session.SandboxRecord{}, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := seatAgentFields(seatAgentFieldsTestSeat, func() (seatfacts.Facts, error) { return facts, nil },
				func() (session.SandboxRecord, bool, error) { return tc.sandbox, tc.found, nil }, &beads.AgentFields{Branch: "bead-branch"})
			want := base
			want.Branch = tc.branch
			if err != nil || got == nil || *got != want {
				t.Errorf("seatAgentFields() = %+v, %v, want %+v and no error", got, err, want)
			}
		})
	}
}

// TestSeatAgentFieldsSilent: a silent record returns the bead's fields
// unchanged, nil included, without consulting the sandbox record.
func TestSeatAgentFieldsSilent(t *testing.T) {
	t.Parallel()
	silent := func() (seatfacts.Facts, error) { return seatfacts.Facts{LastWorkBead: "gt-last"}, nil }
	unreadable := func() (session.SandboxRecord, bool, error) {
		return session.SandboxRecord{}, false, errors.New("unreadable")
	}
	bead := &beads.AgentFields{AgentState: "stuck", HookBead: "gt-bead-hook", Branch: "bead-branch"}
	for _, tc := range []struct {
		name string
		bead *beads.AgentFields
	}{
		{"the bead's fields unchanged", bead},
		{"nil bead fields stay nil", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := seatAgentFields(seatAgentFieldsTestSeat, silent, unreadable, tc.bead)
			if err != nil {
				t.Fatalf("seatAgentFields() error = %v, want nil", err)
			}
			if got != tc.bead {
				t.Errorf("seatAgentFields() = %+v, want the bead's own %+v", got, tc.bead)
			}
		})
	}
}

// TestSeatAgentFieldsRefused: an unreadable intent record or sandbox record
// returns no fields and an error naming the seat.
func TestSeatAgentFieldsRefused(t *testing.T) {
	t.Parallel()
	readErr := errors.New("record unreadable")
	bead := &beads.AgentFields{AgentState: "working", HookBead: "gt-bead-hook"}
	for _, tc := range []struct {
		name       string
		facts      seatfacts.Facts
		factsErr   error
		sandboxErr error
	}{
		{"an unreadable intent record", seatfacts.Facts{}, readErr, nil},
		{"an unreadable sandbox record", seatfacts.Facts{TurnState: "done"}, nil, readErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := seatAgentFields(seatAgentFieldsTestSeat, func() (seatfacts.Facts, error) { return tc.facts, tc.factsErr },
				func() (session.SandboxRecord, bool, error) { return session.SandboxRecord{}, false, tc.sandboxErr }, bead)
			if got != nil {
				t.Errorf("seatAgentFields() = %+v, want nil fields", got)
			}
			if err == nil || !errors.Is(err, readErr) || !strings.Contains(err.Error(), seatAgentFieldsTestSeat) {
				t.Fatalf("seatAgentFields() error = %v, want the read's error naming %s", err, seatAgentFieldsTestSeat)
			}
		})
	}
}
