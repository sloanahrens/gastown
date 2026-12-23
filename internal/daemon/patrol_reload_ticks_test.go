package daemon

import (
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestPatrolTickChanges names only the patrols whose config cadence differs from the running ticker's (gt-nod7i5).
func TestPatrolTickChanges(t *testing.T) {
	t.Parallel()
	cfg := func(p *PatrolsConfig) *DaemonPatrolConfig { return &DaemonPatrolConfig{Patrols: p} }
	overrun := func(iv string) *PatrolsConfig {
		return &PatrolsConfig{OverrunGuard: &OverrunGuardConfig{Enabled: true, IntervalStr: iv}}
	}
	rows := []struct {
		name    string
		running map[string]time.Duration
		cur     *DaemonPatrolConfig
		want    []string
	}{
		{"config cadence differs", map[string]time.Duration{"overrun_guard": time.Minute}, cfg(overrun("20m")), []string{"patrol overrun_guard: ticker check cadence is 5m0s in the config; the running ticker keeps 1m0s until the next daemon start"}},
		{"interval changes, cadence does not", map[string]time.Duration{"jsonl_git_backup": 5 * time.Minute}, cfg(&PatrolsConfig{JsonlGitBackup: &JsonlGitBackupConfig{Enabled: true, IntervalStr: "32m"}}), nil},
		{"two patrols differ, in table order", map[string]time.Duration{"town_state_backup": 5 * time.Minute, "overrun_guard": time.Minute}, cfg(&PatrolsConfig{OverrunGuard: overrun("20m").OverrunGuard, TownStateBackup: &TownStateBackupConfig{Enabled: true, IntervalStr: "10m"}}), []string{"patrol town_state_backup: ticker check cadence is 2m30s in the config; the running ticker keeps 5m0s until the next daemon start", "patrol overrun_guard: ticker check cadence is 5m0s in the config; the running ticker keeps 1m0s until the next daemon start"}},
		{"config cadence equals running", map[string]time.Duration{"overrun_guard": time.Minute}, cfg(overrun("4m")), nil},
		{"doctor_dog cadence differs", map[string]time.Duration{"doctor_dog": 5 * time.Minute}, cfg(&PatrolsConfig{DoctorDog: &DoctorDogConfig{Enabled: true, IntervalStr: "10m"}}), []string{"patrol doctor_dog: ticker check cadence is 10m0s in the config; the running ticker keeps 5m0s until the next daemon start"}},
		{"checkpoint_dog cadence differs", map[string]time.Duration{"checkpoint_dog": 150 * time.Second}, cfg(&PatrolsConfig{CheckpointDog: &CheckpointDogConfig{Enabled: true, IntervalStr: "20m"}}), []string{"patrol checkpoint_dog: ticker check cadence is 5m0s in the config; the running ticker keeps 2m30s until the next daemon start"}},
		{"doctor_dog and checkpoint_dog cadence equal running", map[string]time.Duration{"doctor_dog": 10 * time.Minute, "checkpoint_dog": 5 * time.Minute}, cfg(&PatrolsConfig{DoctorDog: &DoctorDogConfig{Enabled: true, IntervalStr: "10m"}, CheckpointDog: &CheckpointDogConfig{Enabled: true, IntervalStr: "20m"}}), nil},
		{"hm_sync cadence differs", map[string]time.Duration{"hm_sync": 5 * time.Minute}, cfg(&PatrolsConfig{HMSync: &HMSyncConfig{Enabled: true, Interval: "10m"}}), []string{"patrol hm_sync: ticker check cadence is 2m30s in the config; the running ticker keeps 5m0s until the next daemon start"}},
		{"hm_sync cadence equals running", map[string]time.Duration{"hm_sync": 5 * time.Minute}, cfg(&PatrolsConfig{HMSync: &HMSyncConfig{Enabled: true, Interval: "30m"}}), nil},
		{"hm_sync refused interval reads as the one-minute floor the ticker got", map[string]time.Duration{"hm_sync": 5 * time.Minute}, cfg(&PatrolsConfig{HMSync: &HMSyncConfig{Enabled: true, Interval: "soon"}}), []string{"patrol hm_sync: ticker check cadence is 1m0s in the config; the running ticker keeps 5m0s until the next daemon start"}},
		{"findings_filer cadence differs from its default", map[string]time.Duration{"findings_filer": 5 * time.Minute}, cfg(&PatrolsConfig{}), []string{"patrol findings_filer: ticker check cadence is 10m0s in the config; the running ticker keeps 5m0s until the next daemon start"}},
		{"findings_filer cadence equals running", map[string]time.Duration{"findings_filer": 10 * time.Minute}, cfg(&PatrolsConfig{}), nil},
		{"spec_dispatch cadence differs, the idle gap keeps too", map[string]time.Duration{"spec_dispatch": time.Minute}, cfg(&PatrolsConfig{SpecDispatch: &SpecDispatchConfig{IntervalStr: "2m"}}), []string{"patrol spec_dispatch: ticker check cadence is 2m0s in the config; the ticker and the idle gap keep 1m0s until the next daemon start"}},
		{"no running ticker for the patrol", map[string]time.Duration{}, cfg(overrun("20m")), nil},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := patrolTickChanges(row.running, row.cur); !slices.Equal(got, row.want) {
				t.Errorf("patrolTickChanges = %q, want %q", got, row.want)
			}
		})
	}
}

// TestPatrolTickerRecordsItsCadence checks the cadence patrolTicker records by name (gt-nod7i5).
func TestPatrolTickerRecordsItsCadence(t *testing.T) {
	t.Parallel()
	d := &Daemon{logger: log.New(&lockedBuffer{}, "", 0)}
	_, stop := d.patrolTicker("x", 7*time.Minute)
	defer stop()
	if got := d.runningTickerCadences()["x"]; got != 7*time.Minute {
		t.Errorf("runningTickerCadences()[\"x\"] = %v, want 7m0s", got)
	}
}

// writeOverrunSettings writes settings/config.json with the overrun_guard interval iv.
func writeOverrunSettings(t *testing.T, path, iv string) {
	t.Helper()
	writeJSONFile(t, path, map[string]any{"type": "town-settings", "version": 1, "daemon": map[string]any{"type": "daemon-patrol-config", "version": 1, "patrols": map[string]any{"overrun_guard": map[string]any{"enabled": true, "interval": iv}}}})
}

// A reload logs the start cadence the running ticker keeps, also over reloads in a row (gt-nod7i5).
func TestPatrolReloadLogsTickChanges(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	settings := filepath.Join(townRoot, "settings", "config.json")
	writeOverrunSettings(t, settings, "4m") // start: cadence 1m
	cfg, err := ReadPatrolConfig(townRoot)
	if err != nil || cfg == nil {
		t.Fatalf("start-up read: cfg=%v err=%v", cfg, err)
	}
	logs := &lockedBuffer{}
	d := &Daemon{config: &Config{TownRoot: townRoot}, logger: log.New(logs, "", 0), patrolConfig: cfg, patrolStamp: takePatrolStamp(townRoot)}
	_, stop := d.patrolTicker("overrun_guard", overrunGuardTick(cfg))
	defer stop()
	step := patrolConfigStep(t)

	const keeps = "the running ticker keeps 1m0s until the next daemon start"
	reloads := []struct{ iv, want string }{
		{"20m", "patrol overrun_guard: ticker check cadence is 5m0s in the config; " + keeps}, // reload B
		{"8m", "patrol overrun_guard: ticker check cadence is 2m0s in the config; " + keeps},  // reload C
	}
	for _, r := range reloads {
		writeOverrunSettings(t, settings, r.iv)
		step(d)
		if !strings.Contains(logs.String(), r.want) {
			t.Errorf("after the reload to %s the log lacks %q:\n%s", r.iv, r.want, logs.String())
		}
	}
	if strings.Contains(logs.String(), "keeps 5m0s") {
		t.Errorf("the second reload names the first reload's cadence as kept:\n%s", logs.String())
	}

	before := strings.Count(logs.String(), "ticker check cadence")
	writeOverrunSettings(t, settings, "4m")
	step(d)
	if n := strings.Count(logs.String(), "ticker check cadence"); n != before {
		t.Errorf("reload back to the start cadence logged %d cadence lines, want none", n-before)
	}
}

// A reload that changes the spec_dispatch interval logs that the ticker and the idle gap keep the old cadence (gt-rgy2xo).
func TestPatrolReloadLogsSpecDispatchKeeps(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	spec := func(iv string) {
		writeJSONFile(t, filepath.Join(townRoot, "settings", "config.json"), map[string]any{"type": "town-settings", "version": 1, "daemon": map[string]any{"type": "daemon-patrol-config", "version": 1, "patrols": map[string]any{"spec_dispatch": map[string]any{"interval": iv}}}})
	}
	spec("1m") // start: the ticker is built at 60s
	cfg, err := ReadPatrolConfig(townRoot)
	if err != nil || cfg == nil {
		t.Fatalf("start-up read: cfg=%v err=%v", cfg, err)
	}
	logs := &lockedBuffer{}
	d := &Daemon{config: &Config{TownRoot: townRoot}, logger: log.New(logs, "", 0), patrolConfig: cfg, patrolStamp: takePatrolStamp(townRoot)}
	_, stop := d.patrolTicker("spec_dispatch", specDispatchCheckTick(cfg))
	defer stop()
	spec("2m")
	patrolConfigStep(t)(d)
	if want := "patrol spec_dispatch: ticker check cadence is 2m0s in the config; the ticker and the idle gap keep 1m0s until the next daemon start"; !strings.Contains(logs.String(), want) {
		t.Errorf("the reload log lacks %q:\n%s", want, logs.String())
	}
}

// A failed load keeps the config in force and logs no cadence line (gt-oyqprd). Start 20m (cadence 5m) differs from the default's cadence (nil config, 1m), so a loop that ran on nil would print one.
func TestPatrolReloadFailedLoadLogsNoTickChange(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	settings := filepath.Join(townRoot, "settings", "config.json")
	writeOverrunSettings(t, settings, "20m")
	cfg, err := ReadPatrolConfig(townRoot)
	if err != nil || cfg == nil {
		t.Fatalf("start-up read: cfg=%v err=%v", cfg, err)
	}
	logs := &lockedBuffer{}
	d := &Daemon{config: &Config{TownRoot: townRoot}, logger: log.New(logs, "", 0), patrolConfig: cfg, patrolStamp: takePatrolStamp(townRoot)}
	_, stop := d.patrolTicker("overrun_guard", overrunGuardTick(cfg))
	defer stop()
	if err := os.WriteFile(settings, []byte(`{"daemon": { broken`), 0o600); err != nil {
		t.Fatal(err)
	}
	patrolConfigStep(t)(d)
	if out := logs.String(); !strings.Contains(out, "did not reload, keeping the config in force") || strings.Contains(out, "ticker check cadence") {
		t.Errorf("the failed load logged %q, want the keeping-the-config line and no cadence line", out)
	}
}
