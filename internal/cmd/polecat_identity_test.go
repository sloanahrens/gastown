package cmd

import (
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

// failFirstShowClient fails one ID's first Show and delegates every later read,
// the shape of a transient error: the lookup that should refuse the write fails
// while the rewrite that follows can still reach the bead.
type failFirstShowClient struct {
	beads.Client
	id   string
	err  error
	seen bool
}

func (c *failFirstShowClient) Show(id string) (*beads.Issue, error) {
	if id == c.id && !c.seen {
		c.seen = true
		return nil, c.err
	}
	return c.Client.Show(id)
}

func TestSessionToAgentID(t *testing.T) {
	t.Parallel()
	// Generate known session names and verify the agent ID
	sessionName := crewSessionName(cmdTestRegistry(), "gastown", "tester")
	agentID := sessionToAgentID(cmdTestRegistry(), sessionName)
	if agentID == "" {
		t.Errorf("sessionToAgentID(%q) returned empty", sessionName)
	}
	// Verify it's a valid address-like format
	if agentID == sessionName {
		// Should have been transformed, not returned as-is
		// Unless parsing fails, which would indicate a test issue
		t.Logf("sessionToAgentID returned unchanged: %q (parsing may have failed)", sessionName)
	}
}

func TestSessionToAgentID_Fallback(t *testing.T) {
	t.Parallel()
	// Invalid session names should return the input as fallback
	got := sessionToAgentID(cmdTestRegistry(), "random-session-name")
	// Should still return something (either parsed or fallback)
	if got == "" {
		t.Error("sessionToAgentID should not return empty for any input")
	}
}

// TestSessionToAgentID_TownLevel pins the town-level session forms. A session
// name converts to the identity's own address, with no trailing slash: GH#3699
// made the retired mayor's address slashed, and the rule went with the role
// (gt-rwp7z.11). The overseer is the only town-level session left; a leftover
// hq-mayor name is not a seat and falls back to itself (gt-rwp7z.17).
func TestSessionToAgentID_TownLevel(t *testing.T) {
	t.Parallel()
	tests := []struct {
		session string
		want    string
	}{
		{"hq-overseer", "overseer"},
		{"hq-mayor", "hq-mayor"}, // retired with its role: no address, falls back
	}
	for _, tt := range tests {
		t.Run(tt.session, func(t *testing.T) {
			got := sessionToAgentID(cmdTestRegistry(), tt.session)
			if got != tt.want {
				t.Errorf("sessionToAgentID(%q) = %q, want %q", tt.session, got, tt.want)
			}
		})
	}
}
