package cmd

import (
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/polecat"
)

// TestPolecatRecoveryRecord: a seat recorded only in its intent record is
// judged with the record's cleanup status and work bead (gt-y45njq).
func TestPolecatRecoveryRecord(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	r := rigWithBareRepo(t, town)
	if _, err := intent.Update(town, intent.Seat{Rig: "gastown", Role: "polecat", Name: "ember"}, func(rec *intent.Record) error {
		rec.TurnState, rec.CleanupStatus = "done", string(polecat.CleanupUnpushed)
		rec.WorkBead, rec.LastWorkBead = "gt-work", "gt-work"
		return nil
	}); err != nil {
		t.Fatalf("writing the intent record: %v", err)
	}
	env := sandboxSeatEnv{
		probe: func(string, string) (polecat.LiveGitState, bool) {
			return polecat.SandboxSeatGitState("", false, nil, "gt-ember"), true
		},
		hostGitState: gatewayOnlySeat,
	}
	p := &polecat.Polecat{Name: "ember", State: polecat.StateDone}
	status := checkRecoveryForPolecatWith(env, mrlessBeads{beadsfake.New()}, nil, r, "gastown", "ember", p, false)
	if status.CleanupStatus != polecat.CleanupUnpushed {
		t.Errorf("cleanup status = %q, want the record's unpushed (verdict %s, blockers %v)", status.CleanupStatus, status.Verdict, status.Blockers)
	}
	if status.Issue != "gt-work" {
		t.Errorf("issue = %q, want the record's work bead (verdict %s)", status.Issue, status.Verdict)
	}
}

// TestPolecatRecoveryRecordUnreadable: an unreadable intent record blocks the
// seat instead of reading as safe to nuke (gt-y45njq).
func TestPolecatRecoveryRecordUnreadable(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	r := rigWithBareRepo(t, town)
	readErr := errors.New("the record cannot be parsed")
	env := sandboxSeatEnv{seatFields: func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error) { return nil, readErr }}
	p := &polecat.Polecat{Name: "ember", State: polecat.StateDone}
	status := checkRecoveryForPolecatWith(env, mrlessBeads{beadsfake.New()}, nil, r, "gastown", "ember", p, false)
	if status.SafeToNuke || !status.NeedsRecovery {
		t.Errorf("an unreadable record is safe_to_nuke=%v needs_recovery=%v, want a refusal", status.SafeToNuke, status.NeedsRecovery)
	}
	if want := "seat_record lookup_error: " + readErr.Error(); !strings.HasPrefix(status.Reason, want) {
		t.Errorf("reason = %q, want it to start %q", status.Reason, want)
	}
}
