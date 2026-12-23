package daemon

import (
	"testing"
	"time"

	agentconfig "github.com/steveyegge/gastown/internal/config"
)

// With people_eater, reconciler and om_lessons off at start, each helper still
// makes the patrol's ticker, so a reload that switches the patrol on runs it
// from the next tick (gt-9866my). Each row uses the production ticker, with no
// seam, and stops the channel's ticker without waiting on it.
func TestPatrolTickerGroup8(t *testing.T) {
	t.Parallel()
	rows := []struct {
		patrol string
		off    *PatrolsConfig
		start  func(*Daemon) (<-chan time.Time, func())
	}{
		{"people_eater", &PatrolsConfig{PeopleEater: &agentconfig.PeopleEaterConfig{Enabled: false}}, (*Daemon).startPeopleEaterTicker},
		{"reconciler", &PatrolsConfig{Reconciler: &agentconfig.ReconcilerConfig{Enabled: false}}, (*Daemon).startReconcilerTicker},
		{"om_lessons", &PatrolsConfig{OmLessons: &agentconfig.OmLessonsConfig{Enabled: false}}, (*Daemon).startOmLessonsTicker},
	}
	for _, row := range rows {
		t.Run(row.patrol, func(t *testing.T) {
			t.Parallel()
			d := &Daemon{
				logger:       discardLogger,
				patrolConfig: &DaemonPatrolConfig{Patrols: row.off},
			}
			if d.isPatrolActive(row.patrol) {
				t.Fatalf("%s is on in the config, so the row does not start it off", row.patrol)
			}
			ticks, stop := row.start(d)
			if ticks == nil || stop == nil {
				t.Fatalf("the %s helper made no ticker with the patrol off", row.patrol)
			}
			stop()
		})
	}
}
