package jobs

import "strings"

// aboutTable is the hover sentence of each job; a key ending in ":" is a prefix rule.
var aboutTable = map[string]string{
	"polecat-image": "Rebuilds the worker image at the installed commits, publishes it, and trims old images.", "hm-sync": "Refreshes the history index on a schedule so searches see the newest records.", "cloud-check": "Checks the town's cloud deployments on an interval and reports what it finds.",
	"app-promote": "Promotes each app's newest proven release commit to its GitHub target.", "devops-reporter": "Writes the devops status report for the town on each run.", "release-reporter": "Writes the release status report for the town on each run.",
	"town-metrics": "Records an hourly snapshot of the town and runs its daily analysis when it is due.", "landing_worker": "Lands finished work on the main branch once its checks pass.", "rebuild_gt": "Rebuilds the town's own command from the latest source and installs it.",
	"update": "Installs the latest build of the town's command and restarts the daemon.", "rebuild_om": "Rebuilds the code review tool from the latest source.", "rebuild_hm": "Rebuilds the history tool from the latest source.",
	"disk_maintenance": "Frees disk space by trimming caches and old images, once a day.", "cloud_check": "Checks the town's cloud deployments on an interval and reports what it finds.", "main_branch_test": "Runs the tests on each rig's main branch to catch breakage early.",
	"doctor_dog": "Checks the town's health: database latency, connections and orphaned records.", "health_notify": "Sends the operator a notification when the town's health changes.", "dolt_server": "Starts the Dolt database server and restarts it if it stops.",
	"hm_sync": "Refreshes the history index on a schedule so searches see the newest records.", "landing_infra": "Watches the landing queue and raises an alert when landings stop moving.", "resource_sampler": "Records how much CPU and memory each town component uses, on an interval.",
	"sandbox_sampler": "Samples the resource use of each live sandbox seat.", "image_pins": "Checks each pinned container image for a newer version and files what it finds.", "image_pin_layers": "Checks each pinned image's layers once a day and records the result.",
	"deepseek_balance": "Checks the DeepSeek account balance on an interval and records it.", "people_eater": "Polls the people service's status on an interval and records its answer.", "om_lessons": "Collects the review lessons from the code review tool and keeps them.",
	"rework_numbers": "Counts the rework rounds each landing takes and writes the tally.", "outbox_poll": "Reads each seat's outbox for requests that need action.", "cluster_drift": "Compares the cluster's running versions and reports any that differ.",
	"handler": "Runs the plugins that are due, honoring each one's cooldown gate.", "tier_sweep": "Runs the test-tier sweep on its interval and records the results.", "spec_dispatch": "Sends ready specs to the workers that can take them.",
	"spec_split": "Splits the specs marked for splitting into smaller work items.", "jsonl_git_backup": "Backs up the town's bead records to a version-controlled history.", "town_state_backup": "Backs up the town's state files to a version-controlled history.",
	"patrol_scan": "Scans the rigs' work status for stalled items and reports what it finds.", "checkpoint_dog": "Saves a checkpoint of each active worker so it can resume after a crash.", "overrun_guard": "Stops agent sessions that have run far past their expected time.",
	"overseer_report": "Writes the periodic report the overseer reads on each run.", "bird_reports": "Checks each rig every hour and reports what it finds.", "findings_filer": "Files the findings that agents report as new work items.",
	"events_prune": "Trims the town's raw event log to the window it keeps.", "git_hygiene": "Cleans up each rig's code repository by pruning stale refs and packing objects.", "compactor_dog": "Compacts the town's stored records when their history grows too long.",
	"scheduled_maintenance": "Runs the town's scheduled upkeep, including database garbage collection.", "reconciler": "Checks each town duty, like backups and archives, and records whether it is on time.", "scheduled_slings": "Starts scheduled work items when their set time comes.",
	"wisp_reaper": "Closes work records that have sat idle past their time, so they do not linger.", "workspace_reconcile": "Pushes the town's workspace state to the shared work service when one is set.", "nightly_backups": "Takes the nightly Dolt and town-state backups and keeps the last 14.",
	"dolt_gc": "Frees the disk space that the Dolt databases no longer use.", "dolt_archive": "Writes a daily archive of each Dolt database's change log.", "duty:archive": "Archives old records on schedule and reports whether the archive is current.",
	"duty:backup": "Takes the nightly Dolt database backup and reports whether it is on time.", "duty:town_state": "Takes the nightly backup of the town's state files and reports whether it is on time.",
	"duty:record": "Reports when the record of the town's duty checks cannot be read.", "registry_images_prune": "Removes old container images from the registry and keeps the recent ones.", "patrol_config": "Reports when the daemon's patrol settings cannot be read, so no job's state is trusted.",
	"node_disk": "Reads each node's disk use and flags the nodes whose disks are filling.", "duty:gc:": "Frees the unused disk space of one Dolt database by garbage collection.", "node_disk:": "Reads one node's disk use and flags the node when its disk fills.",
	"diskmaint:": "Reports the last disk maintenance pass on one target and the space it freed.",
}

// aboutOf returns the hover sentence: the exact entry, else the prefix rule, else "".
func aboutOf(name string) string {
	if s, ok := aboutTable[name]; ok {
		return s
	}
	for key, s := range aboutTable {
		if strings.HasSuffix(key, ":") && strings.HasPrefix(name, key) {
			return s
		}
	}
	return ""
}
