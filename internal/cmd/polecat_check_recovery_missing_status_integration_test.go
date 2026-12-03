//go:build integration

package cmd

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/rig"
)

// TestIntegrationCheckRecoveryMissingCleanupStatusEscape is the cmd-level test
// for the gt-ui2x escape (gt-2ugv): an agent bead that was read but never
// recorded a cleanup_status may clear check-recovery's verdict once a live
// probe of its worktree and the bead's own facts prove nothing is at risk.
// The full check answers the seat's facts from its intent record and reads no
// agent bead, so the escape's agent-bead-read precondition never holds for a
// record: a missing cleanup_status on a record answer keeps blocking, and the
// escape belongs to the agent-bead list path only.
// The escape's unit tests (ResolveIgnoreCleanupStatus, NewWorkstateInput) and
// the `gt polecat list` end-to-end table both pass with the escape wired wrong
// in checkRecoveryForPolecatWith, the body the fact-gathering `gt polecat nuke`
// and the witness read the verdict from. So this drives
// checkRecoveryForPolecatWith itself with each row's record, a real worktree and
// a beadsfake database, and pins that a record answer never clears the missing
// status while every other blocker still holds.
func TestIntegrationCheckRecoveryMissingCleanupStatusEscape(t *testing.T) {
	t.Parallel()

	const (
		rigName     = "gastown"
		polecatName = "topaz"
		branch      = "polecat/topaz"
		sourceID    = "gt-src1"
		mrID        = "gt-wisp-mr1"
	)

	// A polecat worktree cut from origin/main with the work on it: branch at
	// the main tip, nothing uncommitted, nothing stashed, nothing unpushed.
	cleanWorktree := func(t *testing.T) string {
		t.Helper()
		repo := setupGitStateRemoteRepo(t)
		runGitCmd(t, repo, "switch", "-c", branch, "main")
		return repo
	}
	dirtyWorktree := func(t *testing.T) string {
		t.Helper()
		repo := cleanWorktree(t)
		writeTestFile(t, filepath.Join(repo, "wip.txt"), "uncommitted work\n")
		return repo
	}
	unpushedWorktree := func(t *testing.T) string {
		t.Helper()
		repo := cleanWorktree(t)
		writeTestFile(t, filepath.Join(repo, "feature.txt"), "unpushed work\n")
		runGitCmd(t, repo, "add", "feature.txt")
		runGitCmd(t, repo, "commit", "-m", "unpushed work")
		return repo
	}

	tests := []struct {
		name     string
		worktree func(t *testing.T) string
		// record is the seat facts the intent record answers; nil means a
		// silent record (the old "absent agent bead"). A field left empty is
		// the description's "null".
		record      *beads.AgentFields
		sourceState string // status bd reports for sourceID
		wantSafe    bool
		wantVerdict string
		// wantIgnored: the escape fired — the missing status is named in a
		// diagnostic as ignored rather than left to veto the verdict.
		wantIgnored bool
	}{
		{
			// A record answer never opens the gt-ui2x escape: the record
			// reports no cleanup_status, the source is closed and the live
			// worktree is clean, and the seat still blocks because a record
			// leaves facts.AgentBeadRead false.
			name:        "missing status on a record answer with a clean live worktree still blocks",
			worktree:    cleanWorktree,
			record:      &beads.AgentFields{AgentState: "idle"},
			sourceState: "closed",
			wantVerdict: polecat.WorkstateVerdictNeedsRecovery,
		},
		{
			name:        "missing status with uncommitted work in the live worktree still blocks",
			worktree:    dirtyWorktree,
			record:      &beads.AgentFields{AgentState: "idle"},
			sourceState: "closed",
			wantVerdict: polecat.WorkstateVerdictNeedsRecovery,
		},
		{
			name:        "missing status with an unpushed commit in the live worktree still blocks",
			worktree:    unpushedWorktree,
			record:      &beads.AgentFields{AgentState: "idle"},
			sourceState: "closed",
			wantVerdict: polecat.WorkstateVerdictNeedsRecovery,
		},
		{
			// The record's hook_bead names a source that is still open: the
			// polecat holds live work, which a clean worktree does not disprove.
			name:        "missing status with a hook bead still open still blocks",
			worktree:    cleanWorktree,
			record:      &beads.AgentFields{AgentState: "idle", HookBead: "gt-src1"},
			sourceState: "open",
			wantVerdict: polecat.WorkstateVerdictNeedsRecovery,
		},
		{
			name:        "missing status with an active MR still pending still blocks",
			worktree:    cleanWorktree,
			record:      &beads.AgentFields{AgentState: "idle", ActiveMR: mrID},
			sourceState: "closed",
			wantVerdict: polecat.WorkstateVerdictNeedsRecovery,
		},
		{
			// gt-14a: a silent record answers no hook_bead or active_mr, so a
			// clean worktree alone must not clear it.
			name:        "a silent record is not cleared by a clean live worktree",
			worktree:    cleanWorktree,
			record:      nil,
			sourceState: "closed",
			wantVerdict: polecat.WorkstateVerdictNeedsRecovery,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := &rig.Rig{Name: rigName, Path: filepath.Join(t.TempDir(), rigName)}
			assignee := rigName + "/polecats/" + polecatName

			db := &recoveryDB{Fake: beadsfake.New()}
			db.Seed(
				beads.Issue{ID: sourceID, Title: "source", Status: tt.sourceState, Assignee: assignee},
				beads.Issue{ID: mrID, Title: "MR", Status: "open", Labels: []string{"gt:merge-request"}, Description: "branch: " + branch + "\nsource_issue: " + sourceID + "\ntarget: main\n"},
			)
			record := func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error) {
				return tt.record, nil
			}

			p := &polecat.Polecat{Name: polecatName, Rig: rigName, State: polecat.StateIdle, ClonePath: tt.worktree(t), Branch: branch, Issue: sourceID}
			status := checkRecoveryForPolecatWith(sandboxSeatEnv{seatFields: record}, db, r, rigName, polecatName, p, false)

			if status.SafeToNuke != tt.wantSafe || status.Verdict != tt.wantVerdict {
				t.Fatalf("SafeToNuke/Verdict = %v/%s, want %v/%s (status %+v)", status.SafeToNuke, status.Verdict, tt.wantSafe, tt.wantVerdict, status)
			}
			if !tt.wantSafe && status.Reusable {
				t.Errorf("Reusable = true for a polecat that must not clear (status %+v)", status)
			}
			ignored := strings.Contains(strings.Join(status.Diagnostics, ";"), "ignored_cleanup_status=")
			if ignored != tt.wantIgnored {
				t.Errorf("escape diagnostic present = %v, want %v (diagnostics %v)", ignored, tt.wantIgnored, status.Diagnostics)
			}
		})
	}
}

// recoveryDB is a beadsfake database with the merge-request lookup
// check-recovery reads. Its Client surface is the fake's: the agent-bead reads
// and writes go through the free functions (gt-7iwy0.4.7).
type recoveryDB struct{ *beadsfake.Fake }

func (db *recoveryDB) FindMRForBranchAny(branch string) (*beads.Issue, error) {
	mrs, err := db.List(beads.ListOptions{Label: "gt:merge-request", Status: "all", Priority: -1})
	if err != nil {
		return nil, err
	}
	for _, mr := range mrs {
		if strings.HasPrefix(mr.Description, "branch: "+branch+"\n") {
			return mr, nil
		}
	}
	return nil, nil
}
