package daemon

import (
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	agentconfig "github.com/steveyegge/gastown/internal/config"
)

// With outbox_poll, rework_numbers and image_pin_layers off at start, each
// helper still makes the patrol's ticker, so a reload that switches the patrol
// on runs it from the next tick (gt-7j5ueq). Each row makes the ticker with the
// patrol off and stops it without waiting on it.
func TestPatrolTickerGroup9(t *testing.T) {
	t.Parallel()
	rows := []struct {
		patrol string
		off    *PatrolsConfig
		start  func(*Daemon) (<-chan time.Time, func())
	}{
		{"outbox_poll", &PatrolsConfig{OutboxPoll: &agentconfig.OutboxPollConfig{Enabled: false}}, (*Daemon).startOutboxPollTicker},
		{"rework_numbers", &PatrolsConfig{ReworkNumbers: &agentconfig.ReworkNumbersConfig{Enabled: false}}, (*Daemon).startReworkNumbersTicker},
		{"image_pin_layers", &PatrolsConfig{ImagePinLayers: &agentconfig.ImagePinLayersConfig{Enabled: false}}, (*Daemon).startImagePinLayersTicker},
	}
	for _, row := range rows {
		t.Run(row.patrol, func(t *testing.T) {
			t.Parallel()
			d := &Daemon{
				config:       &Config{TownRoot: t.TempDir()},
				logger:       discardLogger,
				clock:        clockwork.NewFakeClockAt(time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)),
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
