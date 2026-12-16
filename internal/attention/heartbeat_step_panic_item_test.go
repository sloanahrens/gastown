package attention

import "testing"

// TestHeartbeatStepPanicItem pins the high item a panicking heartbeat step
// raises: keyed by the step, naming the step and the panic value, and reading
// an empty step or value as unknown (gt-h32bvx).
func TestHeartbeatStepPanicItem(t *testing.T) {
	t.Parallel()

	const tail = "; the step failed for that tick and runs again on the next"
	for _, tc := range []struct{ name, step, value, key, summary string }{
		{"a named step and value", "reconcile", "index out of range", "heartbeat-step-panic:reconcile",
			"heartbeat step reconcile panicked: index out of range" + tail},
		{"an empty step", "", "index out of range", "heartbeat-step-panic:unknown",
			"heartbeat step unknown panicked: index out of range" + tail},
		{"an empty value", "reconcile", "", "heartbeat-step-panic:reconcile",
			"heartbeat step reconcile panicked: unknown" + tail},
		{"both empty", "", "", "heartbeat-step-panic:unknown",
			"heartbeat step unknown panicked: unknown" + tail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			item := HeartbeatStepPanicItem(tc.step, tc.value)
			if item.Key != tc.key {
				t.Errorf("Key = %q, want %q", item.Key, tc.key)
			}
			if item.Kind != KindHeartbeatStepPanic {
				t.Errorf("Kind = %q, want %q", item.Kind, KindHeartbeatStepPanic)
			}
			if item.Severity != SeverityHigh {
				t.Errorf("Severity = %q, want %q", item.Severity, SeverityHigh)
			}
			if got := RuleFor(item); got != RuleHeartbeatStepPanic {
				t.Errorf("RuleFor(item) = %q, want %q", got, RuleHeartbeatStepPanic)
			}
			if item.Summary != tc.summary {
				t.Errorf("Summary = %q, want %q", item.Summary, tc.summary)
			}
		})
	}
}
