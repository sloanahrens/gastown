package daemon

import (
	"context"
	"strings"
	"testing"

	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/notify/notifyfake"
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

// TestPeopleEaterRaise: a soft line files one escalation under its stable key; an unknown line is reported and files nothing (gt-og6wag).
func TestPeopleEaterRaise(t *testing.T) {
	t.Parallel()
	soft := peopleeater.Evaluate(peopleeater.Status{Month: "2026-12", CommittedMicros: 5_000_000, SoftMicros: 4_000_000, HardMicros: 8_000_000, SoftReached: true}, 0)[0]
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	cases := []struct {
		name      string
		ctx       context.Context
		line      string
		wantKey   string
		wantCalls int
		wantErr   string
	}{
		{"a soft line", context.Background(), soft, alertKeyPeopleEaterSoft, 1, ""},
		{"a line no key names", context.Background(), "people-eater check: nothing to report", "", 0, "no alert key names the people-eater alert"},
		{"a refused filing", canceled, soft, alertKeyPeopleEaterSoft, 0, "filing the " + alertKeyPeopleEaterSoft + " alert: context canceled"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := notifyfake.New()
			d := &Daemon{notifier: rec}
			filed, err := d.raisePeopleEaterAlerts(tt.ctx, []string{tt.line})
			if (err == nil) != (tt.wantErr == "") || (err != nil && !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("raisePeopleEaterAlerts error = %v, want one naming %q", err, tt.wantErr)
			}
			if (tt.wantKey == "" && len(filed) != 0) || (tt.wantKey != "" && (len(filed) != 1 || !filed[tt.wantKey])) {
				t.Errorf("raised keys = %v, want only %q returned as raised", filed, tt.wantKey)
			}
			calls := rec.Escalations()
			if len(calls) != tt.wantCalls {
				t.Fatalf("raising filed %d escalations, want %d: %+v", len(calls), tt.wantCalls, calls)
			}
			if len(calls) == 1 && (calls[0].Escalation.Fingerprint != alertKeyPeopleEaterSoft || calls[0].Escalation.Reason != tt.line) {
				t.Errorf("the escalation is %+v, want fingerprint %q and reason %q", calls[0].Escalation, alertKeyPeopleEaterSoft, tt.line)
			}
		})
	}
}
