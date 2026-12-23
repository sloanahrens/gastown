package daemon

import (
	"fmt"
	"time"
)

// patrolTickChanges names each patrol whose ticker cadence differs, in table order; the ticks match startTickerGroup1 and startTickerGroup3.
func patrolTickChanges(old, cur *DaemonPatrolConfig) []string {
	rows := []struct {
		name string
		tick func(*DaemonPatrolConfig) time.Duration
	}{
		{"jsonl_git_backup", func(pc *DaemonPatrolConfig) time.Duration { return shortPatrolCheckTick(jsonlGitBackupInterval(pc)) }},
		{"town_state_backup", func(pc *DaemonPatrolConfig) time.Duration { return shortPatrolCheckTick(townStateBackupInterval(pc)) }},
		{"wisp_reaper", func(pc *DaemonPatrolConfig) time.Duration { return shortPatrolCheckTick(wispReaperInterval(pc)) }},
		{"overrun_guard", func(pc *DaemonPatrolConfig) time.Duration { return shortPatrolCheckTick(overrunGuardInterval(pc)) }},
		{"landing_infra", func(pc *DaemonPatrolConfig) time.Duration { return landingInfraInterval(pc) }},
		{"scheduled_maintenance", func(pc *DaemonPatrolConfig) time.Duration { return maintenanceCheckInterval(pc) }},
	}
	var lines []string
	for _, row := range rows {
		was, now := row.tick(old), row.tick(cur)
		if was != now {
			lines = append(lines, fmt.Sprintf("patrol %s: ticker check cadence changes from %v to %v on this reload; the running ticker keeps %v until the next daemon start", row.name, was, now, was))
		}
	}
	return lines
}
