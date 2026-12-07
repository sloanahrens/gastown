package cmd

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/testutil/seatrecord"
	"github.com/stretchr/testify/assert"
)

const submittedSeatNote = "gt-work is submitted for landing; the daemon records the cleanup status at the landing, so leave the seat"

// The Note needs a missing cleanup_status and a submitted hook; each row breaks one.
func TestNukeSubmittedNote(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, cleanup string
		labels        []string
		wantNote      string
		wantReasons   []string
	}{
		{name: "submitted hook with missing status", labels: []string{land.LabelReadyToLand}, wantNote: submittedSeatNote, wantReasons: []string{"cleanup_status=<missing>"}},
		{name: "unsubmitted hook with missing status", wantReasons: []string{"cleanup_status=<missing>", "hook_bead=gt-work status=open"}},
		{name: "submitted hook with clean status", cleanup: "clean", labels: []string{land.LabelReadyToLand}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			r := &rig.Rig{Name: "gastown", Path: filepath.Join(town, "gastown")}
			fake := mrlessBeads{beadsfake.New()}
			seatrecord.Write(t, town, "gastown", "ember", seatrecord.Fields{
				AgentState: "done", HookBead: "gt-work", Agent: sandboxSeatAgent, LastSourceIssue: "gt-work", CleanupStatus: tt.cleanup,
			})
			if _, err := fake.Create(beads.CreateOptions{ID: "gt-work", Title: "work", Priority: 2, Labels: tt.labels}); err != nil {
				t.Fatal(err)
			}
			env := sandboxSeatEnv{
				probe: func(string, string) (polecat.LiveGitState, bool) {
					return polecat.SandboxSeatGitState("polecat/ember/gt-a+x", false, nil, "gt-ember"), true
				},
				hostGitState: gatewayOnlySeat,
				remoteBranch: func(string, string) (bool, error) { return true, nil },
			}
			get := func(string) (*polecat.Polecat, error) {
				return &polecat.Polecat{Name: "ember", Branch: "polecat/ember/gt-a+x", ClonePath: filepath.Join(town, "gastown", "polecats", "ember", "gastown")}, nil
			}

			result := checkPolecatSafetyWith("gastown", "ember", r, get, fake, env)
			assert.Equal(t, tt.wantNote, result.Note, "Note")
			assert.Equal(t, tt.wantReasons, result.Reasons, "Reasons")

			var dry, refusal bytes.Buffer
			displayDryRunSafetyCheckTo(&dry, polecatTarget{rigName: "gastown", polecatName: "ember", r: r}, result, dryRunSafetyReads{get: get, bd: fake})
			displaySafetyCheckBlockedTo(&refusal, []*SafetyCheckResult{result})
			assert.Equal(t, tt.wantNote != "", strings.Contains(dry.String(), submittedSeatNote), "dry run prints the Note")
			assert.Equal(t, tt.wantNote != "", strings.Contains(refusal.String(), submittedSeatNote), "refusal prints the Note")
		})
	}
}
