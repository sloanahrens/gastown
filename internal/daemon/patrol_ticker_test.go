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
		reload := func(cfg *DaemonPatrolConfig) string { // the stamp reads the bytes, so the file follows cfg; returns the log this reload wrote
			before := len(logs.String())
			next = cfg
			writeReloadSettings(t, settings, cfg)
			patrolConfigStep(t)(d)
			return logs.String()[before:]
		}
		tick := func() { // one pass, joined through the running flag
			d.triggerFindingsFiler()
			synctest.Wait()
			if d.findingsFilerRunning.Load() {
				t.Fatal("findingsFilerRunning is still true after the pass ended")
			}
		}

		const onLine = "patrol findings_filer is switched on by this reload: its ticker exists, so it runs from the next tick"
		const restartLine = "patrol rebuild_gt is switched on by this reload: a patrol's ticker is made when the daemon starts, so if it was off then it starts at the next daemon restart"

		if out := reload(&DaemonPatrolConfig{Patrols: &PatrolsConfig{FindingsFiler: &FindingsFilerConfig{Enabled: true}}}); !strings.Contains(out, onLine) {
			t.Errorf("reload to on logged %q, want the findings_filer next-tick line", out)
		}
		tick()
		if want := []string{"gastown", "otherrig"}; !slices.Equal(opened, want) {
			t.Fatalf("a tick after the reload to on opened %q, want %q", opened, want)
		}

		// findings_filer stays on; only rebuild_gt (which defaults on) changes, so the settings bytes differ but the patrol does not switch.
		if out := reload(&DaemonPatrolConfig{Patrols: &PatrolsConfig{FindingsFiler: &FindingsFilerConfig{Enabled: true}, RebuildGT: &PatrolConfig{Enabled: false}}}); strings.Contains(out, "patrol findings_filer is switched on") {
			t.Errorf("reload that left findings_filer on logged %q, want no findings_filer switched-on line", out)
		}
		opened = nil
		tick()
		if want := []string{"gastown", "otherrig"}; !slices.Equal(opened, want) {
			t.Fatalf("a tick after a reload that left findings_filer on opened %q, want %q", opened, want)
		}

		// rebuild_gt defaults on, so the old config must say it is off for the reload below to switch it on.
		reload(&DaemonPatrolConfig{Patrols: &PatrolsConfig{FindingsFiler: &FindingsFilerConfig{}, RebuildGT: &PatrolConfig{Enabled: false}}})
		opened = nil
		tick()
		if len(opened) != 0 {
			t.Fatalf("a tick after the reload to off opened %q, want no rig", opened)
		}

		if out := reload(&DaemonPatrolConfig{Patrols: &PatrolsConfig{RebuildGT: &PatrolConfig{Enabled: true}}}); !strings.Contains(out, restartLine) || strings.Contains(out, "patrol findings_filer is switched on") {
			t.Errorf("reload to rebuild_gt on logged %q, want only the rebuild_gt restart line", out)
		}
	})
}

func TestPatrolTickerDeliversAndStops(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ticks, stop := findingsFilerEntryDaemon(t, newFindingsFilerTown(t, "gastown", "otherrig"), false).patrolTicker("findings_filer", time.Hour)
		time.Sleep(2 * time.Hour) //testpolicy:allow no-sleep — inside the synctest bubble this advances the fake clock
		select {
		case <-ticks:
		default:
			t.Fatal("a live ticker delivered no tick after its interval")
		}
		stop()
		time.Sleep(2 * time.Hour) //testpolicy:allow no-sleep — inside the synctest bubble this advances the fake clock
		select {
		case <-ticks:
			t.Fatal("a tick arrived after stop")
		default:
		}
	})
}
