package daemon

import (
	"log"
	"path/filepath"
	"slices"
	"strings"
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

// A reload that switches findings_filer on runs its pass at the next tick, one
// that switches it off stops the pass, and the log says so while rebuild_gt,
// which is not converted, keeps the restart wording (gt-772emq).
func TestPatrolTickerReloadFindingsFiler(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		town := newFindingsFilerTown(t, "gastown", "otherrig")
		d := findingsFilerEntryDaemon(t, town, false)
		logs := &lockedBuffer{}
		d.logger = log.New(logs, "", 0)
		var opened []string
		d.findingsFilerSeams.open = func(rig string) findingsFilerStore {
			opened = append(opened, rig)
			return town.open(rig)
		}
		var next *DaemonPatrolConfig
		d.seams.readPatrolConfig = func(string) (*DaemonPatrolConfig, error) { return next, nil }
		settings := filepath.Join(d.config.TownRoot, "settings", "config.json")
		reload := func(cfg *DaemonPatrolConfig) { // the stamp reads the bytes, so the file follows cfg
			next = cfg
			writeJSONFile(t, settings, cfg)
			patrolConfigStep(t)(d)
		}
		tick := func() { // one pass, joined through the running flag
			d.triggerFindingsFiler()
			synctest.Wait()
			if d.findingsFilerRunning.Load() {
				t.Fatal("findingsFilerRunning is still true after the pass ended")
			}
		}

		reload(&DaemonPatrolConfig{Patrols: &PatrolsConfig{FindingsFiler: &FindingsFilerConfig{Enabled: true}}})
		tick()
		if want := []string{"gastown", "otherrig"}; !slices.Equal(opened, want) {
			t.Fatalf("a tick after the reload to on opened %q, want %q", opened, want)
		}

		reload(&DaemonPatrolConfig{Patrols: &PatrolsConfig{FindingsFiler: &FindingsFilerConfig{}}})
		opened = nil
		tick()
		if len(opened) != 0 {
			t.Fatalf("a tick after the reload to off opened %q, want no rig", opened)
		}

		reload(&DaemonPatrolConfig{Patrols: &PatrolsConfig{RebuildGT: &PatrolConfig{Enabled: true}}})
		out := logs.String()
		if !strings.Contains(out, "patrol findings_filer is switched on by this reload: its ticker exists, so it runs from the next tick") ||
			!strings.Contains(out, "patrol rebuild_gt is switched on by this reload: a patrol's ticker is made when the daemon starts") {
			t.Errorf("reload log %q lacks the wording for findings_filer or rebuild_gt", out)
		}
	})
}
