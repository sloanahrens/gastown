package jobs

import (
	"path/filepath"
	"testing"
	"testing/fstest"
	"time"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/daemon"
	"github.com/steveyegge/gastown/internal/diskmaint"
	"github.com/steveyegge/gastown/internal/jobledger"
	"github.com/steveyegge/gastown/internal/reconcile"
)

// The family names, spelled out here so a rename in family.go fails the test.
const (
	famLanding   = "Landing and dispatch"
	famBackups   = "Backups and Dolt"
	famDisk      = "Disk and nodes"
	famReporters = "Reporters and metrics"
	famBuilds    = "Builds and updates"
	famOther     = "Other"
)

// wantFamily is the expected family of every name familyRules names, one example
// of each prefix, and every row of the full fixture. It is written by hand, never
// built from familyOf, so a name moved to the wrong family fails here.
var wantFamily = map[string]string{
	// Landing and dispatch
	"landing_worker": famLanding, "spec_dispatch": famLanding, "spec_split": famLanding, "landing_infra": famLanding,
	"handler": famLanding, "reconciler": famLanding, "outbox_poll": famLanding, "tier_sweep": famLanding,
	"findings_filer": famLanding, "patrol_scan": famLanding, "overrun_guard": famLanding, "checkpoint_dog": famLanding,
	"doctor_dog": famLanding, "wisp_reaper": famLanding,
	// Backups and Dolt
	"nightly_backups": famBackups, "duty:backup": famBackups, "duty:town_state": famBackups, "duty:archive": famBackups,
	"duty:record": famBackups, "duty:gc:hm": famBackups, "dolt_gc": famBackups, "dolt_archive": famBackups,
	"jsonl_git_backup": famBackups, "scheduled_maintenance": famBackups, "compactor_dog": famBackups, "dolt_server": famBackups,
	// Disk and nodes
	"disk_maintenance": famDisk, "registry_images_prune": famDisk, "events_prune": famDisk, "git_hygiene": famDisk,
	"node_disk": famDisk, "node_disk:control": famDisk, "node_disk:sandbox (highest-used node of the sandbox cluster only)": famDisk,
	"diskmaint:registry": famDisk, "diskmaint:ledger": famDisk,
	// Reporters and metrics
	"hm-sync": famReporters, "hm-eval": famReporters, "app-promote": famReporters, "devops-reporter": famReporters,
	"release-reporter": famReporters, "town-metrics": famReporters, "overseer_report": famReporters, "bird_reports": famReporters,
	"om_lessons": famReporters, "rework_numbers": famReporters, "deepseek_balance": famReporters, "people_eater": famReporters,
	"cloud_check": famReporters, "cloud-check": famReporters, "image_pins": famReporters, "image_pin_layers": famReporters,
	"cluster_drift": famReporters, "health_notify": famReporters, "sandbox_sampler": famReporters, "resource_sampler": famReporters,
	"workspace_reconcile": famReporters, "patrol_config": famReporters,
	// Builds and updates
	"update": famBuilds, "rebuild_gt": famBuilds,
	"polecat-image": famBuilds,
}

// familyFixture is a town where every collector emits a row: a duty record with
// backup, town_state, archive and gc:hm, a node disk record with a sandbox and a
// control node, a disk maintenance ledger target, a Dolt gc state and a registry
// prune run.
func familyFixture(t *testing.T) (string, Options) {
	t.Helper()
	root := t.TempDir()
	lastGood := testNow.Add(-time.Hour)
	obs := []reconcile.Observation{
		{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOK, LastGood: lastGood},
		{Duty: config.ReconcilerDutyTownState, Verdict: reconcile.VerdictOK, LastGood: lastGood},
		{Duty: config.ReconcilerDutyArchive, Verdict: reconcile.VerdictDue, LastGood: lastGood},
		{Duty: config.ReconcilerDutyGC + ":hm", Verdict: reconcile.VerdictOverdue, LastGood: lastGood},
	}
	limits := map[string]time.Duration{config.ReconcilerDutyBackup: 24 * time.Hour,
		config.ReconcilerDutyTownState: 24 * time.Hour, config.ReconcilerDutyArchive: 7 * 24 * time.Hour,
		config.ReconcilerDutyGC + ":hm": time.Hour}
	if err := daemon.WriteDutyState(root, testNow, obs, limits); err != nil {
		t.Fatal(err)
	}
	readAt := testNow.Add(-time.Minute).Format(time.RFC3339)
	writeNodeDiskRecord(t, root, `{"nodes":{"sandbox":{"used_percent":88,"read_at":"`+readAt+`"},`+
		`"control":{"used_percent":20,"read_at":"`+readAt+`"}}}`)
	writeFile(t, filepath.Join(root, "daemon", "maintenance_state.json"),
		`{"last_gc":{"hm":"`+lastGood.Format(time.RFC3339)+`"}}`)
	appendLedgerRuns(t, root, jobledger.Run{Job: registryPruneName,
		StartedAt: testNow.Add(-2 * time.Hour), EndedAt: testNow.Add(-time.Hour), Outcome: "ok"})
	fsys := fstest.MapFS{daemon.DiskMaintLedgerRelPath: {Data: ledgerBytes(t,
		diskmaint.LedgerEntry{TS: lastGood, Target: "registry", Mode: "apply", Done: 2, BytesFreed: 20})}}
	return root, Options{diskmaintFS: fsys, Getenv: containerEnv(false)}
}

// TestJobsFamily: every name in the table has its literal family, every audit
// step has an entry, the names outside the table read Other, every row of a
// full-collector List carries its literal family and the rows cover the five named
// families, and an undecodable patrol config's row sits with the reporters.
func TestJobsFamily(t *testing.T) {
	t.Parallel()
	for name, want := range wantFamily {
		if got := familyOf(name); got != want {
			t.Errorf("familyOf(%q) = %q, want %q", name, got, want)
		}
	}
	for _, s := range config.DaemonSteps() {
		if s.Name == retiredStepName || s.Name == retiredMainBranchStepName || s.Name == retiredRebuildHMStepName || s.Name == retiredRebuildOMStepName || s.Name == "town_state_backup" {
			continue
		}
		if _, ok := wantFamily[s.Name]; !ok {
			t.Errorf("audit step %q has no entry in wantFamily", s.Name)
		}
	}
	for _, name := range []string{"no_such_job", "town_state_backup"} {
		if got := familyOf(name); got != famOther {
			t.Errorf("familyOf(%q) = %q, want %q", name, got, famOther)
		}
	}

	root, opts := familyFixture(t)
	rows, err := List(root, opts, testNow)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	seen := map[string]bool{}
	for _, j := range rows {
		want, ok := wantFamily[j.Name]
		if !ok {
			t.Errorf("row %q has no entry in wantFamily", j.Name)
			continue
		}
		if j.Family != want {
			t.Errorf("row %q Family = %q, want %q", j.Name, j.Family, want)
		}
		seen[j.Family] = true
	}
	for _, f := range []string{famLanding, famBackups, famDisk, famReporters, famBuilds} {
		if !seen[f] {
			t.Errorf("no row in family %q among %d rows", f, len(rows))
		}
	}
	for _, name := range []string{"nightly_backups", "duty:archive", "duty:gc:hm", "dolt_gc",
		"node_disk:control", "diskmaint:registry", "registry_images_prune"} {
		if _, ok := findJob(rows, name); !ok {
			t.Errorf("no %q row in %d rows", name, len(rows))
		}
	}
	if got := len(nodeDiskRowsNamed(rows, "node_disk:")); got != 2 {
		t.Errorf("got %d node_disk: rows, want the sandbox and control rows", got)
	}

	// An undeclared key under patrols is a config the daemon cannot decode: its
	// one failed patrol_config row sits with the reporters.
	bad := t.TempDir()
	writeMayorDaemon(t, bad, `{"polecat-image":{"interval":"1h"},"findings_filer":{"interval":"1h","enabled":true}}`)
	badRows, err := List(bad, Options{Getenv: containerEnv(false)}, testNow)
	if err != nil {
		t.Fatalf("List over an undecodable patrol config: %v", err)
	}
	row, ok := findJob(badRows, patrolConfigRow)
	if !ok {
		t.Fatalf("no %s row for an undecodable patrol config", patrolConfigRow)
	}
	if row.Family != wantFamily[patrolConfigRow] {
		t.Errorf("%s Family = %q, want %q", patrolConfigRow, row.Family, wantFamily[patrolConfigRow])
	}
}
