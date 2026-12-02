package testutil

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// TestCheckSharedDoltServer: a failing probe records a verdict naming the probe
// error and state line and fails; an answer records nothing; a recorded verdict stops first.
func TestCheckSharedDoltServer(t *testing.T) {
	t.Parallel()
	earlier := fmt.Errorf("earlier failure")
	probeErr := fmt.Errorf("i/o timeout")
	state := func(context.Context) (string, int, bool, time.Time, error) {
		return "exited", 137, false, time.Time{}, nil
	}
	cause := "server gone: container exited 137: i/o timeout\nstatus exited, exit code 137, not OOM-killed, finish time not reported"
	tests := []struct {
		name       string
		probeErr   error
		recorded   error
		wantProbes int
		wantMsg    string
	}{
		{"a probe that fails", probeErr, nil, 1, "shared test Dolt server unusable: " + cause},
		{"a probe that answers", nil, nil, 1, ""},
		{"a verdict already recorded", nil, earlier, 0, "shared test Dolt server failed earlier: earlier failure"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var v doltVerdict
			v.record(tt.recorded)
			probes := 0
			probe := func(context.Context) error { probes++; return tt.probeErr }
			rec := &doltFatalRecorder{TB: t}
			checkSharedDoltServer(rec, &v, probe, state, nil)
			if probes != tt.wantProbes {
				t.Errorf("probe ran %d times, want %d", probes, tt.wantProbes)
			}
			if rec.msg != tt.wantMsg {
				t.Errorf("failure = %q, want %q", rec.msg, tt.wantMsg)
			}
			saved := v.current()
			if tt.probeErr != nil && (saved == nil || saved.Error() != cause) {
				t.Errorf("recorded verdict = %v, want %q", saved, cause)
			}
			if tt.recorded != nil && saved != tt.recorded {
				t.Errorf("recorded verdict = %v, want the verdict already recorded", saved)
			}
			if tt.probeErr == nil && tt.recorded == nil && saved != nil {
				t.Errorf("recorded verdict = %v after a passing probe, want none", saved)
			}
		})
	}
}
