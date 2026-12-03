package daemon

import (
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/seatfacts"
)

// A sandbox seat's host worktree is a stale leftover, so patrol's git state for
// it comes from the gateway, never from the host probe (gt-b4waf): a sandbox
// the gateway says is gone reads clean (what was pushed is what survived), a
// running one and a gateway that cannot be asked are unknown, and none of them
// reaches the host worktree. A host seat still goes through the probe. A seat
// whose classification cannot be read is unknown too, and never probed.
func TestPatrolScanGitStateOfASandboxSeat(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		agent     string
		agentErr  error
		exists    bool
		existsErr error
		wantErr   string // substring of the error; "" for an answer
		wantProbe bool
	}{
		{
			name:  "sandbox_gone_reads_clean",
			agent: "deepseek-flash-sandbox",
		},
		{
			name:    "sandbox_running_is_unknown",
			agent:   "deepseek-flash-sandbox",
			exists:  true,
			wantErr: "running sandbox",
		},
		{
			name:      "gateway_error_is_unknown",
			agent:     "deepseek-flash-sandbox",
			existsErr: errors.New("connection refused"),
			wantErr:   "connection refused",
		},
		{
			name:      "host_seat_is_probed",
			agent:     "deepseek-flash",
			wantProbe: true,
		},
		{
			name:     "unreadable_record_is_unknown_and_never_probed",
			agentErr: errors.New("record down"),
			wantErr:  "record down",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			writeTownFile(t, town, "settings/config.json", staleHookSettings)
			probed := false
			var asked []string
			h := &patrolScanHost{
				d: &Daemon{config: &Config{TownRoot: town}},
				// The seat's agent is the intent record's, never an agent bead's.
				seatFacts: func(string, intent.Seat) (seatfacts.Facts, error) {
					return seatfacts.Facts{Agent: tt.agent}, tt.agentErr
				},
				gitState: func(string) polecat.LiveGitState {
					probed = true
					// The stale worktree of a sandbox seat: one commit that only the sandbox
					// ever pushed from.
					return polecat.LiveGitState{Source: polecat.GitStateSourceLive, Branch: "polecat/x/gt-a+x", UnpushedCommits: 1}
				},
				sandboxExists: func(gateway, name string) (bool, error) {
					asked = append(asked, gateway+"|"+name)
					return tt.exists, tt.existsErr
				},
			}
			if tt.wantProbe {
				// A host seat's worktree, found the way the probe path finds it.
				writeTownFile(t, town, staleHookRig+"/polecats/"+staleHookPolecat+"/.git", "gitdir: /elsewhere\n")
			}

			got, err := h.GitState(staleHookRig, staleHookPolecat)

			if probed != tt.wantProbe {
				t.Fatalf("host probe ran = %v, want %v", probed, tt.wantProbe)
			}
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("GitState error = %v, want one naming %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("GitState: %v", err)
			}
			wantUnpushed := 0
			if tt.wantProbe {
				wantUnpushed = 1
			}
			if got.UnpushedCommits != wantUnpushed || got.Dirty || got.StashCount != 0 {
				t.Errorf("GitState = %+v, want unpushed %d and nothing else", got, wantUnpushed)
			}
			if tt.agent == "deepseek-flash-sandbox" && (len(asked) != 1 || asked[0] != "gw1|"+staleHookSession) {
				t.Errorf("gateway asked %v, want one question about %s on gw1", asked, staleHookSession)
			}
		})
	}
}
