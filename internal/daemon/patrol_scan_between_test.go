package daemon

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

// TestRunBetweenPassSweeps: cuts run before records, each once; records run
// with nil cuts; only a slow record pass logs (gt-xgcjk3).
func TestRunBetweenPassSweeps(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		nilCuts   bool
		took      time.Duration
		wantOrder []string
		wantLogs  []string
	}{
		{"order", false, 0, []string{"cuts", "records"}, nil},
		{"slow logs", false, 7 * time.Second, []string{"cuts", "records"}, []string{"patrol_scan: sandbox record sweep took 7s"}},
		{"fast silent", false, time.Second, []string{"cuts", "records"}, nil},
		{"nil cuts", true, time.Second, []string{"records"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := time.Date(2026, time.December, 6, 16, 0, 0, 0, time.UTC)
			var order, logs []string
			var cuts func()
			if !tc.nilCuts {
				cuts = func() { order = append(order, "cuts") }
			}
			records := func() { order = append(order, "records"); clock = clock.Add(tc.took) }
			logf := func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

			runBetweenPassSweeps(cuts, records, func() time.Time { return clock }, logf)

			if !slices.Equal(order, tc.wantOrder) {
				t.Fatalf("ran %v, want %v", order, tc.wantOrder)
			}
			if !slices.Equal(logs, tc.wantLogs) {
				t.Fatalf("logged %q, want %q", logs, tc.wantLogs)
			}
		})
	}
}
