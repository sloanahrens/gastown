package townstatus

import (
	"testing"

	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/seatfacts"
)

// TestAgentsNoPolecatMute pins the overseer ruling of 2026-12-02: town status
// reads no notification level from any agent bead, so gt status and its JSON
// show none for a polecat.
func TestAgentsNoPolecatMute(t *testing.T) {
	t.Parallel()
	r := recordRig(t, t.TempDir(), []string{"alpha"})
	read := func(string, intent.Seat) (seatfacts.Facts, error) {
		return seatfacts.Facts{SlungBead: "mr-hook"}, nil
	}
	a := discoverRecordAgents(t, r, nil, nil, read)[0]
	if a.NotificationLevel != "" {
		t.Errorf("notification level = %q, want none for a polecat", a.NotificationLevel)
	}
}

// TestAgentsNoPolecatMuteOtherRole: a crew seat's hook and state come from its
// record and it shows no mute either (overseer ruling 2026-12-02 supersedes the
// 2026-12-01 ruling that read the crew's level from its agent bead).
func TestAgentsNoPolecatMuteOtherRole(t *testing.T) {
	t.Parallel()
	r := recordRig(t, t.TempDir(), nil)
	var gotSeat intent.Seat
	read := func(_ string, s intent.Seat) (seatfacts.Facts, error) {
		gotSeat = s
		return seatfacts.Facts{SlungBead: "mr-crew-hook"}, nil
	}
	a := discoverRecordAgents(t, r, []string{"max"}, nil, read)[0]
	if want := (intent.Seat{Rig: "myrig", Role: constants.RoleCrew, Name: "max"}); gotSeat != want {
		t.Fatalf("read seat = %+v, want %+v", gotSeat, want)
	}
	if a.State != "working" || a.HookBead != "mr-crew-hook" {
		t.Errorf("crew agent = %+v, want working on mr-crew-hook from the record", a)
	}
	if a.NotificationLevel != "" {
		t.Errorf("notification level = %q, want none for a crew agent", a.NotificationLevel)
	}
}
