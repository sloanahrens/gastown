package cmd

import (
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/rig"
)

// TestPolecatSafetyRecordSame: a working, a done and a stuck seat recorded only
// in its intent record gives the same blocked answer and reasons as the same
// facts on an agent bead (gt-u955yi).
func TestPolecatSafetyRecordSame(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"working", "done", "stuck"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			bead := polecatSafetyRun(t, state, nil)
			record := polecatSafetyRun(t, "", func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error) {
				return &beads.AgentFields{AgentState: state, HookBead: "gt-work", CleanupStatus: "clean"}, nil
			})
			if !bead.Blocked || record.Blocked != bead.Blocked || !reflect.DeepEqual(record.Reasons, bead.Reasons) {
				t.Errorf("record = blocked %v reasons %q, bead = blocked %v reasons %q, want the same refusal", record.Blocked, record.Reasons, bead.Blocked, bead.Reasons)
			}
		})
	}
}

// polecatSafetyRun runs the pre-nuke safety check on seat ember holding the open
// bead gt-work. A non-empty state records the seat on its agent bead; a set
// seatFields answers its fields from the intent record instead.
func polecatSafetyRun(t *testing.T, state string, seatFields func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error)) *SafetyCheckResult {
	town := t.TempDir()
	r := &rig.Rig{Name: "gastown", Path: filepath.Join(town, "gastown")}
	bd := mrlessBeads{beadsfake.New()}
	bd.Seed(beads.Issue{ID: "gt-work", Title: "work"})
	if state != "" {
		id := polecatBeadIDForRig(r, "gastown", "ember")
		bd.Seed(beads.Issue{ID: id, Title: id, Type: "agent", Description: beads.FormatAgentDescription(id, &beads.AgentFields{
			RoleType: "polecat", Rig: "gastown", AgentState: state, CleanupStatus: "clean", HookBead: "gt-work",
		})})
	}
	get := func(string) (*polecat.Polecat, error) { return nil, nil }
	env := sandboxSeatEnv{probe: func(string, string) (polecat.LiveGitState, bool) { return polecat.LiveGitState{}, false }, seatFields: seatFields}
	return checkPolecatSafetyWith("gastown", "ember", r, get, bd, env)
}

// TestPolecatSafetyRecordUnreadable: an unreadable intent record blocks the seat
// with a seat_record lookup_error reason even though the git-only fallback adds
// nothing (no polecat is measured): the fallback is not taken (gt-u955yi).
func TestPolecatSafetyRecordUnreadable(t *testing.T) {
	t.Parallel()
	readErr := errors.New("the record cannot be parsed")
	result := polecatSafetyRun(t, "", func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error) { return nil, readErr })
	want := "seat_record lookup_error: " + readErr.Error()
	if !result.Blocked || len(result.Reasons) != 1 || result.Reasons[0] != want {
		t.Fatalf("blocked = %v reasons = %q, want exactly [%s]", result.Blocked, result.Reasons, want)
	}
}
