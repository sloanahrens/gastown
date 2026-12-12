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
// seatFields answers its fields from the injected read instead; an opts row
// answers the polecat lookup and its clone's git state.
func polecatSafetyRun(t *testing.T, state string, seatFields func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error), opts ...safetyRunSeat) *SafetyCheckResult {
	t.Helper()
	town := t.TempDir()
	r := &rig.Rig{Name: "gastown", Path: filepath.Join(town, "gastown")}
	bd := mrlessBeads{beadsfake.New()}
	bd.Seed(beads.Issue{ID: "gt-work", Title: "work"})
	if state != "" {
		seatrecord.Write(t, town, "gastown", "ember", seatrecord.Fields{AgentState: state, HookBead: "gt-work", CleanupStatus: "clean"})
	}
	get := func(string) (*polecat.Polecat, error) { return nil, nil }
	env := sandboxSeatEnv{probe: func(string, string) (polecat.LiveGitState, bool) { return polecat.LiveGitState{}, false }, seatFields: seatFields}
	if len(opts) > 0 {
		if opts[0].get != nil {
			get = opts[0].get
		}
		env.gitState = opts[0].gitState
	}
	return checkPolecatSafetyWith("gastown", "ember", r, get, bd, env)
}

// safetyRunSeat models a seat that exists on disk for polecatSafetyRun: get
// answers the polecat lookup and gitState the state its clone reports.
type safetyRunSeat struct {
	get      func(string) (*polecat.Polecat, error)
	gitState func(worktreePath string) (*GitState, error)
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

// TestPolecatSafetyNoRecordNoPolecatRefuses: a seat with no intent record and
// no polecat directory leaves the check nothing to read, so it refuses rather
// than reading that as clear. The same absent record beside a clean polecat
// still falls through to the git check (gt-3gdprg).
func TestPolecatSafetyNoRecordNoPolecatRefuses(t *testing.T) {
	t.Parallel()
	const want = "no such seat: no seat record and no polecat directory, so no check read anything"
	tests := []struct {
		name   string
		opts   safetyRunSeat
		reason string // the single reason wanted; "" wants no refusal
	}{
		{name: "no seat record and no polecat", reason: want},
		{
			name: "polecat directory exists, record absent",
			opts: safetyRunSeat{
				get: func(string) (*polecat.Polecat, error) {
					return &polecat.Polecat{Name: "ember", ClonePath: t.TempDir()}, nil
				},
				gitState: func(string) (*GitState, error) { return &GitState{Clean: true}, nil },
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := polecatSafetyRun(t, "", nil, tt.opts)
			if tt.reason == "" {
				if result.Blocked || len(result.Reasons) != 0 {
					t.Fatalf("blocked = %v reasons = %q, want no refusal", result.Blocked, result.Reasons)
				}
				return
			}
			if !result.Blocked || len(result.Reasons) != 1 || result.Reasons[0] != tt.reason {
				t.Fatalf("blocked = %v reasons = %q, want exactly [%s]", result.Blocked, result.Reasons, tt.reason)
			}
		})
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

// TestCheckPolecatSafetyRefusesAHookAssignedToThisSeat: a recorded hook naming
// a bead this seat still holds refuses the nuke, so that bead's work is not
// destroyed. The same bead assigned elsewhere is cleared above (gt-yu895w).
func TestCheckPolecatSafetyRefusesAHookAssignedToThisSeat(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	r := &rig.Rig{Name: "gastown", Path: filepath.Join(town, "gastown")}
	bd := mrlessBeads{beadsfake.New()}
	bd.Seed(beads.Issue{ID: "gt-work", Title: "work", Status: string(beads.IssueStatusHooked), Assignee: "gastown/polecats/ember"})
	seatrecord.Write(t, town, "gastown", "ember", seatrecord.Fields{AgentState: "done", HookBead: "gt-work", CleanupStatus: "clean"})
	env := sandboxSeatEnv{probe: func(string, string) (polecat.LiveGitState, bool) { return polecat.LiveGitState{}, false }}
	get := func(string) (*polecat.Polecat, error) { return nil, nil }

	result := checkPolecatSafetyWith("gastown", "ember", r, get, bd, env)

	want := []string{"hook_bead=gt-work status=hooked"}
	if !result.Blocked || !reflect.DeepEqual(result.Reasons, want) {
		t.Fatalf("blocked = %v reasons = %q, want exactly %q", result.Blocked, result.Reasons, want)
	}
}

// TestCheckPolecatSafetyStaleCleanupHook: a sandbox seat whose cleanup_status
// reads has_unpushed, whose last source issue is closed and whose sandbox
// answers live and clean is not refused for a hook another seat now holds. The
// same hook assigned to this seat still refuses it (gt-yu895w).
func TestCheckPolecatSafetyStaleCleanupHook(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name          string
		assignee      string
		wantReasons   []string
		wantHookStale bool
	}{
		{
			name:          "hook assigned to another seat adds no refusal",
			assignee:      "gastown/polecats/nux",
			wantHookStale: true,
		},
		{
			name:        "hook assigned to this seat is refused",
			assignee:    "gastown/polecats/ember",
			wantReasons: []string{"cleanup_status=has_unpushed", "hook_bead=gt-work status=hooked"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			r := &rig.Rig{Name: "gastown", Path: filepath.Join(town, "gastown")}
			bd := mrlessBeads{beadsfake.New()}
			bd.Seed(beads.Issue{ID: "gt-src", Title: "source", Status: string(beads.StatusClosed)})
			bd.Seed(beads.Issue{ID: "gt-work", Title: "work", Status: string(beads.IssueStatusHooked), Assignee: tt.assignee})
			// The seat recorded a branch that origin still holds, so the sandbox
			// lost-work check reads its work as preserved rather than unknown.
			seat := &beads.AgentFields{AgentState: "done", HookBead: "gt-work", CleanupStatus: string(polecat.CleanupUnpushed), LastSourceIssue: "gt-src", Branch: "polecat/ember/gt-src"}
			env := sandboxSeatEnv{
				probe: func(string, string) (polecat.LiveGitState, bool) {
					return polecat.LiveGitState{Source: polecat.GitStateSourceLive}, true
				},
				hostGitState: func(gone polecat.LiveGitState, _, _, _ string) polecat.LiveGitState { return gone },
				remoteBranch: func(string, string) (bool, error) { return true, nil },
				seatFields: func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error) {
					return seat, nil
				},
			}
			get := func(string) (*polecat.Polecat, error) { return nil, nil }

			result := checkPolecatSafetyWith("gastown", "ember", r, get, bd, env)

			if !reflect.DeepEqual(result.Reasons, tt.wantReasons) || result.HookStale != tt.wantHookStale {
				t.Errorf("reasons = %q hook stale = %v, want reasons %q hook stale %v", result.Reasons, result.HookStale, tt.wantReasons, tt.wantHookStale)
			}
		})
	}
}

// TestAgentBeadRetireSafetyCheckIgnoresAgentBead: a seat whose intent record is
// silent is not refused by the agent bead beside it. The bead says
// cleanup_status unpushed, which refused the nuke when the check read it; the
// silent record now falls through to the git check, and a polecat whose clone
// is clean adds no refusal (agent bead retirement).
func TestAgentBeadRetireSafetyCheckIgnoresAgentBead(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	r := &rig.Rig{Name: "gastown", Path: filepath.Join(town, "gastown")}
	bd := mrlessBeads{beadsfake.New()}
	id := polecatBeadIDForRig(r, "gastown", "ember")
	bd.Seed(beads.Issue{ID: id, Title: id, Type: "agent", Description: beads.FormatAgentDescription(id, &beads.AgentFields{
		RoleType: "polecat", Rig: "gastown", AgentState: "done", CleanupStatus: string(polecat.CleanupUnpushed),
	})})
	env := sandboxSeatEnv{
		probe:    func(string, string) (polecat.LiveGitState, bool) { return polecat.LiveGitState{}, false },
		gitState: func(string) (*GitState, error) { return &GitState{Clean: true}, nil },
	}
	get := func(string) (*polecat.Polecat, error) {
		return &polecat.Polecat{Name: "ember", ClonePath: t.TempDir()}, nil
	}

	result := checkPolecatSafetyWith("gastown", "ember", r, get, bd, env)

	if result.Blocked || len(result.Reasons) != 0 || result.CleanupStatus != "" {
		t.Errorf("blocked = %v reasons = %q cleanup_status = %q, want no refusal and no cleanup_status read from the agent bead", result.Blocked, result.Reasons, result.CleanupStatus)
	}
}
