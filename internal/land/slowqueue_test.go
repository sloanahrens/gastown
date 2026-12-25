package land

import (
	"errors"
	"testing"
	"time"
)

// TestSlowQueuedDecision: one row per run state the queued-or-running decision
// treats differently, with the delay until the next look where queued.
func TestSlowQueuedDecision(t *testing.T) {
	t.Parallel()
	after := 8 * time.Minute
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	readErr := errors.New("forgejo unavailable")
	cases := []struct {
		name       string
		run        CandidateRun
		readErr    error
		wantQueued bool
		wantDelay  time.Duration
	}{
		{"waiting run is queued", CandidateRun{Status: "waiting"}, nil, true, time.Minute},
		{"blocked run is queued", CandidateRun{Status: "blocked"}, nil, true, time.Minute},
		{"running under After is queued until Started is After old",
			CandidateRun{Status: "running", Started: now.Add(-3 * time.Minute)}, nil, true, 5 * time.Minute},
		{"running exactly After old is not queued",
			CandidateRun{Status: "running", Started: now.Add(-after)}, nil, false, 0},
		{"running longer than After is not queued",
			CandidateRun{Status: "running", Started: now.Add(-10 * time.Minute)}, nil, false, 0},
		{"running with zero Started is not queued",
			CandidateRun{Status: "running"}, nil, false, 0},
		{"another status is not queued", CandidateRun{Status: "success"}, nil, false, 0},
		{"empty status is not queued", CandidateRun{}, nil, false, 0},
		{"read error is not queued", CandidateRun{}, readErr, false, 0},
		{"read error outranks a waiting status", CandidateRun{Status: "waiting"}, readErr, false, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			queued, delay := slowQueued(tc.run, tc.readErr, after, now)
			if queued != tc.wantQueued || delay != tc.wantDelay {
				t.Errorf("slowQueued(%+v, err=%v, %s, %s) = (%t, %s), want (%t, %s)",
					tc.run, tc.readErr, after, now, queued, delay, tc.wantQueued, tc.wantDelay)
			}
		})
	}
}
