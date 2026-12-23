package daemon

import (
	"slices"
	"testing"
)

// TestPatrolTickChanges names only the patrols whose ticker check cadence a reload changes (gt-nod7i5).
func TestPatrolTickChanges(t *testing.T) {
	t.Parallel()
	overrun := func(iv string) *DaemonPatrolConfig {
		return &DaemonPatrolConfig{Patrols: &PatrolsConfig{OverrunGuard: &OverrunGuardConfig{Enabled: true, IntervalStr: iv}}}
	}
	townState := func(iv string) *DaemonPatrolConfig {
		return &DaemonPatrolConfig{Patrols: &PatrolsConfig{TownStateBackup: &TownStateBackupConfig{Enabled: true, IntervalStr: iv}}}
	}
	rows := []struct {
		name     string
		old, cur *DaemonPatrolConfig
		want     []string
	}{
		{"overrun_guard cadence changes", overrun("4m"), overrun("20m"), []string{"patrol overrun_guard: ticker check cadence changes from 1m0s to 5m0s on this reload; the running ticker keeps 1m0s until the next daemon start"}},
		{"interval changes, cadence does not", townState("30m"), townState("32m"), nil},
		{"two patrols change in one reload", overrun("4m"), &DaemonPatrolConfig{Patrols: &PatrolsConfig{OverrunGuard: overrun("20m").Patrols.OverrunGuard, TownStateBackup: townState("10m").Patrols.TownStateBackup}}, []string{
			"patrol town_state_backup: ticker check cadence changes from 5m0s to 2m30s on this reload; the running ticker keeps 5m0s until the next daemon start",
			"patrol overrun_guard: ticker check cadence changes from 1m0s to 5m0s on this reload; the running ticker keeps 1m0s until the next daemon start",
		}},
		{"same config on both sides", overrun("4m"), overrun("4m"), nil},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := patrolTickChanges(row.old, row.cur); !slices.Equal(got, row.want) {
				t.Errorf("patrolTickChanges = %q, want %q", got, row.want)
			}
		})
	}
}
