package cmd

import (
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/testutil"
)

// TestUpNoPolecatMute: disableAgentDND reports no change and reads no agent bead
// for a polecat, so gt up prints no muted notice (overseer ruling 2026-12-01).
func TestUpNoPolecatMute(t *testing.T) {
	t.Parallel()
	townRoot := testutil.PrivateTempDir(t)
	read := false
	changed, err := disableAgentDND(townRoot, townRoot, envMap(map[string]string{"GT_ROLE": "gastown/polecats/ember"}),
		func(string) (string, error) { read = true; return beads.NotifyMuted, nil },
		func(string, string) error { t.Error("gt up wrote a polecat's agent bead"); return nil })
	if err != nil || changed || read {
		t.Errorf("changed = %v, err = %v, read = %v; want no change and no read", changed, err, read)
	}
}

// TestUpNoPolecatMuteOtherRole: a muted crew agent still resets to normal.
func TestUpNoPolecatMuteOtherRole(t *testing.T) {
	t.Parallel()
	townRoot := testutil.PrivateTempDir(t)
	var level string
	changed, err := disableAgentDND(townRoot, townRoot, envMap(map[string]string{"GT_ROLE": "gastown/crew/max"}),
		func(string) (string, error) { return beads.NotifyMuted, nil },
		func(_, l string) error { level = l; return nil })
	if err != nil || !changed || level != beads.NotifyNormal {
		t.Errorf("changed = %v, err = %v, level = %q; want a reset to normal", changed, err, level)
	}
}
