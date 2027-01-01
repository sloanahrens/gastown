package daemon

import "testing"

// a second hold name for the tests; no production job takes it
const landingHoldRebuildOM = "rebuild-om"

// TestLandingHoldsReleaseOnlyTheirOwnName pins the shared drain both jobs use:
// a released hold leaves the other one on, so a restart that gives up does not
// free a pass while rebuild_om is still swapping the om.
func TestLandingHoldsReleaseOnlyTheirOwnName(t *testing.T) {
	t.Parallel()
	var holds landingHolds
	holds.hold(landingHoldUpgradeRestart)
	holds.hold(landingHoldRebuildOM)

	holds.release(landingHoldRebuildOM)

	if holds.heldBy(landingHoldRebuildOM) {
		t.Error("the released hold is still taken")
	}
	if !holds.heldBy(landingHoldUpgradeRestart) {
		t.Error("releasing one hold released the other")
	}
	if !holds.held() {
		t.Error("no hold is left, so a landing pass may start")
	}

	holds.release(landingHoldUpgradeRestart)
	if holds.held() {
		t.Error("the last release left a hold behind")
	}
}

// TestLandingHoldAnyReason pins the reason the attention patrol gives for a hold.
func TestLandingHoldAnyReason(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, file string
		hold       []string
		drop, want string
	}{
		{"no hold", "", nil, "", ""},
		{"one named hold", "", []string{landingHoldUpgradeRestart}, "", "landing passes held by upgrade-restart"},
		{"two holds are sorted", "", []string{landingHoldRebuildOM, landingHoldMaintenanceGC}, "", "landing passes held by maintenance-gc, rebuild-om"},
		{"the file's reason wins", "overseer: drain the queue\n", []string{landingHoldRebuildOM}, "", "overseer: drain the queue"},
		{"a released hold reports none", "", []string{landingHoldRebuildOM}, landingHoldRebuildOM, ""},
	} {
		d, _ := landingHoldFileDaemon(t)
		if tc.file != "" {
			writeLandingHoldFile(t, d, tc.file)
		}
		for _, name := range tc.hold {
			d.landingHolds.hold(name)
		}
		d.landingHolds.release(tc.drop)
		if got := d.landingHoldAnyReason(); got != tc.want {
			t.Errorf("%s: landingHoldAnyReason = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestLandingHoldWakesWhenThePassInFlightEnds pins the wake a holder waits on:
// the channel it was handed closes when the in-flight count reaches zero, and
// not before.
func TestLandingHoldWakesWhenThePassInFlightEnds(t *testing.T) {
	t.Parallel()
	d := &Daemon{}
	d.landingPasses.Store(1)
	idle := d.landingHolds.hold(landingHoldRebuildOM)

	select {
	case <-idle:
		t.Fatal("woke with a pass still in flight")
	default:
	}

	d.landingPassEnded()

	select {
	case <-idle:
	default:
		t.Fatal("a pass ended and the holder was not woken")
	}
}

// TestBeginLandingPassRefusesAPassAfterAHoldGoesOn pins the recheck that closes
// the drain's window: a pass whose first check ran before the hold does not
// start beside the install the holder waits for, and it leaves no count behind.
func TestBeginLandingPassRefusesAPassAfterAHoldGoesOn(t *testing.T) {
	t.Parallel()
	d := &Daemon{}

	if !d.beginLandingPass() {
		t.Fatal("a quiet town refused a landing pass")
	}
	d.landingPassEnded()
	if got := d.landingPasses.Load(); got != 0 {
		t.Fatalf("in-flight count = %d after one pass ended, want 0", got)
	}

	d.landingHolds.hold(landingHoldRebuildOM)
	if d.beginLandingPass() {
		t.Fatal("a pass started while a hold was on")
	}
	if got := d.landingPasses.Load(); got != 0 {
		t.Errorf("a refused pass left %d in flight, want 0", got)
	}
}

// TestLandingPassDrainsUnderAnyHold pins what the pass in flight stops on: a
// hold by either job stops it claiming beads, and no hold lets it go on. The
// in-pass drain once read only the upgrade restart's hold, so a pass kept
// claiming through rebuild_om's wait.
func TestLandingPassDrainsUnderAnyHold(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		hold string
		want bool
	}{
		{name: "no hold", want: false},
		{name: "the upgrade restart holds", hold: landingHoldUpgradeRestart, want: true},
		{name: "rebuild_om holds", hold: landingHoldRebuildOM, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := &Daemon{}
			if tc.hold != "" {
				d.landingHolds.hold(tc.hold)
			}
			if got := d.landingPassDraining(); got != tc.want {
				t.Errorf("landingPassDraining = %v, want %v", got, tc.want)
			}
			if tc.hold != "" {
				d.landingHolds.release(tc.hold)
				if d.landingPassDraining() {
					t.Error("the pass still drains after the hold was released")
				}
			}
		})
	}
}
