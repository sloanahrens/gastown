package townstatus

import (
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/seatfacts"
)

// TestAgentsNoPolecatMute pins the overseer ruling of 2026-12-01: town status
// reads no notification level from a polecat's agent bead, so gt status and
// its JSON show none.
func TestAgentsNoPolecatMute(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	r, alphaID, _ := recordRig(t, townRoot, []string{"alpha"})
	agentBeads := map[string]*beads.Issue{alphaID: {ID: alphaID, AgentState: "idle", Description: "notification_level: muted"}}
	read := func(string, intent.Seat) (seatfacts.Facts, error) { return seatfacts.Facts{}, nil }
	a := discoverRecordAgents(t, r, nil, agentBeads, nil, read)[0]
	if a.NotificationLevel != "" {
		t.Errorf("notification level = %q, want none for a polecat", a.NotificationLevel)
	}
}

// TestAgentsNoPolecatMuteOtherRole: a muted crew agent still shows muted, so
// the ruling leaves every other role alone.
func TestAgentsNoPolecatMuteOtherRole(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	r, _, crewID := recordRig(t, townRoot, nil)
	agentBeads := map[string]*beads.Issue{crewID: {ID: crewID, AgentState: "running", Description: "notification_level: muted"}}
	read := func(_ string, s intent.Seat) (seatfacts.Facts, error) {
		t.Errorf("read the record for %v, want a non-polecat role left alone", s)
		return seatfacts.Facts{}, nil
	}
	a := discoverRecordAgents(t, r, []string{"max"}, agentBeads, nil, read)[0]
	if a.NotificationLevel != beads.NotifyMuted {
		t.Errorf("notification level = %q, want %q from the agent bead", a.NotificationLevel, beads.NotifyMuted)
	}
}
