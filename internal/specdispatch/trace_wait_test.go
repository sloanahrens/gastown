package specdispatch

import (
	"testing"
	"time"
)

func TestTraceWait(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
	wantLine := "sweep-untraced: waiting for a traced cause until 2026-09-30T12:15:00Z; write the cause in the bead and remove the sweep-untraced label to dispatch sooner"
	labeled := []string{SweepUntracedLabel}
	for _, tc := range []struct {
		name      string
		spec      Spec
		sweepHeld bool
		want      string
	}{
		{name: "young labeled bead waits", spec: Spec{CreatedAt: "2026-09-30T11:30:00Z", Labels: labeled}, want: wantLine},
		{name: "at the bound the bead dispatches", spec: Spec{CreatedAt: "2026-09-30T11:15:00Z", Labels: labeled}},
		{name: "without the label the bead dispatches", spec: Spec{CreatedAt: "2026-09-30T11:30:00Z"}},
		{name: "a sweep-held town ends the wait", spec: Spec{CreatedAt: "2026-09-30T11:30:00Z", Labels: labeled}, sweepHeld: true},
		{name: "an unreadable created time ends the wait", spec: Spec{CreatedAt: "not-a-time", Labels: labeled}},
	} {
		if got := TraceWait(tc.spec, now, tc.sweepHeld); got != tc.want {
			t.Errorf("%s: TraceWait(%+v) = %q, want %q", tc.name, tc.spec, got, tc.want)
		}
	}
}
