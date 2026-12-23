package daemon

import (
	"testing"
	"time"

	agentconfig "github.com/steveyegge/gastown/internal/config"
)

// With image_pins, sandbox_sampler and deepseek_balance off at start, each
// helper still makes the patrol's ticker, so a reload that switches the patrol
// on runs it from the next tick (gt-1swg7k). Each row uses the production
// ticker, with no seam, and stops the channel's ticker without waiting on it.
func TestPatrolTickerGroup7(t *testing.T) {
	t.Parallel()
	rows := []struct {
		patrol string
		off    *PatrolsConfig
		start  func(*Daemon) (<-chan time.Time, func())
	}{
		{"image_pins", &PatrolsConfig{ImagePins: &PatrolConfig{Enabled: false}}, (*Daemon).startImagePinsTicker},
		{"sandbox_sampler", &PatrolsConfig{SandboxSampler: &PatrolConfig{Enabled: false}}, (*Daemon).startSandboxSamplerTicker},
		{"deepseek_balance", &PatrolsConfig{DeepSeekBalance: &agentconfig.DeepSeekBalanceConfig{Enabled: false}}, (*Daemon).startDeepSeekBalanceTicker},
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
