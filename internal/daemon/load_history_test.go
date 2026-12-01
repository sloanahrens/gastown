package daemon

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"slices"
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

// TestLoadHistoryStep: the heartbeat runs the step, which appends a measured
// reading at the daemon clock's time and writes nothing for an unmeasured one.
// A failed append logs its exact line, and the heartbeat runs the step after
// it. The seam runs only the load-history step and records each step the
// heartbeat reaches, so the heartbeat's other steps read and write nothing.
func TestLoadHistoryStep(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	load := 0.75

	tests := []struct {
		name    string
		blocked bool
		load    *float64
		want    []dashboard.LoadPoint
	}{
		{name: "a measured reading is appended at the clock's time", load: &load, want: []dashboard.LoadPoint{{At: at, Load: 0.75}}},
		{name: "an unmeasured reading writes no line"},
		{name: "a failed append is logged and writes no line", blocked: true, load: &load},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := upgradeTestDaemon(t)
			town := d.config.TownRoot
			if tc.blocked {
				if err := os.WriteFile(filepath.Join(town, ".runtime"), []byte("not a directory\n"), 0o600); err != nil {
					t.Fatalf("writing the blocking .runtime file: %v", err)
				}
			}
			// The warning the step logs is the error the same append returns on
			// the same town, so the expected line is the one the step writes.
			wantLine := ""
			if tc.blocked {
				err := appendTownLoad(town, at, tc.load)
				if err == nil {
					t.Fatal("a blocked history accepted the append, so the row tests nothing")
				}
				wantLine = "Warning: failed to append load history: " + err.Error()
			}
			logs := &strings.Builder{}
			d.logger = log.New(logs, "", 0)
			d.clock = clockwork.NewFakeClockAt(at)
			d.loadSample = func(context.Context) *float64 { return tc.load }
			var ran []string
			d.seams.heartbeatStep = func(d *Daemon, step heartbeatStep) {
				ran = append(ran, step.name)
				if step.name == "load-history" {
					step.run(d)
				}
			}

			d.heartbeat(&State{})

			got := readTownLoadHistory(t, town)
			if len(got) != len(tc.want) {
				t.Fatalf("history holds %d lines, want %d: %+v", len(got), len(tc.want), got)
			}
			for i := range tc.want {
				if !got[i].At.Equal(tc.want[i].At) || got[i].Load != tc.want[i].Load {
					t.Errorf("history line %d = %+v, want %+v", i, got[i], tc.want[i])
				}
			}
			lines := strings.Split(logs.String(), "\n")
			if tc.blocked && !slices.Contains(lines, wantLine) {
				t.Errorf("heartbeat logged %q, want the line %q", logs.String(), wantLine)
			}
			if !tc.blocked && slices.ContainsFunc(lines, func(l string) bool {
				return strings.Contains(l, "failed to append load history")
			}) {
				t.Errorf("heartbeat logged a load-history failure %q on a clean append", logs.String())
			}
			if i := slices.Index(ran, "load-history"); i < 0 || i+1 >= len(ran) {
				t.Errorf("heartbeat steps run = %v, want a step after load-history", ran)
			}
		})
	}
}

// TestLoadHistoryDefaultReader: with no seam the step reads the host's
// one-minute load, so loadFirst must keep that reading and keep a missing one
// as missing. The reader picker must return a reader for a nil seam; the test
// does not call the host reader.
func TestLoadHistoryDefaultReader(t *testing.T) {
	t.Parallel()

	one, five, fifteen := 0.5, 0.25, 0.125

	tests := []struct {
		name                 string
		load1, load5, load15 *float64
		want                 *float64
	}{
		{name: "the first value is the one-minute load", load1: &one, load5: &five, load15: &fifteen, want: &one},
		{name: "a missing one-minute load stays missing", load1: nil, load5: &five, load15: &fifteen, want: nil},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := loadFirst(tc.load1, tc.load5, tc.load15)
			if (got == nil) != (tc.want == nil) || (got != nil && *got != *tc.want) {
				t.Errorf("loadFirst = %v, want %v", got, tc.want)
			}
		})
	}

	t.Run("a nil seam picks a reader and a set seam is picked over it", func(t *testing.T) {
		t.Parallel()
		if (&Daemon{}).loadReader() == nil {
			t.Error("a nil loadSample seam picked no reader")
		}
		fixed := 2.5
		d := &Daemon{loadSample: func(context.Context) *float64 { return &fixed }}
		if got := d.loadReader()(context.Background()); got == nil || *got != fixed {
			t.Errorf("a set loadSample seam was not picked: got %v", got)
		}
	})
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
