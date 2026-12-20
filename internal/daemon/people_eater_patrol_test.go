package daemon

import (
	"testing"

	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/peopleeater"
)

// TestPeopleEaterAlertKeyMap pins each real Evaluate line to its stable key,
// against the package's own output, so a reworded alert fails here (gt-cm5igf).
func TestPeopleEaterAlertKeyMap(t *testing.T) {
	t.Parallel()
	soft := peopleeater.Evaluate(peopleeater.Status{
		Month:           "2026-12",
		CommittedMicros: 5_000_000,
		SoftMicros:      4_000_000,
		HardMicros:      8_000_000,
		SoftReached:     true,
	}, 0)
	if len(soft) != 1 {
		t.Fatalf("Evaluate raised %q for a soft-reached status, want one line", soft)
	}
	unreachable := peopleeater.Evaluate(peopleeater.Status{}, 3)
	if len(unreachable) != 1 {
		t.Fatalf("Evaluate raised %q after 3 failures, want one line", unreachable)
	}
	cases := []struct {
		name   string
		line   string
		want   string
		wantOK bool
	}{
		{"a soft threshold reached", soft[0], alertKeyPeopleEaterSoft, true},
		{"an unreachable endpoint", unreachable[0], alertKeyPeopleEaterUnreachable, true},
		{"an unknown line", "people-eater check: nothing to report", "", false},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			key, ok := peopleEaterAlertKey(tt.line)
			if ok != tt.wantOK || key != tt.want {
				t.Errorf("peopleEaterAlertKey(%q) = %q, %v; want %q, %v", tt.line, key, ok, tt.want, tt.wantOK)
			}
		})
	}
}

// TestPeopleEaterIsPatrolActive: people_eater is opt-in, active only with an
// enabled block (gt-cm5igf).
func TestPeopleEaterIsPatrolActive(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		cfg  *DaemonPatrolConfig
		want bool
	}{
		{"no block", &DaemonPatrolConfig{Patrols: &PatrolsConfig{}}, false},
		{"disabled", &DaemonPatrolConfig{Patrols: &PatrolsConfig{
			PeopleEater: &agentconfig.PeopleEaterConfig{Enabled: false},
		}}, false},
		{"enabled", &DaemonPatrolConfig{Patrols: &PatrolsConfig{
			PeopleEater: &agentconfig.PeopleEaterConfig{Enabled: true},
		}}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := &Daemon{patrolConfig: tt.cfg}
			if got := d.isPatrolActive(peopleEaterPatrol); got != tt.want {
				t.Errorf("isPatrolActive(%q) = %v, want %v", peopleEaterPatrol, got, tt.want)
			}
		})
	}
}
