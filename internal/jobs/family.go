package jobs

import "strings"

// familyOther is the family of a name no rule covers, so a new job is never lost.
const familyOther = "Other"

// familyRules is the table familyOf reads; an entry ending in ":" is a prefix.
var familyRules = []struct {
	family string
	names  []string
}{
	{"Landing and dispatch", []string{"landing_worker", "spec_dispatch", "spec_split", "landing_infra", "handler", "reconciler", "outbox_poll", "tier_sweep", "findings_filer", "patrol_scan", "overrun_guard", "checkpoint_dog", "doctor_dog", "wisp_reaper"}},
	{"Backups and Dolt", []string{"nightly_backups", "duty:backup", "duty:town_state", "duty:archive", "duty:record", "duty:gc:", "dolt_gc", "dolt_archive", "jsonl_git_backup", "scheduled_maintenance", "compactor_dog", "dolt_server"}},
	{"Disk and nodes", []string{"disk_maintenance", "registry_images_prune", "events_prune", "git_hygiene", "node_disk", "node_disk:", "diskmaint:"}},
	{"Reporters and metrics", []string{"hm-sync", "hm_sync", "app-promote", "devops-reporter", "release-reporter", "town-metrics", "overseer_report", "bird_reports", "om_lessons", "rework_numbers", "deepseek_balance", "people_eater", "cloud_check", "cloud-check", "image_pins", "image_pin_layers", "cluster_drift", "health_notify", "sandbox_sampler", "resource_sampler", "workspace_reconcile", "patrol_config"}},
	{"Builds and updates", []string{"update", "rebuild_gt", "rebuild_om", "rebuild_hm", "main_branch_test", "polecat-image", "scheduled_slings"}},
}

// familyOf returns the family of the first rule that names a job exactly or by
// prefix, else familyOther.
func familyOf(name string) string {
	for _, r := range familyRules {
		for _, n := range r.names {
			if n == name || (strings.HasSuffix(n, ":") && strings.HasPrefix(name, n)) {
				return r.family
			}
		}
	}
	return familyOther
}
