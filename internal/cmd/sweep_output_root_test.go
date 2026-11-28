package cmd

import (
	"testing"

	"github.com/steveyegge/gastown/internal/config"
)

func TestSweepOutputRoot(t *testing.T) {
	t.Parallel()
	withRoot := func(root string) *config.DaemonPatrolConfig {
		return &config.DaemonPatrolConfig{Patrols: &config.PatrolsConfig{TierSweep: &config.TierSweepConfig{Runner: &config.TierSweepRunnerConfig{OutputRoot: root}}}}
	}
	tests := []struct {
		name    string
		cfg     *config.DaemonPatrolConfig
		want    string
		wantErr string
	}{
		{"a runner's root", withRoot("/srv/sweep-out"), "/srv/sweep-out", ""},
		{"nil config", nil, "", "sweep output root: the daemon config is nil"},
		{"nil patrols", &config.DaemonPatrolConfig{}, "", "sweep output root: patrols is nil"},
		{"nil tier_sweep", &config.DaemonPatrolConfig{Patrols: &config.PatrolsConfig{}}, "", "sweep output root: patrols.tier_sweep is nil"},
		{"no runner", &config.DaemonPatrolConfig{Patrols: &config.PatrolsConfig{TierSweep: &config.TierSweepConfig{}}}, "", "sweep output root: patrols.tier_sweep.runner is nil"},
		{"empty root", withRoot(""), "", "sweep output root: patrols.tier_sweep.runner.output_root is empty"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := sweepOutputRoot(tt.cfg)
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("sweepOutputRoot = %q, error %v; want the error %q", got, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("sweepOutputRoot: %v", err)
			}
			if got != tt.want {
				t.Errorf("sweepOutputRoot = %q, want %q", got, tt.want)
			}
		})
	}
}
