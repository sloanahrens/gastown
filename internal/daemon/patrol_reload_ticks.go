package daemon

import (
	"fmt"
	"time"
)

// Each *Tick is the check cadence its ticker is built with (startTickerGroup1,
// startTickerGroup2 and startTickerGroup3), so patrolTickChanges names the
// cadence the ticker runs.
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

// patrolTickChanges names, in table order, each patrol whose config cadence differs
// from its running ticker's. scheduled_maintenance has no row: its cadence ignores config.
func patrolTickChanges(running map[string]time.Duration, cur *DaemonPatrolConfig) []string {
	rows := []struct {
		name string
		tick func(*DaemonPatrolConfig) time.Duration
	}{
		{"jsonl_git_backup", jsonlGitBackupTick},
		{"town_state_backup", townStateBackupTick},
		{"wisp_reaper", wispReaperTick},
		{"overrun_guard", overrunGuardTick},
		{"doctor_dog", doctorDogTick},
		{"checkpoint_dog", checkpointDogTick},
		{"landing_infra", landingInfraInterval},
	}
	var lines []string
	for _, row := range rows {
		was, ok := running[row.name]
		if now := row.tick(cur); ok && now != was {
			lines = append(lines, fmt.Sprintf("patrol %s: ticker check cadence is %v in the config; the running ticker keeps %v until the next daemon start", row.name, now, was))
		}
	}
	return lines
}
