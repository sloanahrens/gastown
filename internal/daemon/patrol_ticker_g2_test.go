package daemon

import (
	"testing"
	"time"
)

// With each of doctor_dog, compactor_dog and checkpoint_dog off at start,
// startTickerGroup2 still makes its ticker, so a reload that switches the patrol
// on runs it from the next tick. Each row reads only its own channel and waits
// on none of them.
func TestPatrolTickerGroup2(t *testing.T) {
	t.Parallel()
	rows := []struct {
		patrol string
		pick   func(startTickerGroup2Chans) <-chan time.Time
	}{
		{"doctor_dog", func(c startTickerGroup2Chans) <-chan time.Time { return c.doctorDog }},
		{"compactor_dog", func(c startTickerGroup2Chans) <-chan time.Time { return c.compactorDog }},
		{"checkpoint_dog", func(c startTickerGroup2Chans) <-chan time.Time { return c.checkpointDog }},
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
			chans, stop := d.startTickerGroup2(d.patrol())
			defer stop()
			if row.pick(chans) == nil {
				t.Fatalf("startTickerGroup2 made no %s ticker with the patrol off", row.patrol)
			}
		})
	}
}
