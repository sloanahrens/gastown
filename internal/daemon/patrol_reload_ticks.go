package daemon

import (
	"cmp"
	"fmt"
	"time"
)

// Each *Tick is the check cadence its ticker is built with (startTickerGroup1
// through startTickerGroup5, and Run for findings_filer), so patrolTickChanges
// names the cadence the ticker runs.
func jsonlGitBackupTick(pc *DaemonPatrolConfig) time.Duration {
	return shortPatrolCheckTick(jsonlGitBackupInterval(pc))
}
func townStateBackupTick(pc *DaemonPatrolConfig) time.Duration {
	return shortPatrolCheckTick(townStateBackupInterval(pc))
}
func wispReaperTick(pc *DaemonPatrolConfig) time.Duration {
	return shortPatrolCheckTick(wispReaperInterval(pc))
}
func overrunGuardTick(pc *DaemonPatrolConfig) time.Duration {
	return shortPatrolCheckTick(overrunGuardInterval(pc))
}
func doctorDogTick(pc *DaemonPatrolConfig) time.Duration {
	return doctorDogInterval(pc)
}
func checkpointDogTick(pc *DaemonPatrolConfig) time.Duration {
	return shortPatrolCheckTick(checkpointDogInterval(pc))
}
func findingsFilerTick(pc *DaemonPatrolConfig) time.Duration {
	return findingsFilerInterval(pc)
}

// hmSyncTick ignores the refusal, as startTickerGroup4 does: a refused interval
// is zero, which shortPatrolCheckTick clamps to its one-minute floor.
func hmSyncTick(pc *DaemonPatrolConfig) time.Duration {
	every, _ := hmSyncInterval(pc)
	return shortPatrolCheckTick(every)
}

func specDispatchCheckTick(pc *DaemonPatrolConfig) time.Duration {
	return specDispatchInterval(pc)
}

// patrolTickChanges names, in table order, each patrol whose config cadence differs
// from its running ticker's. scheduled_maintenance has no row: its cadence ignores config.
func patrolTickChanges(running map[string]time.Duration, cur *DaemonPatrolConfig) []string {
	rows := []struct {
		name string
		tick func(*DaemonPatrolConfig) time.Duration
		keep string // the closing clause's subject and verb; "" reads "the running ticker keeps"
	}{
		{"jsonl_git_backup", jsonlGitBackupTick, ""},
		{"town_state_backup", townStateBackupTick, ""},
		{"wisp_reaper", wispReaperTick, ""},
		{"overrun_guard", overrunGuardTick, ""},
		{"doctor_dog", doctorDogTick, ""},
		{"checkpoint_dog", checkpointDogTick, ""},
		{"landing_infra", landingInfraInterval, ""},
		{"findings_filer", findingsFilerTick, ""},
		{"hm_sync", hmSyncTick, ""},
		{"spec_dispatch", specDispatchCheckTick, "the ticker and the idle gap keep"},
	}
	var lines []string
	for _, row := range rows {
		was, ok := running[row.name]
		if now := row.tick(cur); ok && now != was {
			lines = append(lines, fmt.Sprintf("patrol %s: ticker check cadence is %v in the config; %s %v until the next daemon start", row.name, now, cmp.Or(row.keep, "the running ticker keeps"), was))
		}
	}
	return lines
}
