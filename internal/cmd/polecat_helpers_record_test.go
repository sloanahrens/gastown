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
	"github.com/steveyegge/gastown/internal/testutil/seatrecord"
)

// TestPolecatSafetyRecordSame: a working, a done and a stuck seat gives the same
// blocked answer and reasons whether its facts are read from its intent record
// or injected as the same fields (gt-u955yi).
func TestPolecatSafetyRecordSame(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"working", "done", "stuck"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			record := polecatSafetyRun(t, state, nil)
			injected := polecatSafetyRun(t, "", func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error) {
				return &beads.AgentFields{AgentState: state, HookBead: "gt-work", CleanupStatus: "clean"}, nil
			})
			if !record.Blocked || injected.Blocked != record.Blocked || !reflect.DeepEqual(injected.Reasons, record.Reasons) {
				t.Errorf("injected = blocked %v reasons %q, record = blocked %v reasons %q, want the same refusal", injected.Blocked, injected.Reasons, record.Blocked, record.Reasons)
			}
		})
	}
}

// polecatSafetyRun runs the pre-nuke safety check on seat ember holding the open
// bead gt-work. A non-empty state writes the seat's intent record; a set
// seatFields answers its fields from the injected read instead.
func polecatSafetyRun(t *testing.T, state string, seatFields func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error)) *SafetyCheckResult {
	town := t.TempDir()
	r := &rig.Rig{Name: "gastown", Path: filepath.Join(town, "gastown")}
	bd := mrlessBeads{beadsfake.New()}
	bd.Seed(beads.Issue{ID: "gt-work", Title: "work"})
	if state != "" {
		seatrecord.Write(t, town, "gastown", "ember", seatrecord.Fields{AgentState: state, HookBead: "gt-work", CleanupStatus: "clean"})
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

// TestCheckPolecatSafetyClearsAHookAssignedElsewhere: a seat whose recorded
// hook names a bead another seat now holds is not refused for the hook. The
// assignment moved after the hook was recorded, so nuking the seat destroys no
// work of its own, and the hook reads stale rather than absent (gt-yu895w).
func TestCheckPolecatSafetyClearsAHookAssignedElsewhere(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	r := &rig.Rig{Name: "gastown", Path: filepath.Join(town, "gastown")}
	bd := mrlessBeads{beadsfake.New()}
	bd.Seed(beads.Issue{ID: "gt-work", Title: "work", Status: string(beads.IssueStatusHooked), Assignee: "gastown/polecats/nux"})
	seatrecord.Write(t, town, "gastown", "ember", seatrecord.Fields{AgentState: "done", HookBead: "gt-work", CleanupStatus: "clean"})
	env := sandboxSeatEnv{probe: func(string, string) (polecat.LiveGitState, bool) { return polecat.LiveGitState{}, false }}
	get := func(string) (*polecat.Polecat, error) { return nil, nil }

	result := checkPolecatSafetyWith("gastown", "ember", r, get, bd, env)

	if result.Blocked || len(result.Reasons) != 0 {
		t.Fatalf("blocked = %v reasons = %q, want no refusal", result.Blocked, result.Reasons)
	}
	if result.HookBead != "gt-work" || !result.HookStale {
		t.Errorf("HookBead = %q HookStale = %v, want gt-work and stale", result.HookBead, result.HookStale)
	}
}

// TestAgentBeadRetireSafetyCheckIgnoresAgentBead: a seat whose intent record is
// silent is not refused by the agent bead beside it. The bead says
// cleanup_status unpushed, which refused the nuke when the check read it; the
// silent record now falls through to the git check, and with no polecat to
// measure that check adds no refusal (agent bead retirement).
func TestAgentBeadRetireSafetyCheckIgnoresAgentBead(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	r := &rig.Rig{Name: "gastown", Path: filepath.Join(town, "gastown")}
	bd := mrlessBeads{beadsfake.New()}
	id := polecatBeadIDForRig(r, "gastown", "ember")
	bd.Seed(beads.Issue{ID: id, Title: id, Type: "agent", Description: beads.FormatAgentDescription(id, &beads.AgentFields{
		RoleType: "polecat", Rig: "gastown", AgentState: "done", CleanupStatus: string(polecat.CleanupUnpushed),
	})})
	env := sandboxSeatEnv{probe: func(string, string) (polecat.LiveGitState, bool) { return polecat.LiveGitState{}, false }}
	get := func(string) (*polecat.Polecat, error) { return nil, nil }

	result := checkPolecatSafetyWith("gastown", "ember", r, get, bd, env)

	if result.Blocked || len(result.Reasons) != 0 || result.CleanupStatus != "" {
		t.Errorf("blocked = %v reasons = %q cleanup_status = %q, want no refusal and no cleanup_status read from the agent bead", result.Blocked, result.Reasons, result.CleanupStatus)
	}
}
