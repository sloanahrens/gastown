package cmd

import (
	"bytes"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/townstatus"
)

// TestAgentBeadRetireStatusMute: gt status shows no muted marker and no DND
// line for any role, because it no longer reads a notification level from an
// agent bead (gt-lrb0sc). This supersedes TestPolecatNoMute and
// TestPolecatNoMuteOtherRole: the marker they pinned is gone for every role,
// not only for a polecat.
func TestAgentBeadRetireStatusMute(t *testing.T) {
	t.Parallel()

	agent := townstatus.AgentRuntime{
		Name:              "max",
		Address:           "gastown/crew/max",
		Role:              constants.RoleCrew,
		Running:           true,
		NotificationLevel: beads.NotifyMuted,
	}
	if ind := buildStatusIndicator(agent); strings.Contains(ind, "🔕") {
		t.Errorf("indicator = %q, want no muted marker", ind)
	}

	var details bytes.Buffer
	renderAgentDetails(&details, agent, "", nil, t.TempDir())
	if strings.Contains(details.String(), "notify:") {
		t.Errorf("details = %q, want no notify line", details.String())
	}

	status := townstatus.TownStatus{
		Name:     "gt",
		Location: t.TempDir(),
		DND: &townstatus.DNDInfo{
			Enabled: true,
			Level:   beads.NotifyMuted,
			Agent:   "hq-deacon",
		},
	}
	var out bytes.Buffer
	if err := outputStatusText(&out, status); err != nil {
		t.Fatalf("outputStatusText error: %v", err)
	}
	if strings.Contains(out.String(), "DND:") || strings.Contains(out.String(), "🔕") {
		t.Errorf("status = %q, want no DND or muted marker", out.String())
	}
}
