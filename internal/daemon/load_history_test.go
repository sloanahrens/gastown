package daemon

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/dashboard"
)

// TestAppendTownLoad covers the three outcomes the heartbeat relies on: a
// measured reading lands in the town's load history at the instant it was
// taken, an unmeasured reading writes nothing, and a reading the history
// refuses is returned rather than dropped. Each row reads the history back
// with readTownLoadHistory, which reports an unreadable history as no lines.
func TestAppendTownLoad(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	load := 1.25

	tests := []struct {
		name    string
		setup   func(t *testing.T, town string)
		at      time.Time
		load    *float64
		wantErr bool
		want    []dashboard.LoadPoint
	}{
		{
			name: "a measured reading is appended at its instant",
			at:   at,
			load: &load,
			want: []dashboard.LoadPoint{{At: at, Load: 1.25}},
		},
		{
			name: "an unmeasured reading writes no file",
			at:   at,
			load: nil,
		},
		{
			name:    "a reading with no time is refused and writes no line",
			at:      time.Time{},
			load:    &load,
			wantErr: true,
		},
		{
			name: "a history directory that cannot be made is returned",
			setup: func(t *testing.T, town string) {
				if err := os.WriteFile(filepath.Join(town, ".runtime"), []byte("not a directory\n"), 0o600); err != nil {
					t.Fatalf("writing the blocking .runtime file: %v", err)
				}
			},
			at:      at,
			load:    &load,
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			if tc.setup != nil {
				tc.setup(t, town)
			}

			err := appendTownLoad(town, tc.at, tc.load)
			if (err != nil) != tc.wantErr {
				t.Fatalf("appendTownLoad error = %v, want an error: %v", err, tc.wantErr)
			}

			got := readTownLoadHistory(t, town)
			if len(got) != len(tc.want) {
				t.Fatalf("history holds %d lines, want %d: %+v", len(got), len(tc.want), got)
			}
			for i := range tc.want {
				if !got[i].At.Equal(tc.want[i].At) || got[i].Load != tc.want[i].Load {
					t.Errorf("history line %d = %+v, want %+v", i, got[i], tc.want[i])
				}
			}
		})
	}
}

// TestLoadHistoryStep: the step appends a measured reading at the daemon
// clock's time, writes nothing for an unmeasured one, and logs a failed append.
func TestLoadHistoryStep(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	load := 0.75

	tests := []struct {
		name     string
		blocked  bool
		load     *float64
		wantLogs bool
		want     []dashboard.LoadPoint
	}{
		{name: "a measured reading is appended at the clock's time", load: &load, want: []dashboard.LoadPoint{{At: at, Load: 0.75}}},
		{name: "an unmeasured reading writes no line"},
		{name: "a failed append is logged and writes no line", blocked: true, load: &load, wantLogs: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			if tc.blocked {
				if err := os.WriteFile(filepath.Join(town, ".runtime"), []byte("not a directory\n"), 0o600); err != nil {
					t.Fatalf("writing the blocking .runtime file: %v", err)
				}
			}
			logs := &strings.Builder{}
			d := &Daemon{
				config:     &Config{TownRoot: town},
				logger:     log.New(logs, "", 0),
				clock:      clockwork.NewFakeClockAt(at),
				loadSample: func(context.Context) *float64 { return tc.load },
			}

			d.recordLoadSample()

			got := readTownLoadHistory(t, town)
			if len(got) != len(tc.want) {
				t.Fatalf("history holds %d lines, want %d: %+v", len(got), len(tc.want), got)
			}
			for i := range tc.want {
				if !got[i].At.Equal(tc.want[i].At) || got[i].Load != tc.want[i].Load {
					t.Errorf("history line %d = %+v, want %+v", i, got[i], tc.want[i])
				}
			}
			if logged := logs.Len() > 0; logged != tc.wantLogs {
				t.Errorf("step logged %q, want a log line: %v", logs.String(), tc.wantLogs)
			}
		})
	}
}

// TestLoadHistoryIsAHeartbeatStep: a heartbeat on a town with no e-stop runs
// the load-history step, so the heartbeat appends a reading. The seam runs
// that step only; the others are skipped.
func TestLoadHistoryIsAHeartbeatStep(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	d := upgradeTestDaemon(t)
	d.clock = clockwork.NewFakeClockAt(at)
	d.loadSample = func(context.Context) *float64 {
		load := 0.5
		return &load
	}
	d.seams.heartbeatStep = func(d *Daemon, step heartbeatStep) {
		if step.name == "load-history" {
			step.run(d)
		}
	}

	d.heartbeat(&State{})

	if got := readTownLoadHistory(t, d.config.TownRoot); len(got) != 1 || !got[0].At.Equal(at) {
		t.Errorf("load history after one heartbeat = %+v, want one line at %v", got, at)
	}
}

// readTownLoadHistory returns the lines of the town's load history. A history
// file that is missing, or that cannot be read, holds no lines.
func readTownLoadHistory(t *testing.T, town string) []dashboard.LoadPoint {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(town, ".runtime", "dashboard-load.jsonl"))
	if err != nil {
		return nil
	}
	var points []dashboard.LoadPoint
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		if line == "" {
			continue
		}
		var p dashboard.LoadPoint
		if err := json.Unmarshal([]byte(line), &p); err != nil {
			t.Fatalf("history line %q does not parse: %v", line, err)
		}
		points = append(points, p)
	}
	return points
}
