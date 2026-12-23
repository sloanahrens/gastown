package daemon

import (
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

// With findings_filer off at start its ticker still exists; a tick does nothing
// while it is off and opens each rig once after a reload switches it on (gt-7ve1ld).
func TestPatrolTickerFindingsFiler(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		town := newFindingsFilerTown(t, "gastown", "otherrig")
		d := findingsFilerEntryDaemon(t, town, false)
		ticks, stop := d.patrolTicker("findings_filer", time.Hour)
		if ticks == nil {
			t.Fatal("patrolTicker returned a nil channel with the patrol off")
		}
		stop()

		var opened []string
		d.findingsFilerSeams.open = func(rig string) findingsFilerStore {
			opened = append(opened, rig)
			return town.open(rig)
		}
		tick := func() { // starts one pass, then joins it through the running flag
			if !d.triggerFindingsFiler() {
				t.Fatal("triggerFindingsFiler started no pass")
			}
			synctest.Wait()
			if d.findingsFilerRunning.Load() {
				t.Fatal("findingsFilerRunning is still true after the pass ended")
			}
		}

		tick()
		if len(opened) != 0 {
			t.Fatalf("a tick with the patrol off opened %q, want no rig", opened)
		}

		maxPerRun := 5
		d.patrolMu.Lock()
		d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{
			FindingsFiler: &FindingsFilerConfig{Enabled: true, MaxPerRun: &maxPerRun},
		}}
		d.patrolMu.Unlock()
		tick()
		if want := []string{"gastown", "otherrig"}; !slices.Equal(opened, want) {
			t.Fatalf("a tick with the patrol on opened %q, want %q", opened, want)
		}
	})
}
