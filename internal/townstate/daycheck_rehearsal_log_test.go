package townstate

import (
	"strings"
	"testing"
	"time"
)

func TestRehearsalLogRows(t *testing.T) {
	t.Parallel()
	first := cutoverTime.Add(30 * time.Second)
	healthy := logAt(first, "Daemon starting (PID 4)") + logAt(first.Add(time.Second), "Daemon running")
	tests := []struct {
		name       string
		log        string
		dirs       []string
		wantStarts string // the starts row's result
		wantPanics string // the panics row's result
	}{
		{name: "healthy", log: healthy, wantStarts: "pass", wantPanics: "pass"},
		{name: "restart loop", log: healthy + logAt(first.Add(time.Minute), "Daemon starting (PID 5)"), wantStarts: "fail: 2 starts in 5m0s: a restart loop", wantPanics: "pass"},
		{name: "panic", log: healthy + logAt(first.Add(time.Minute), "panic: index out of range"), wantStarts: "pass", wantPanics: "fail: 1 panic line(s) in the window"},
		{name: "no start", log: logAt(first, "Daemon running"), wantStarts: "fail: no daemon start in the log", wantPanics: "fail: no daemon start in the log"},
		{name: "unreadable log", dirs: []string{daemonLogRel}, wantStarts: "not run: reading daemon/daemon.log", wantPanics: "not run: reading daemon/daemon.log"},
	}
	wantChecks := []string{"daemon log: starts in the window", "daemon log: panics in the window"}
	wantThresholds := []string{"<= 1 start in 5m0s after the first start", "no panic in 5m0s after the first start"}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := writeTown(t, townFiles{log: tt.log, dirs: tt.dirs})
			rows := RehearsalLogRows(Env{Town: town})
			if len(rows) != 2 {
				t.Fatalf("got %d rows, want the starts and panics rows: %+v", len(rows), rows)
			}
			for i, want := range []string{tt.wantStarts, tt.wantPanics} {
				r := rows[i]
				if r.Check != wantChecks[i] {
					t.Errorf("row %d check = %q, want %q", i, r.Check, wantChecks[i])
				}
				if r.Threshold != wantThresholds[i] {
					t.Errorf("row %q threshold = %q, want %q", r.Check, r.Threshold, wantThresholds[i])
				}
				if !strings.HasPrefix(r.Result, want) {
					t.Errorf("row %q result = %q, want %q", r.Check, r.Result, want)
				}
			}
		})
	}
}
