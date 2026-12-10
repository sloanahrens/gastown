package daemon

import (
	"testing"

	"github.com/steveyegge/gastown/internal/estop"
)

// TestStandbyStateMatchesStandbyReason: standbyState answers what standbyReason
// answers for each source, and bootGate is true only when the boot gate is what
// answered. A gate before its first poll holds as an unanswering probe does.
func TestStandbyStateMatchesStandbyReason(t *testing.T) {
	t.Parallel()
	now := standbyTestNow
	holdGate := func(t *testing.T, d *Daemon) {
		d.bootGate, _ = bootGateOver(t, now, (&fakeProbe{}).probe("dolt"))
	}
	for _, tc := range []struct {
		name     string
		set      func(t *testing.T, d *Daemon)
		want     func(d *Daemon) string
		bootGate bool
	}{
		{"nothing holds", func(t *testing.T, d *Daemon) {}, func(*Daemon) string { return "" }, false},
		{"the boot gate unanswering", holdGate, func(*Daemon) string { return bootGateWaiting }, true},
		{"an ESTOP over the boot gate", func(t *testing.T, d *Daemon) {
			holdGate(t, d)
			if err := estop.Activate(d.config.TownRoot, estop.TriggerManual, "drill"); err != nil {
				t.Fatal(err)
			}
		}, func(d *Daemon) string { return "town ESTOP active (" + estop.FilePath(d.config.TownRoot) + ")" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := upgradeTestDaemon(t)
			tc.set(t, d)
			want := tc.want(d)
			reason, bootGate := d.standbyState(now)
			if got := d.standbyReason(now); reason != want || bootGate != tc.bootGate || got != want {
				t.Errorf("standbyState() = (%q, %v), standbyReason() = %q, want (%q, %v)", reason, bootGate, got, want, tc.bootGate)
			}
		})
	}
	for _, c := range standbyConditions {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d := upgradeTestDaemon(t)
			c.set(t, d, now)
			reason, bootGate := d.standbyState(now)
			if want := d.standbyReason(now); reason != want || bootGate || reason == "" {
				t.Errorf("standbyState() = (%q, %v), standbyReason() = %q", reason, bootGate, want)
			}
		})
	}
}

// TestIsGCDuty: a gc duty names one database after the gc prefix.
func TestIsGCDuty(t *testing.T) {
	t.Parallel()
	for duty, want := range map[string]bool{
		"gc:hq": true, "gc:gastown": true,
		"gc:": false, "gc": false, "backup": false, "archive": false, "town_state": false, "": false,
	} {
		if got := isGCDuty(duty); got != want {
			t.Errorf("isGCDuty(%q) = %v, want %v", duty, got, want)
		}
	}
}
