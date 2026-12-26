package specdispatch

import (
	"fmt"
	"time"
)

// SweepUntracedLabel marks a red-sweep bead waiting for its cause to be traced.
const SweepUntracedLabel = "sweep-untraced"
const sweepTraceWait = 45 * time.Minute

// TraceWait returns the skip line for a young sweep-untraced bead, or "" when dispatchable.
func TraceWait(s Spec, now time.Time, sweepHeld bool) string {
	if sweepHeld || !s.HasLabel(SweepUntracedLabel) {
		return ""
	}
	created := parseTime(s.CreatedAt)
	if created.IsZero() {
		return ""
	}
	until := created.Add(sweepTraceWait)
	if !now.Before(until) {
		return ""
	}
	return fmt.Sprintf("sweep-untraced: waiting for a traced cause until %s; write the cause in the bead and remove the %s label to dispatch sooner",
		until.UTC().Format(time.RFC3339), SweepUntracedLabel)
}
