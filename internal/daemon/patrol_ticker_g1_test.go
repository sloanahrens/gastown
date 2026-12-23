package daemon

import (
	"testing"
	"time"
)

// With each of jsonl_git_backup, town_state_backup and wisp_reaper off at start,
// startTickerGroup1 still makes its ticker, so a reload that switches the patrol
// on runs it from the next tick (gt-gd7bhe). Each row reads only its own channel
// and waits on none of them.
func TestPatrolTickerGroup1(t *testing.T) {
	t.Parallel()
	rows := []struct {
		patrol string
		pick   func(startTickerGroup1Chans) <-chan time.Time
	}{
		{"jsonl_git_backup", func(c startTickerGroup1Chans) <-chan time.Time { return c.jsonlGitBackup }},
		{"town_state_backup", func(c startTickerGroup1Chans) <-chan time.Time { return c.townStateBackup }},
		{"wisp_reaper", func(c startTickerGroup1Chans) <-chan time.Time { return c.wispReaper }},
	}
	for _, row := range rows {
		t.Run(row.patrol, func(t *testing.T) {
			t.Parallel()
			// Every patrol is off: the config has no section for any of them and
			// container_off is empty.
			d := &Daemon{
				logger:       discardLogger,
				patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{}},
			}
			chans, stop := d.startTickerGroup1(d.patrol())
			defer stop()
			if row.pick(chans) == nil {
				t.Fatalf("startTickerGroup1 made no %s ticker with the patrol off", row.patrol)
			}
		})
	}
}
