package daemon

import (
	"context"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
)

// patrolReloadTown is a daemon over a temp town whose settings file holds a
// daemon section with the given container_off names. It starts the way New
// does: the stamp is taken before the config is read, and the daemon runs in
// container mode so container_off applies.
func patrolReloadTown(t *testing.T, containerOff ...string) (*Daemon, *lockedBuffer, *int) {
	t.Helper()
	townRoot := t.TempDir()
	settings := filepath.Join(townRoot, "settings", "config.json")
	writePatrolSettings(t, settings, containerOff)

	cfg, err := ReadPatrolConfig(townRoot)
	if err != nil || cfg == nil {
		t.Fatalf("start-up read: cfg=%v err=%v", cfg, err)
	}
	logs := &lockedBuffer{}
	reads := 0
	d := &Daemon{
		config:        &Config{TownRoot: townRoot},
		logger:        log.New(logs, "", 0),
		containerMode: true,
		patrolConfig:  cfg,
		patrolStamp:   takePatrolStamp(townRoot),
	}
	d.seams.readPatrolConfig = func(root string) (*DaemonPatrolConfig, error) {
		reads++
		return ReadPatrolConfig(root)
	}
	return d, logs, &reads
}

// writePatrolSettings writes settings/config.json with a daemon section whose
// container_off is containerOff.
func writePatrolSettings(t *testing.T, path string, containerOff []string) {
	t.Helper()
	off := containerOff
	if off == nil {
		off = []string{}
	}
	writeJSONFile(t, path, map[string]any{
		"type": "town-settings", "version": 1,
		"daemon": map[string]any{"type": "daemon-patrol-config", "version": 1, "container_off": off},
	})
}

// patrolConfigStep is the heartbeat step the daemon runs for the reload, looked
// up by name so the test drives the step the heartbeat runs.
func patrolConfigStep(t *testing.T) func(*Daemon) {
	t.Helper()
	for _, s := range heartbeatSteps {
		if s.name == "patrol-config" {
			return s.run
		}
	}
	t.Fatal("no patrol-config heartbeat step registered")
	return nil
}

// The edit to the daemon section is seen by the next heartbeat in the same
// daemon, with no restart: the container_off name that was held comes back.
func TestPatrolConfigReloadSeesDaemonSectionEditBetweenHeartbeats(t *testing.T) {
	t.Parallel()
	d, _, _ := patrolReloadTown(t, "hm-sync")
	step := patrolConfigStep(t)
	if d.isPatrolActive("hm-sync") {
		t.Fatal("hm-sync is active before the edit, so container_off did not apply at start")
	}

	writePatrolSettings(t, filepath.Join(d.config.TownRoot, "settings", "config.json"), nil)
	step(d)

	if !d.isPatrolActive("hm-sync") {
		t.Error("hm-sync is still held after the edit removed it from container_off: the reload did not swap the config in")
	}
}

// A file that does not parse keeps the config in force, names the file in one
// attention item, and logs the parse error once for the change.
func TestPatrolConfigBadFileKeepsLastGoodAndRaisesOneItem(t *testing.T) {
	t.Parallel()
	d, logs, _ := patrolReloadTown(t, "hm-sync")
	step := patrolConfigStep(t)
	before := d.patrol()

	settings := filepath.Join(d.config.TownRoot, "settings", "config.json")
	if err := os.WriteFile(settings, []byte(`{"daemon": { broken`), 0o600); err != nil {
		t.Fatal(err)
	}
	step(d)
	step(d)

	if got := d.patrol(); got != before || len(got.ContainerOff()) != 1 || got.ContainerOff()[0] != "hm-sync" {
		t.Errorf("config in force after a bad file = %+v, want the last good config kept", got)
	}
	if d.isPatrolActive("hm-sync") {
		t.Error("hm-sync came back after a bad file: the daemon fell back to defaults")
	}
	if n := strings.Count(logs.String(), "did not reload"); n != 1 {
		t.Errorf("parse failure logged %d times across two heartbeats on one change, want once", n)
	}

	s := d.attentionSources(time.Now())
	items, err := collectorFor(t, s, attention.KindConfigParseFailed).collect(context.Background())
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("items = %d, want exactly one", len(items))
	}
	if got := attention.RuleFor(items[0]); got != attention.RuleConfigParseFailed {
		t.Errorf("rule = %q, want %q", got, attention.RuleConfigParseFailed)
	}
	if !strings.Contains(items[0].Summary, "config.json") {
		t.Errorf("summary %q does not name the file", items[0].Summary)
	}
}

// Once the file parses again the reload swaps the new config in and the item
// clears.
func TestPatrolConfigFixedFileClearsTheItem(t *testing.T) {
	t.Parallel()
	d, _, _ := patrolReloadTown(t, "hm-sync")
	step := patrolConfigStep(t)
	settings := filepath.Join(d.config.TownRoot, "settings", "config.json")
	if err := os.WriteFile(settings, []byte(`{ broken`), 0o600); err != nil {
		t.Fatal(err)
	}
	step(d)

	writePatrolSettings(t, settings, []string{"hm-sync", "landing_worker"})
	step(d)

	if d.currentPatrolFailure() != nil {
		t.Error("the failure is still in force after the file parses")
	}
	items, err := collectorFor(t, d.attentionSources(time.Now()), attention.KindConfigParseFailed).collect(context.Background())
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if len(items) != 0 {
		t.Errorf("items = %d after the file parses, want none", len(items))
	}
	if got := d.patrol().ContainerOff(); len(got) != 2 {
		t.Errorf("container_off = %v, want the reloaded two names", got)
	}
}

// A file whose stamp did not change is not reparsed on the next heartbeat.
func TestPatrolConfigUnchangedFileIsNotReparsed(t *testing.T) {
	t.Parallel()
	d, _, reads := patrolReloadTown(t, "hm-sync")
	step := patrolConfigStep(t)

	step(d)
	step(d)
	if *reads != 0 {
		t.Errorf("unchanged file was parsed %d time(s) across two heartbeats, want none", *reads)
	}

	writePatrolSettings(t, filepath.Join(d.config.TownRoot, "settings", "config.json"), nil)
	step(d)
	if *reads != 1 {
		t.Errorf("edited file was parsed %d time(s), want exactly one", *reads)
	}
}

// A settings file that loses its daemon section while the daemon runs on a
// config keeps that config and raises the item: the section is not a reason to
// fall back to defaults.
func TestPatrolConfigGoneSectionKeepsConfigInForce(t *testing.T) {
	t.Parallel()
	d, _, _ := patrolReloadTown(t, "hm-sync")
	step := patrolConfigStep(t)

	writeJSONFile(t, filepath.Join(d.config.TownRoot, "settings", "config.json"), map[string]any{
		"type": "town-settings", "version": 1,
	})
	step(d)

	if got := d.patrol(); got == nil || len(got.ContainerOff()) != 1 {
		t.Errorf("config in force = %+v after the daemon section went away, want the last good config kept", got)
	}
	if d.currentPatrolFailure() == nil {
		t.Error("the missing config raised no failure")
	}
}

// swapPatrolAfterFirstRead makes a reload land between a reader's first read of
// the patrol config and its next one: the first patrol() call returns the config
// in force, and the config is then swapped for one with no Patrols section.
func swapPatrolAfterFirstRead(d *Daemon) {
	swapped := false
	d.onPatrolRead = func() {
		if swapped {
			return
		}
		swapped = true
		d.patrolMu.Lock()
		d.patrolConfig = &DaemonPatrolConfig{}
		d.patrolMu.Unlock()
	}
}

// A reader that reads the patrol config more than once takes one snapshot: a
// reload between its check and its read cannot leave it with a config that has
// no Patrols section (the nil dereference), and it reports the config it started
// with.
func TestPatrolReaderTakesOneSnapshotAcrossAReload(t *testing.T) {
	t.Parallel()
	d, _, _ := patrolReloadTown(t, "hm-sync")
	limit := 7
	d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{
		ScheduledMaintenance: &ScheduledMaintenanceConfig{ArchiveCommitLimit: &limit},
	}}
	swapPatrolAfterFirstRead(d)

	commit, _, err := d.maintenanceArchiveLimits()
	if err != nil {
		t.Fatalf("maintenanceArchiveLimits: %v", err)
	}
	if commit != limit {
		t.Errorf("commit limit = %d, want %d from the config the reader started with", commit, limit)
	}
}

// The archive directory reader checks the config and then reads it: a reload
// between the two keeps the reader on the config it checked.
func TestPatrolArchiveDirReaderTakesOneSnapshotAcrossAReload(t *testing.T) {
	t.Parallel()
	d, _, _ := patrolReloadTown(t, "hm-sync")
	dir := t.TempDir()
	d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{
		ScheduledMaintenance: &ScheduledMaintenanceConfig{ArchiveDir: dir},
	}}
	swapPatrolAfterFirstRead(d)

	got, err := d.maintenanceArchiveDir()
	if err != nil {
		t.Fatalf("maintenanceArchiveDir: %v", err)
	}
	if got != dir {
		t.Errorf("archive dir = %q, want %q from the config the reader started with", got, dir)
	}
}

// Size and mtime alone miss a same-size edit inside one mtime tick, so the
// bytes decide: an edit that keeps both the length and the mtime is still
// reloaded.
func TestPatrolConfigSameSizeSameMtimeEditIsSeen(t *testing.T) {
	t.Parallel()
	d, _, _ := patrolReloadTown(t, "hm-sync")
	step := patrolConfigStep(t)
	settings := filepath.Join(d.config.TownRoot, "settings", "config.json")
	before, err := os.Stat(settings)
	if err != nil {
		t.Fatal(err)
	}

	writePatrolSettings(t, settings, []string{"xm-sync"})
	if err := os.Chtimes(settings, before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	step(d)

	if !d.isPatrolActive("hm-sync") {
		t.Error("hm-sync is still held after a same-size edit in the same mtime tick: the reload missed the edit")
	}
}

// A reload logs one line naming the source, and says that daemon.env is not
// applied again: the values were applied to the process at start.
func TestPatrolConfigReloadLogsLineAndDaemonEnvNote(t *testing.T) {
	t.Parallel()
	d, logs, _ := patrolReloadTown(t, "hm-sync")
	step := patrolConfigStep(t)

	writePatrolSettings(t, filepath.Join(d.config.TownRoot, "settings", "config.json"), nil)
	step(d)

	out := logs.String()
	if !strings.Contains(out, "patrol config reloaded from") {
		t.Errorf("log %q has no reload line", out)
	}
	if !strings.Contains(out, "daemon.env is applied at start and is not re-applied on reload") {
		t.Errorf("reload log %q does not say daemon.env is not re-applied", out)
	}
}

// TestScheduledSlingsIsNoTickerPatrol: the scheduled_slings patrol is deleted,
// so no ticker is made for it at start.
func TestScheduledSlingsIsNoTickerPatrol(t *testing.T) {
	t.Parallel()
	if slices.Contains(patrolTickerAlways(), "scheduled_slings") {
		t.Error(`patrolTickerAlways() names "scheduled_slings", which is deleted`)
	}
}

// TestPatrolTickerAlwaysNames compares patrolTickerAlways, as a set, with the
// 26 patrols whose ticker is made at start whether or not the patrol is on.
func TestPatrolTickerAlwaysNames(t *testing.T) {
	t.Parallel()
	want := map[string]bool{
		"findings_filer": true, "jsonl_git_backup": true, "town_state_backup": true, "wisp_reaper": true, "doctor_dog": true,
		"compactor_dog": true, "checkpoint_dog": true, "overrun_guard": true, "landing_infra": true, "scheduled_maintenance": true,
		"disk_maintenance": true, "cloud_check": true, "spec_dispatch": true,
		"overseer_report": true, "bird_reports": true, "patrol_scan": true, "resource_sampler": true, "image_pins": true,
		"sandbox_sampler": true, "deepseek_balance": true, "people_eater": true, "reconciler": true, "om_lessons": true,
		"outbox_poll": true, "rework_numbers": true, "image_pin_layers": true,
	}
	got := map[string]bool{}
	for _, name := range patrolTickerAlways() {
		got[name] = true
	}
	if !maps.Equal(got, want) {
		t.Errorf("patrolTickerAlways() = %v, want the 26 converted patrols as a set", patrolTickerAlways())
	}
	if got["rebuild_gt"] {
		t.Error("patrolTickerAlways() names rebuild_gt, which is not a converted patrol")
	}
}

// Readers of the patrol config keep running while the heartbeat reloads it: every
// read sees a whole config, one of the two lists written, never nil and never a
// half-swapped one. Under the race tier this checks the patrolMu locking in patrol
// and reloadPatrolConfig, since the readers and the reloads run at the same time.
func TestPatrolReloadReadersSeeAWholeConfig(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		first, second := []string{"hm-sync"}, []string{"hm-sync", "landing_worker"}
		d, _, _ := patrolReloadTown(t, first...)
		step := patrolConfigStep(t)
		settings := filepath.Join(d.config.TownRoot, "settings", "config.json")

		for i := 0; i < 8; i++ {
			go func() {
				for j := 0; j < 200; j++ {
					cfg := d.patrol()
					if cfg == nil || (!slices.Equal(cfg.ContainerOff(), first) && !slices.Equal(cfg.ContainerOff(), second)) {
						t.Errorf("reader saw patrol config %+v, want one of the two written lists", cfg)
					}
				}
			}()
		}

		for _, off := range [][]string{second, first, second, first} {
			writePatrolSettings(t, settings, off)
			step(d)
		}
		synctest.Wait()

		if got := d.patrol().ContainerOff(); !slices.Equal(got, first) {
			t.Errorf("container_off after four reloads = %v, want %v, the last list written", got, first)
		}
	})
}
