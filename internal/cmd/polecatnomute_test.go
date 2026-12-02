package cmd

import (
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/testutil"
	"github.com/steveyegge/gastown/internal/townstatus"
)

// TestPolecatNoMute pins the overseer ruling of 2026-12-01: gt status run by a
// polecat shows no DND line and reads no agent bead for its level, and a
// polecat agent line shows no muted marker.
func TestPolecatNoMute(t *testing.T) {
	t.Parallel()
	townRoot := testutil.PrivateTempDir(t)
	read := false
	dnd := detectDNDStatus(townRoot, townRoot, envMap(map[string]string{"GT_ROLE": "gastown/polecats/ember"}), func(string) (string, error) {
		read = true
		return beads.NotifyMuted, nil
	})
	if dnd != nil || read {
		t.Fatalf("DND = %+v, read = %v; want nil and no agent-bead read", dnd, read)
	}
	agent := townstatus.AgentRuntime{Name: "ember", Address: "gastown/ember", Role: constants.RolePolecat, Running: true, NotificationLevel: beads.NotifyMuted}
	if ind := buildStatusIndicator(agent); strings.Contains(ind, "🔕") {
		t.Errorf("indicator = %q, want no muted marker", ind)
	}
	var buf strings.Builder
	renderAgentDetails(&buf, agent, "", nil, townRoot)
	if strings.Contains(buf.String(), "notify:") {
		t.Errorf("details = %q, want no muted line", buf.String())
	}
}

// TestPolecatNoMuteOtherRole: a muted crew agent still shows muted.
func TestPolecatNoMuteOtherRole(t *testing.T) {
	t.Parallel()
	townRoot := testutil.PrivateTempDir(t)
	dnd := detectDNDStatus(townRoot, townRoot, envMap(map[string]string{"GT_ROLE": "gastown/crew/max"}), func(string) (string, error) {
		return beads.NotifyMuted, nil
	})
	if dnd == nil || !dnd.Enabled {
		t.Fatalf("DND = %+v, want enabled", dnd)
	}
	agent := townstatus.AgentRuntime{Name: "max", Address: "gastown/crew/max", Role: constants.RoleCrew, Running: true, NotificationLevel: beads.NotifyMuted}
	if ind := buildStatusIndicator(agent); !strings.Contains(ind, "🔕") {
		t.Errorf("indicator = %q, want the muted marker", ind)
	}
}
