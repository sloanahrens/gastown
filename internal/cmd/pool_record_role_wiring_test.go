package cmd

import (
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/session"
)

// TestPoolLiveCountsARecordedSeat is gt-6kt14o: the occupancy read gt pool show
// and the dashboard strip take over a sandboxed seat. Its GT_ROLE cannot be
// read through the sandbox (the dashboard's pod has no openshell gateway), so
// poolLiveForBatch answers the role from the seat's sandbox record and counts
// the seat live — not as the dead-hooked seat the failed session would
// otherwise leave behind.
func TestPoolLiveCountsARecordedSeat(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	writeTestRigsConfig(t, town, "gastown")
	ts := config.NewTownSettings()
	ts.PolecatPool = seatPool("deepseek-flash", 3)
	if err := config.SaveTownSettings(config.TownSettingsPath(town), ts); err != nil {
		t.Fatalf("SaveTownSettings: %v", err)
	}

	const sessionName, polecatName = "gt-nux", "nux"
	if err := session.WriteSandboxRecord(town, session.SandboxRecord{Session: sessionName, Rig: "gastown", Polecat: polecatName}); err != nil {
		t.Fatalf("WriteSandboxRecord: %v", err)
	}
	writeTownPolecatDir(t, town, "gastown", polecatName)
	db := beadsfake.New()
	seedPolecatAgentBead(t, db, town, "gastown", polecatName, "gt-nux-work")
	db.Seed(
		beads.Issue{ID: "gt-nux-work", Status: beads.StatusHooked, Assignee: "gastown/polecats/" + polecatName},
	)
	writeIntentRecord(t, intent.Seat{Rig: "gastown", Role: constants.RolePolecat, Name: polecatName}, town, intent.Record{Agent: "deepseek-flash"})

	// The listed session answers no GT_ROLE: the fake's read fails with an
	// error that is not the session being gone, the way every read fails in a
	// container with no gateway.
	lister := &fakeLister{sessions: map[string]map[string]string{sessionName: {}}}

	got := poolLiveForBatch(town, lister, func(string) beads.Client { return db })

	if !got.ok {
		t.Fatalf("occupancy read failed: ok=false, want the recorded seat counted")
	}
	if got.live["deepseek-flash"] != 1 || got.total != 1 {
		t.Fatalf("count live=%v total=%d, want the recorded seat counted once on deepseek-flash", got.live, got.total)
	}
	if n := got.dead["deepseek-flash"]; n != 0 {
		t.Errorf("dead-hooked count for deepseek-flash = %d, want 0: the recorded seat is live", n)
	}
}
