package daemon

import (
	"testing"
	"time"
)

func TestPatrolDefaultInterval(t *testing.T) {
	t.Parallel()
	tests := []struct {
		patrol string
		want   time.Duration
		ok     bool
	}{
		{"reconciler", 5 * time.Minute, true},
		{"image_pins", 30 * time.Minute, true},
		{"om_lessons", 168 * time.Hour, true},
		{"events_prune", time.Hour, true},
		{"git_hygiene", 12 * time.Hour, true},
		{"outbox_poll", 10 * time.Minute, true},
		{"cluster_drift", 0, false},
		{"", 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.patrol, func(t *testing.T) {
			t.Parallel()
			got, ok := PatrolDefaultInterval(tt.patrol)
			if got != tt.want || ok != tt.ok {
				t.Errorf("PatrolDefaultInterval(%q) = %v, %v; want %v, %v", tt.patrol, got, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestParsePatrolDefaultRefusesABadDefault(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"", "weekly", "0s"} {
		t.Run(s, func(t *testing.T) {
			t.Parallel()
			if got, ok := parsePatrolDefault(s); ok {
				t.Errorf("parsePatrolDefault(%q) = %v, true; want false", s, got)
			}
		})
	}
}
