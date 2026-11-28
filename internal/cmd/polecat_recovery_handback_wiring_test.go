package cmd

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/polecat"
)

// A paused seat whose blocked hook went back to the queue is not hook-still-set:
// check-recovery reads the same handback the nuke gate does, so it stops
// reporting work the seat no longer holds. A spawning seat carries the same
// hook from spawn until its sling claim, so it keeps the blocker — a rule on the
// bead alone would clear a seat that is still starting (gt-srtykn).
func TestCheckRecoveryHandedBackHook(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		agentState beads.AgentState
		wantHook   bool
	}{
		{"paused seat with an open unassigned hook has no hook blocker", beads.AgentStatePaused, false},
		{"spawning seat with the same bead keeps the hook blocker", beads.AgentStateSpawning, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			r := rigWithBareRepo(t, town)
			db := mrlessBeads{beadsfake.New()}
			agentID := polecatBeadIDForRig(r, "gastown", "ember")
			branch := "polecat/ember/gt-work+x"
			if _, err := db.Create(beads.CreateOptions{
				ID: agentID, Title: agentID, Labels: []string{"gt:agent"}, Priority: -1,
				Description: beads.FormatAgentDescription(agentID, &beads.AgentFields{
					RoleType: "polecat", Rig: "gastown", AgentState: string(tt.agentState),
					CleanupStatus: string(polecat.CleanupClean), Branch: branch, HookBead: "gt-work",
				}),
			}); err != nil {
				t.Fatal(err)
			}
			// The hooked bead is open and assigned to no one: the queue took it
			// back, which is the state a spawn record leaves too.
			if _, err := db.Create(beads.CreateOptions{ID: "gt-work", Title: "work", Priority: 2}); err != nil {
				t.Fatal(err)
			}
			p := &polecat.Polecat{
				Name: "ember", State: polecat.StateIdle, Branch: branch,
				ClonePath: filepath.Join(town, "gastown", "polecats", "ember", "gastown"),
			}
			env := sandboxSeatEnv{
				probe: func(string, string) (polecat.LiveGitState, bool) {
					return polecat.SandboxSeatGitState(branch, false, nil, "gt-ember"), true
				},
				hostGitState: gatewayOnlySeat,
				remoteBranch: func(_, _ string) (bool, error) { return true, nil },
			}

			status := checkRecoveryForPolecatWith(env, db, nil, r, "gastown", "ember", p, false)

			hookBlocker := strings.Contains(strings.Join(status.Blockers, "\n"), "has work on hook (gt-work)")
			if hookBlocker != tt.wantHook {
				t.Errorf("hook-still-set blocker = %v, want %v (verdict %s blockers %v)", hookBlocker, tt.wantHook, status.Verdict, status.Blockers)
			}
			if !tt.wantHook && !status.SafeToNuke {
				t.Errorf("a paused seat whose hook was handed back is not safe to nuke (verdict %s blockers %v)", status.Verdict, status.Blockers)
			}
		})
	}
}
